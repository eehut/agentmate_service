package adapter

import (
	"testing"

	"agentmate/internal/model"
)

func TestRegisteredAdaptersKeepProviderDifferences(t *testing.T) {
	for _, tc := range []struct {
		name, ownHook, otherHook string
	}{
		{"codex", "Interrupt", "StopFailure"},
		{"claude", "StopFailure", "Interrupt"},
	} {
		a, ok := Get(tc.name)
		if !ok {
			t.Fatalf("missing adapter %s", tc.name)
		}
		hooks := a.Hooks("/tmp/agentmate")["hooks"].(map[string]any)
		if _, ok := hooks[tc.ownHook]; !ok {
			t.Errorf("%s missing %s hook", tc.name, tc.ownHook)
		}
		if _, ok := hooks[tc.otherHook]; ok {
			t.Errorf("%s installed foreign hook %s", tc.name, tc.otherHook)
		}
		if event, ok := a.MapEvent(Payload{SessionID: "s", HookEventName: tc.ownHook}); !ok || event.Provider != tc.name {
			t.Errorf("%s did not map its hook: %+v, %v", tc.name, event, ok)
		}
		if _, ok := a.MapEvent(Payload{SessionID: "s", HookEventName: tc.otherHook}); ok {
			t.Errorf("%s mapped foreign hook %s", tc.name, tc.otherHook)
		}
	}
	if _, ok := Get("unknown"); ok {
		t.Fatal("unknown provider registered")
	}
}

func TestTaskResultHooks(t *testing.T) {
	for _, tc := range []struct {
		provider, hook, want string
	}{
		{"codex", "Stop", model.EventCompleted},
		{"codex", "Interrupt", model.EventCancelled},
		{"claude", "Stop", model.EventCompleted},
		{"claude", "StopFailure", model.EventFailed},
	} {
		a, _ := Get(tc.provider)
		event, ok := a.MapEvent(Payload{SessionID: "s", HookEventName: tc.hook, TurnID: "turn-1"})
		if !ok || event.Event != tc.want || event.TurnID != "turn-1" {
			t.Errorf("%s %s: %+v, ok=%v", tc.provider, tc.hook, event, ok)
		}
	}
}

func TestToolUseIDPassthrough(t *testing.T) {
	for _, tc := range []struct {
		provider, hook string
	}{
		{"claude", "PreToolUse"},
		{"claude", "PostToolUse"},
		{"codex", "PreToolUse"},
	} {
		a, _ := Get(tc.provider)
		event, ok := a.MapEvent(Payload{SessionID: "s", HookEventName: tc.hook, ToolUseID: "call_42"})
		if !ok || event.ToolUseID != "call_42" {
			t.Errorf("%s %s did not carry tool_use_id: %+v, ok=%v", tc.provider, tc.hook, event, ok)
		}
	}
	// Claude 的等待状态由 PermissionRequest / Notification(permission_prompt) 触发，
	// 关联用的 tool_use_id 来自等待前捕获的 PreToolUse 窗口，这里只验证映射不受影响。
	claude, _ := Get("claude")
	event, ok := claude.MapEvent(Payload{SessionID: "s", HookEventName: "Notification", NotificationType: "permission_prompt"})
	if !ok || event.Event != model.EventPermissionRequired {
		t.Fatalf("permission notification mapping: %+v, ok=%v", event, ok)
	}
}

func TestContextCapabilities(t *testing.T) {
	codex, _ := Get("codex")
	claude, _ := Get("claude")
	if !codex.IsContextSupported() || !claude.IsContextSupported() {
		t.Fatal("incorrect context capabilities")
	}
}

func TestCodexResumeBoundaries(t *testing.T) {
	a, _ := Get("codex")
	resumer, ok := a.(SessionResumeAdapter)
	if !ok {
		t.Fatal("Codex resume capability is not registered")
	}
	for _, tc := range []struct {
		event, hook, turn string
		want              bool
	}{
		{model.EventWorking, "UserPromptSubmit", "new", true},
		{model.EventWorking, "turn/started", "new", true},
		{model.EventWorking, "PostToolUse", "new", false},
		{model.EventWorking, "PreToolUse", "new", false},
		{model.EventWorking, "UserPromptSubmit", "", false},
		{model.EventCompleted, "UserPromptSubmit", "new", false},
	} {
		if got := resumer.IsResumeEvent(model.AgentEvent{Event: tc.event, SourceHook: tc.hook, TurnID: tc.turn}); got != tc.want {
			t.Errorf("resume boundary %+v: %v", tc, got)
		}
	}
	claude, _ := Get("claude")
	if _, ok := claude.(SessionResumeAdapter); ok {
		t.Fatal("Codex resume behavior leaked to Claude")
	}
}

func TestCodexRuntimeWaitingStatus(t *testing.T) {
	a, _ := Get("codex")
	mapper, ok := a.(RuntimeStatusAdapter)
	if !ok {
		t.Fatal("Codex runtime status is not registered")
	}
	for _, tc := range []struct {
		status string
		flags  []string
		want   string
		known  bool
	}{
		{"active", nil, model.StateWorking, true},
		{"active", []string{"waitingOnUserInput"}, model.StateWaitingForInput, true},
		{"active", []string{"waitingOnApproval"}, model.StatePermissionRequired, true},
		{"active", []string{"waitingOnUserInput", "waitingOnApproval"}, model.StatePermissionRequired, true},
		{"active", []string{"waitingOnApproval", "waitingOnUserInput"}, model.StatePermissionRequired, true},
		{"idle", nil, model.StateReady, true},
		{"notLoaded", nil, "", false},
		{"systemError", nil, "", false},
		{"unknown", nil, "", false},
	} {
		got, known := mapper.MapRuntimeStatus(tc.status, tc.flags)
		if got != tc.want || known != tc.known {
			t.Errorf("%s %v = %q, %v; want %q, %v", tc.status, tc.flags, got, known, tc.want, tc.known)
		}
	}
	claude, _ := Get("claude")
	if _, ok := claude.(RuntimeStatusAdapter); ok {
		t.Fatal("Codex runtime behavior leaked to Claude")
	}
}
