package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Run this test executable as a console child, without requiring PowerShell.
func TestWindowsCommandHelper(t *testing.T) {
	const marker = "agentmate-command-helper-"
	mode := os.Args[len(os.Args)-1]
	if !strings.HasPrefix(mode, marker) {
		t.Skip("subprocess helper")
	}
	window, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleWindow").Call()
	fmt.Printf("console=%d\n", window)
	fmt.Fprintln(os.Stderr, "helper diagnostic")
	switch strings.TrimPrefix(mode, marker) {
	case "failure":
		os.Exit(7)
	case "wait":
		time.Sleep(time.Minute)
	}
	os.Exit(0)
}

func TestWindowsBackgroundRun(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"success", "failure"} {
		t.Run(mode, func(t *testing.T) {
			out, err := run(context.Background(), exe, "-test.run=^TestWindowsCommandHelper$", "agentmate-command-helper-"+mode)
			if mode == "success" {
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(out, "console=0") || !strings.Contains(out, "helper diagnostic") {
					t.Fatalf("child has a console or lost redirected output: %q", out)
				}
				return
			}
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 || !strings.Contains(err.Error(), "console=0") || !strings.Contains(err.Error(), "helper diagnostic") {
				t.Fatalf("lost child exit status or diagnostic: %v", err)
			}
		})
	}
	t.Run("cancellation", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, err := run(ctx, exe, "-test.run=^TestWindowsCommandHelper$", "agentmate-command-helper-wait")
		if err == nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("child did not respect cancellation: %v", err)
		}
	})
}
