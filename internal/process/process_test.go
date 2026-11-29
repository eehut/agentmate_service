package process

import (
	"agentmate/internal/adapter"
	"os"
	"testing"
)

func TestCodexCommandIdentification(t *testing.T) {
	for command, want := range map[string]bool{
		"/usr/local/bin/codex --help":                       true,
		"/usr/local/bin/codex":                              true,
		"/usr/local/bin/codex exec task":                    true,
		"/opt/codex app-server --listen unix://":            false,
		"/opt/codex app-server daemon pid-update-loop":      false,
		"/bin/sh -c '/opt/agentmate hook --provider codex'": false,
		"agentmate hook --provider codex":                   false,
	} {
		if got := (adapter.CodexAdapter{}).IsCLI(command); got != want {
			t.Errorf("isCodex(%q) = %v", command, got)
		}
	}
}

func TestDiscoverSkipsSharedAppServer(t *testing.T) {
	type entry struct {
		parent  int
		start   string
		command string
	}
	processes := map[int]entry{
		10: {20, "hook", "/opt/agentmate hook --provider codex"},
		20: {30, "shell", "/bin/sh -c /opt/agentmate"},
		30: {40, "server", "/opt/codex app-server --listen unix:// --managed-daemon"},
		40: {50, "manager", "/opt/codex app-server daemon pid-update-loop"},
		50: {1, "launcher", "/opt/codex"},
	}
	lookup := func(pid int) (int, string, string, error) {
		p, ok := processes[pid]
		if !ok {
			return 0, "", "", os.ErrNotExist
		}
		return p.parent, p.start, p.command, nil
	}
	for _, hookPID := range []int{10, 20} {
		if got, ok := discoverFrom("codex", hookPID, lookup); ok {
			t.Fatalf("hook ancestor %d associated with shared server: %+v", hookPID, got)
		}
	}
}

func TestDiscoverDirectCLI(t *testing.T) {
	lookup := func(pid int) (int, string, string, error) {
		switch pid {
		case 10:
			return 20, "hook", "/opt/agentmate hook --provider codex", nil
		case 20:
			return 30, "shell", "/bin/sh -c /opt/agentmate", nil
		case 30:
			return 1, "cli-start", "/opt/codex", nil
		default:
			return 0, "", "", os.ErrNotExist
		}
	}
	got, ok := discoverFrom("codex", 10, lookup)
	if !ok || got != (Identity{PID: 30, Start: "cli-start"}) {
		t.Fatalf("direct CLI identity = %+v, found=%v", got, ok)
	}
}

func TestClaudeCLIIdentification(t *testing.T) {
	for command, want := range map[string]bool{
		"/usr/local/bin/claude": true,
		"node /home/user/.npm-global/lib/node_modules/@anthropic-ai/claude-code/cli.js": true,
		"node /tmp/claude-tools/run.js":    false,
		"agentmate hook --provider claude": false,
	} {
		if got := (adapter.ClaudeAdapter{}).IsCLI(command); got != want {
			t.Errorf("isClaude(%q) = %v, want %v", command, got, want)
		}
	}
}

func TestAgyCLIIdentification(t *testing.T) {
	for command, want := range map[string]bool{
		"/usr/local/bin/agy":        true,
		"agy":                       true,
		"/opt/bin/agy -p fix tests": true,
		"agy.exe":                   true,
		"/bin/sh -c '/opt/agentmate hook --provider agy'": false,
		"agentmate hook --provider agy":                   false,
	} {
		if got := (adapter.AgyAdapter{}).IsCLI(command); got != want {
			t.Errorf("isAgy(%q) = %v, want %v", command, got, want)
		}
	}
}

func TestUniqueRootCollapsesWrapperAndNativeCLI(t *testing.T) {
	got, ok := uniqueRoot([]candidate{
		{Identity: Identity{PID: 100, Start: "node"}, Parent: 1},
		{Identity: Identity{PID: 101, Start: "native"}, Parent: 100},
	})
	if !ok || got != (Identity{PID: 100, Start: "node"}) {
		t.Fatalf("uniqueRoot = %+v, found=%v", got, ok)
	}
	if _, ok := uniqueRoot([]candidate{
		{Identity: Identity{PID: 100, Start: "first"}, Parent: 1},
		{Identity: Identity{PID: 200, Start: "second"}, Parent: 1},
	}); ok {
		t.Fatal("multiple independent CLI roots should be ambiguous")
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
