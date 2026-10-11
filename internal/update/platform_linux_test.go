package update

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestLinuxManagedUnitAndIndependentHelper(t *testing.T) {
	p := newPlatform("/home/test", "/home/test/.agentmate/bin/agentmate").(*platform)
	var launched string
	p.run = func(_ context.Context, name string, args ...string) (string, error) {
		cmd := strings.Join(args, " ")
		if name == "systemd-run" {
			launched = cmd
			return "", nil
		}
		if strings.Contains(cmd, "ExecStart") {
			return "{ path=/home/test/.agentmate/bin/agentmate ; argv[]=/home/test/.agentmate/bin/agentmate daemon -config custom ; }", nil
		}
		return "42", nil
	}
	if err := p.Managed(context.Background(), 42); err != nil {
		t.Fatal(err)
	}
	if err := p.Managed(context.Background(), 43); err == nil {
		t.Fatal("foreign PID accepted")
	}
	if err := p.Launch(context.Background(), "/private/updater", "abc"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(launched, "--user --collect --unit=agentmate-update-abc") || !strings.Contains(launched, "/private/updater update-apply") {
		t.Fatal(launched)
	}
	p.run = func(context.Context, string, ...string) (string, error) {
		return "", fmt.Errorf("user bus unavailable")
	}
	if err := p.Stop(context.Background()); err == nil {
		t.Fatal("stop failure ignored")
	}
}
