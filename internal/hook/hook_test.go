package hook

import (
	"io"
	"strings"
	"testing"
)

func TestMapEvent(t *testing.T) {
	event, ok := mapEvent("codex", Payload{SessionID: "s1", CWD: "/tmp/project", HookEventName: "PreToolUse"})
	if !ok || event.Event != "working" || event.SessionID != "s1" || event.CWD != "/tmp/project" {
		t.Fatalf("unexpected event: %+v, ok=%v", event, ok)
	}
}

func TestRunIgnoresUnknownHook(t *testing.T) {
	if err := Run("claude", "http://127.0.0.1:1", strings.NewReader(`{"session_id":"s1","hook_event_name":"MessageDisplay"}`), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
}
