package update

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWindowsManagedTaskAndIndependentHelper(t *testing.T) {
	home := t.TempDir()
	p := newPlatform(home, filepath.Join(home, ".agentmate", "bin", "agentmate.exe")).(*platform)
	var commands []string
	p.run = func(_ context.Context, _ string, args ...string) (string, error) {
		b, err := os.ReadFile(args[len(args)-1])
		if err != nil {
			return "", err
		}
		body := string(b)
		commands = append(commands, body)
		return fmt.Sprintf(`{"execute":%q,"pid":42}`, p.target), nil
	}
	if err := p.Managed(context.Background(), 42); err != nil {
		t.Fatal(err)
	}
	if err := p.Managed(context.Background(), 43); err == nil {
		t.Fatal("foreign PID accepted")
	}
	if err := p.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range commands {
		for _, required := range []string{`-Filter "Name = 'agentmate.exe'"`, "$_.ExecutablePath -eq " + ps(p.target), `$_.CommandLine -match '\bdaemon\b'`} {
			if !strings.Contains(cmd, required) {
				t.Fatalf("missing process guard %s in %s", required, cmd)
			}
		}
	}
	if !strings.Contains(commands[0], "$items.Count -ne 1") || !strings.Contains(commands[0], "Get-ScheduledTask") {
		t.Fatal(commands[0])
	}
	if err := p.Launch(context.Background(), `C:\private\updater.exe`, "abc"); err != nil {
		t.Fatal(err)
	}
	last := commands[len(commands)-1]
	if !strings.Contains(last, "AgentMate-Update-") || !strings.Contains(last, "-LogonType Interactive -RunLevel Limited") || !strings.Contains(last, "Start-ScheduledTask") {
		t.Fatal(last)
	}
	for _, input := range []string{`C:\path with spaces\`, `C:\a"b\`} {
		if got := windowsArg(input); !strings.HasPrefix(got, `"`) || !strings.HasSuffix(got, `"`) {
			t.Fatal(got)
		}
	}
}

// Use the installed user's real task and daemon, but keep the temporary
// PowerShell scripts in the test directory. Never stop or change the task.
func TestWindowsManagedTaskLive(t *testing.T) {
	if os.Getenv("AGENTMATE_UPDATE_WINDOWS_LIVE") != "1" {
		t.Skip("set AGENTMATE_UPDATE_WINDOWS_LIVE=1 to query the installed login task")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	m, _, _ := testManager(t)
	p := newPlatform(m.home, installedPath(home, "windows")).(*platform)
	ctx, cancel := context.WithTimeout(t.Context(), commandTimeout)
	defer cancel()
	start := time.Now()
	pid, exe, err := p.query(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pid <= 0 || !strings.EqualFold(exe, p.target) {
		t.Fatalf("expected running installed task, got PID %d executable %q", pid, exe)
	}
	t.Logf("ScheduledTasks and CIM query returned PID %d in %s", pid, time.Since(start))
	m.managedCheck = func(ctx context.Context) error { return p.Managed(ctx, pid) }
	start = time.Now()
	v, err := m.Check(t.Context())
	if err != nil || !v.CanUpgrade {
		t.Fatalf("managed check: %+v, %v", v, err)
	}
	t.Logf("managed check passed in %s", time.Since(start))
}
