package update

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
