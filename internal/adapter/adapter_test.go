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
	agy, ok := Get("agy")
	if !ok || !codex.IsContextSupported() || !claude.IsContextSupported() || agy.IsContextSupported() {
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

func TestAgyAdapterMappingAndConfig(t *testing.T) {
	a, ok := Get("agy")
	if !ok {
		t.Fatal("missing agy adapter")
	}
	if a.DisplayName() != "Antigravity" || a.CLIName() != "agy" || a.LegacyTOMLPath("/home/u") != "" {
		t.Fatalf("unexpected agy metadata: display=%q cli=%q", a.DisplayName(), a.CLIName())
	}
	if got := a.ConfigPath("/home/u"); got != "/home/u/.gemini/config/hooks.json" {
		t.Fatalf("agy config path = %q", got)
	}
	if _, ok := a.(RuntimeStatusAdapter); ok {
		t.Fatal("Codex runtime behavior leaked to AGY")
	}
	if _, ok := a.(SessionResumeAdapter); ok {
		t.Fatal("Codex resume behavior leaked to AGY")
	}
	responder, ok := a.(HookResponseAdapter)
	if !ok || string(responder.HookResponse(Payload{})) != "{}\n" {
		t.Fatalf("unexpected agy hook response: ok=%v", ok)
	}

	// Hooks must live under top-level "agentmate" and omit PreToolUse so permission
	// decisions are never altered.
	hooks := a.Hooks("/tmp/agentmate")
	group, ok := hooks["agentmate"].(map[string]any)
	if !ok {
		t.Fatalf("missing agentmate hook group: %#v", hooks)
	}
	for _, ev := range []string{"SessionStart", "PreInvocation", "PostToolUse", "PostInvocation", "Stop"} {
		if _, exists := group[ev]; !exists {
			t.Errorf("agy hooks missing %s", ev)
		}
	}
	if _, exists := group["PreToolUse"]; exists {
		t.Fatal("agy hooks must not register PreToolUse")
	}
	postTools := group["PostToolUse"].([]any)
	if postTools[0].(map[string]any)["matcher"] != "*" {
		t.Fatalf("unexpected PostToolUse matcher: %#v", postTools)
	}

	// Verify camelCase payload normalization and event mapping.
	cases := []struct {
		name      string
		raw       map[string]any
		wantEvent string
		wantMsg   string
		wantCWD   string
		wantTool  string
		wantModel string
	}{
		{
			name:      "SessionStart workspace fallback",
			raw:       map[string]any{"conversationId": "c1", "hookEventName": "SessionStart", "workspacePaths": []any{"/repo"}, "modelName": "auto"},
			wantEvent: model.EventStarted,
			wantCWD:   "/repo",
			wantModel: "auto",
		},
		{
			name:      "PreInvocation",
			raw:       map[string]any{"conversationId": "c1", "hookEventName": "PreInvocation", "cwd": "/repo/sub"},
			wantEvent: model.EventWorking,
			wantCWD:   "/repo/sub",
		},
		{
			name:      "PostToolUse",
			raw:       map[string]any{"conversationId": "c1", "hookEventName": "PostToolUse", "cwd": "/repo", "toolCall": map[string]any{"id": "toolu_7", "name": "run_command"}},
			wantEvent: model.EventWorking,
			wantCWD:   "/repo",
			wantTool:  "toolu_7",
		},
		{
			name:      "PostInvocation",
			raw:       map[string]any{"conversationId": "c1", "hookEventName": "PostInvocation", "cwd": "/repo"},
			wantEvent: model.EventWorking,
			wantCWD:   "/repo",
		},
		{
			name:      "Stop normal",
			raw:       map[string]any{"conversationId": "c1", "hookEventName": "Stop", "terminationReason": "NO_TOOL_CALL"},
			wantEvent: model.EventCompleted,
		},
		{
			name:      "Stop canceled",
			raw:       map[string]any{"conversationId": "c1", "hookEventName": "Stop", "terminationReason": "USER_CANCELED"},
			wantEvent: model.EventCancelled,
		},
		{
			name:      "Stop error with message",
			raw:       map[string]any{"conversationId": "c1", "hookEventName": "Stop", "terminationReason": "ERROR", "error": "rate limit"},
			wantEvent: model.EventFailed,
			wantMsg:   "rate limit",
		},
		{
			name:      "Stop budget exceeded without error text",
			raw:       map[string]any{"conversationId": "c1", "hookEventName": "Stop", "terminationReason": "MAX_TOKEN_BUDGET_EXCEEDED"},
			wantEvent: model.EventFailed,
			wantMsg:   "MAX_TOKEN_BUDGET_EXCEEDED",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev, ok := a.MapEvent(Payload{Raw: tc.raw})
			if !ok {
				t.Fatalf("event not mapped: %#v", tc.raw)
			}
			if ev.Provider != "agy" || ev.SessionID != "c1" || ev.Event != tc.wantEvent ||
				ev.Message != tc.wantMsg || ev.CWD != tc.wantCWD || ev.ToolUseID != tc.wantTool || ev.Model != tc.wantModel {
				t.Fatalf("unexpected mapped event: %+v", ev)
			}
		})
	}
	if _, ok := a.MapEvent(Payload{Raw: map[string]any{"conversationId": "c1", "hookEventName": "Unknown"}}); ok {
		t.Fatal("unknown AGY event should be ignored")
	}
}
