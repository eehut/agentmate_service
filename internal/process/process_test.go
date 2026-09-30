package process

import (
	"os"
	"testing"
)

func TestCodexCommandIdentification(t *testing.T) {
	for command, want := range map[string]bool{
		"/usr/local/bin/codex --help":                       true,
		"/bin/sh -c '/opt/agentmate hook --provider codex'": false,
		"agentmate hook --provider codex":                   false,
	} {
		if got := isCodex(command); got != want {
			t.Errorf("isCodex(%q) = %v", command, got)
		}
	}
}

func TestCurrentProcessIdentity(t *testing.T) {
	_, start, _, err := details(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	alive, err := Alive(Identity{PID: os.Getpid(), Start: start})
	if err != nil || !alive {
		t.Fatalf("current process alive=%v err=%v", alive, err)
	}
	alive, err = Alive(Identity{PID: os.Getpid(), Start: start + "-changed"})
	if err != nil || alive {
		t.Fatalf("reused PID alive=%v err=%v", alive, err)
	}
}
