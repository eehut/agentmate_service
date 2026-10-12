package install

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsBootstrapUnderRestrictedPolicy(t *testing.T) {
	root := filepath.Join(t.TempDir(), "user's space & tools")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"install.cmd", "install.ps1"} {
		data, err := os.ReadFile(filepath.Join("..", "..", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, exitCode := range []int{0, 7} {
		t.Run(fmt.Sprint(exitCode), func(t *testing.T) {
			// A native command fixture records arguments without installing a
			// daemon or editing the real user's configuration or scheduled task.
			binary := filepath.Join(root, "fake agentmate.cmd")
			body := fmt.Sprintf("@echo off\r\necho %%*\r\nexit /b %d\r\n", exitCode)
			if err := os.WriteFile(binary, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			script := "$ErrorActionPreference='Stop'; $before=Get-ExecutionPolicy; " +
				"if($before -ne 'Restricted'){throw 'Test requires Restricted process policy'}; & " + powershellQuoted(filepath.Join(root, "install.cmd")) +
				" -Binary " + powershellQuoted(binary) + " -SkipHooks -ReplaceHooks -Providers 'codex,claude'; $status=$LASTEXITCODE; " +
				"if((Get-ExecutionPolicy) -ne $before){throw 'Parent execution policy changed'}; exit $status"
			cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Restricted", "-Command", script)
			cmd.Dir = root
			cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
			out, err := cmd.CombinedOutput()
			if exitCode == 0 && err != nil {
				t.Fatalf("bootstrap failed: %v\n%s", err, out)
			}
			if exitCode != 0 {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) || exitErr.ExitCode() != exitCode {
					t.Fatalf("bootstrap lost installer exit code: %v\n%s", err, out)
				}
			}
			if !strings.Contains(string(out), "install --skip-hooks --replace-hooks --providers codex,claude") {
				t.Fatalf("bootstrap lost options: %s", out)
			}
		})
	}
}
