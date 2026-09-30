package hook

import (
	"agentmate/internal/adapter"
	"io"
	"strings"
	"testing"
)

func TestMapEvent(t *testing.T) {
	event, ok := adapter.CodexAdapter{}.MapEvent(Payload{SessionID: "s1", CWD: "/tmp/project", HookEventName: "PreToolUse"})
	if !ok || event.Event != "working" || event.SessionID != "s1" || event.CWD != "/tmp/project" {
		t.Fatalf("unexpected event: %+v, ok=%v", event, ok)
	}
}

func TestCodexLifecycleMapping(t *testing.T) {
	for hook, want := range map[string]string{"SessionStart": "started", "Stop": "completed", "Interrupt": "completed", "SessionEnd": "ended", "PermissionRequest": "permission_required"} {
		event, ok := adapter.CodexAdapter{}.MapEvent(Payload{SessionID: "s1", HookEventName: hook, TurnID: "t1"})
		if !ok || event.Event != want || event.TurnID != "t1" {
			t.Fatalf("hook %s: event=%+v ok=%v", hook, event, ok)
		}
	}
}

func TestRunIgnoresUnknownHook(t *testing.T) {
	if err := Run("claude", "http://127.0.0.1:1", strings.NewReader(`{"session_id":"s1","hook_event_name":"MessageDisplay"}`), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
}
