package service

import (
	"reflect"
	"testing"
	"time"

	"agentmate/internal/model"
	"agentmate/internal/process"
)

func TestPreToolUseCannotResolveHookWaitingState(t *testing.T) {
	for _, state := range []string{model.EventPermissionRequired, model.EventWaitingForInput} {
		m := testManager(time.Minute)
		_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, TurnID: "t"})
		_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: state, TurnID: "t", SourceHook: "PermissionRequest"})
		waiting := m.Snapshot().Sessions[0]
		_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, TurnID: "t", SourceHook: "PreToolUse"})
		if !reflect.DeepEqual(m.Snapshot().Sessions[0], waiting) {
			t.Fatal("late PreToolUse resolved hook waiting state")
		}
		_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, TurnID: "t", SourceHook: "PostToolUse"})
		if got := m.Snapshot().Sessions[0].State; got != model.StateWorking {
			t.Fatal("hook-only session could not resume after tool completion", got)
		}
	}
}

func TestPreToolUseToolIDCorrelationResolvesWait(t *testing.T) {
	t.Run("different_id_clears_wait", func(t *testing.T) {
		m := testManager(time.Minute)
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_a"})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventPermissionRequired, SourceHook: "PermissionRequest"})
		if got := m.Snapshot().Sessions[0].State; got != model.StatePermissionRequired {
			t.Fatal("wait state not entered:", got)
		}
		// A reordered delivery of the same call must not resolve the wait.
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_a"})
		if got := m.Snapshot().Sessions[0].State; got != model.StatePermissionRequired {
			t.Fatal("reordered same-id PreToolUse resolved wait:", got)
		}
		// A different tool call means the prompt was resolved — approval completes via
		// PostToolUse, but a manual denial emits no event at all, so this is the only
		// hook-side signal that the agent moved on.
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_b"})
		if got := m.Snapshot().Sessions[0].State; got != model.StateWorking {
			t.Fatal("new tool call did not resolve wait:", got)
		}
		if ids := m.Snapshot().Sessions[0].WaitToolIDs; ids != nil {
			t.Fatal("resolved wait retained tool id snapshot:", ids)
		}
	})

	t.Run("parallel_siblings_stay_protected", func(t *testing.T) {
		m := testManager(time.Minute)
		for _, id := range []string{"call_a", "call_b", "call_c"} {
			_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: id})
		}
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventPermissionRequired, SourceHook: "Notification"})
		// The prompt can belong to any call of the batch; a late delivery of any
		// sibling is still the pre-prompt event and must not resolve the wait.
		for _, id := range []string{"call_a", "call_b", "call_c"} {
			_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: id})
			if got := m.Snapshot().Sessions[0].State; got != model.StatePermissionRequired {
				t.Fatalf("late sibling %s resolved wait: %s", id, got)
			}
		}
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_d"})
		if got := m.Snapshot().Sessions[0].State; got != model.StateWorking {
			t.Fatal("call after parallel batch did not resolve wait:", got)
		}
	})

	t.Run("late_parallel_call_matches_permission_request", func(t *testing.T) {
		m := testManager(time.Minute)
		tool := func(command string) map[string]any {
			return map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": command}}
		}
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_a", Payload: tool("a")})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventPermissionRequired, SourceHook: "PermissionRequest", Payload: tool("b")})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_b", Payload: tool("b")})
		if got := m.Snapshot().Sessions[0]; got.State != model.StatePermissionRequired || len(got.WaitToolIDs) != 1 || got.WaitToolIDs[0] != "call_b" {
			t.Fatal("late prompted call resolved wait or was not adopted:", got)
		}
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_unknown"})
		if got := m.Snapshot().Sessions[0].State; got != model.StatePermissionRequired {
			t.Fatal("call without tool input resolved correlated wait:", got)
		}
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_c", Payload: tool("c")})
		if got := m.Snapshot().Sessions[0].State; got != model.StateWorking {
			t.Fatal("call after prompted call did not resume work:", got)
		}
	})

	t.Run("unknown_parallel_call_waits_for_prompt_match", func(t *testing.T) {
		m := testManager(time.Minute)
		tool := func(command string) map[string]any {
			return map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": command}}
		}
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_a", Payload: tool("a")})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventPermissionRequired, SourceHook: "PermissionRequest", Payload: tool("b")})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_c", Payload: tool("c")})
		if got := m.Snapshot().Sessions[0].State; got != model.StatePermissionRequired {
			t.Fatal("unmatched parallel call resolved pending prompt:", got)
		}
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_b", Payload: tool("b")})
		if got := m.Snapshot().Sessions[0]; got.State != model.StatePermissionRequired || len(got.WaitToolIDs) != 1 || got.WaitToolIDs[0] != "call_b" {
			t.Fatal("prompted call did not retain wait:", got)
		}
	})

	t.Run("reordered_wait_adopts_first_id", func(t *testing.T) {
		m := testManager(time.Minute)
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "UserPromptSubmit"})
		// The prompt event arrives before its own PreToolUse (async reorder), so the
		// wait is captured without a known tool id; the first PreToolUse afterwards is
		// adopted as the waited-on call instead of resolving the wait.
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventPermissionRequired, SourceHook: "PermissionRequest"})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_x"})
		if got := m.Snapshot().Sessions[0].State; got != model.StatePermissionRequired {
			t.Fatal("first PreToolUse after unordered wait resolved it:", got)
		}
		if ids := m.Snapshot().Sessions[0].WaitToolIDs; len(ids) != 1 || ids[0] != "call_x" {
			t.Fatal("unordered wait did not adopt tool id:", ids)
		}
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_y"})
		if got := m.Snapshot().Sessions[0].State; got != model.StateWorking {
			t.Fatal("second PreToolUse did not resolve backfilled wait:", got)
		}
	})

	t.Run("completed_call_does_not_make_late_prompt_call_look_new", func(t *testing.T) {
		m := testManager(time.Minute)
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_old"})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PostToolUse", ToolUseID: "call_old"})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventPermissionRequired, SourceHook: "PermissionRequest"})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_waiting"})
		if got := m.Snapshot().Sessions[0].State; got != model.StatePermissionRequired {
			t.Fatal("late PreToolUse for the pending prompt resolved wait:", got)
		}
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_next"})
		if got := m.Snapshot().Sessions[0].State; got != model.StateWorking {
			t.Fatal("new call after denied prompt did not resolve wait:", got)
		}
	})

	t.Run("denied_call_does_not_leak_into_next_wait", func(t *testing.T) {
		m := testManager(time.Minute)
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_denied"})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventPermissionRequired, SourceHook: "PermissionRequest"})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_next"})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PostToolUse", ToolUseID: "call_next"})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventPermissionRequired, SourceHook: "PermissionRequest"})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_waiting"})
		if got := m.Snapshot().Sessions[0].State; got != model.StatePermissionRequired {
			t.Fatal("previously denied call resolved a later prompt:", got)
		}
	})

	t.Run("new_turn_discards_prior_call_ids", func(t *testing.T) {
		m := testManager(time.Minute)
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_old"})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "UserPromptSubmit"})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventPermissionRequired, SourceHook: "PermissionRequest"})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_waiting"})
		if got := m.Snapshot().Sessions[0].State; got != model.StatePermissionRequired {
			t.Fatal("prior turn ID resolved current wait:", got)
		}
	})

	t.Run("missing_ids_keep_conservative_guard", func(t *testing.T) {
		m := testManager(time.Minute)
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse", ToolUseID: "call_a"})
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventPermissionRequired, SourceHook: "PermissionRequest"})
		// An event without tool_use_id cannot prove it is a new call.
		_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventWorking, SourceHook: "PreToolUse"})
		if got := m.Snapshot().Sessions[0].State; got != model.StatePermissionRequired {
			t.Fatal("id-less PreToolUse resolved correlated wait:", got)
		}
	})

	t.Run("runtime_observer_keeps_authority", func(t *testing.T) {
		m := testManager(time.Minute)
		_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, TurnID: "t", SourceHook: "PreToolUse", ToolUseID: "call_a"})
		if !m.UpdateRuntimeState("codex", "s", "t", model.StatePermissionRequired) {
			t.Fatal("runtime wait rejected")
		}
		waiting := m.Snapshot().Sessions[0]
		if len(waiting.WaitToolIDs) != 1 || waiting.WaitToolIDs[0] != "call_a" {
			t.Fatal("runtime wait did not snapshot active call:", waiting.WaitToolIDs)
		}
		// Even a different tool id must not override an active runtime wait.
		_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, TurnID: "t", SourceHook: "PreToolUse", ToolUseID: "call_b"})
		if got := m.Snapshot().Sessions[0]; !reflect.DeepEqual(got, waiting) {
			t.Fatal("hook changed runtime-protected wait:", got)
		}
		if !m.UpdateRuntimeState("codex", "s", "t", model.StateWorking) {
			t.Fatal("runtime release rejected")
		}
		if got := m.Snapshot().Sessions[0]; got.State != model.StateWorking || got.WaitToolIDs != nil || len(got.RecentToolIDs) != 0 {
			t.Fatal("runtime observer did not clear its wait:", got)
		}
	})
}

func TestRuntimeWaitSurvivesAsyncHooksAndResumes(t *testing.T) {
	for _, state := range []string{model.StateWaitingForInput, model.StatePermissionRequired} {
		t.Run(state, func(t *testing.T) {
			m := testManager(time.Minute)
			base := time.Now()
			now := base
			m.clock = func() time.Time { return now }
			_, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, TurnID: "t"})
			if err != nil {
				t.Fatal(err)
			}
			now = base.Add(time.Second)
			if !m.UpdateRuntimeState("codex", "s", "t", state) {
				t.Fatal("waiting status rejected")
			}
			waiting := m.Snapshot().Sessions[0]
			if waiting.State != state {
				t.Fatal(waiting.State)
			}
			for _, hook := range []string{"PreToolUse", "PostToolUse"} {
				_, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, TurnID: "t", SourceHook: hook})
				if err != nil || !reflect.DeepEqual(m.Snapshot().Sessions[0], waiting) {
					t.Fatalf("%s overwrote pending wait: %v", hook, err)
				}
			}
			if m.Expire(base.Add(2*time.Minute)) != 0 {
				t.Fatal("waiting session became stale")
			}
			now = base.Add(3 * time.Minute)
			if !m.UpdateRuntimeState("codex", "s", "t", model.StateWorking) {
				t.Fatal("answered request did not resume")
			}
			if s := m.Snapshot().Sessions[0]; s.State != model.StateWorking || !s.LastEventAt.Equal(now) || !s.TaskRunningAt.Equal(base) {
				t.Fatalf("resumed session: %+v", s)
			}
			now = now.Add(time.Second)
			_, err = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, TurnID: "t", SourceHook: "PostToolUse"})
			if err != nil || m.Snapshot().Sessions[0].LastSourceHook != "PostToolUse" {
				t.Fatal("resolved wait still blocked hooks")
			}
		})
	}
}

func TestRuntimeStatusGuardsClosedAndOtherTurns(t *testing.T) {
	m := testManager(time.Minute)
	_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, TurnID: "old"})
	m.UpdateRuntimeState("codex", "s", "old", model.StatePermissionRequired)
	_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventCompleted, TurnID: "old"})
	finished := m.Snapshot().Sessions[0]
	for _, state := range []string{model.StateWorking, model.StateReady, model.StateWaitingForInput, model.StatePermissionRequired} {
		if m.UpdateRuntimeState("codex", "s", "old", state) || !reflect.DeepEqual(m.Snapshot().Sessions[0], finished) {
			t.Fatal("runtime notification reopened completed turn")
		}
	}
	// Even after the result display expires, the closed-turn guard still applies.
	m.Expire(time.Now().Add(2 * time.Minute))
	if m.UpdateRuntimeState("codex", "s", "old", model.StatePermissionRequired) {
		t.Fatal("runtime notification reopened expired result")
	}
	_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, TurnID: "new", SourceHook: "UserPromptSubmit"})
	m.UpdateRuntimeState("codex", "s", "new", model.StateWaitingForInput)
	waiting := m.Snapshot().Sessions[0]
	for _, tc := range []struct{ provider, id, turn string }{
		{"codex", "s", "old"}, {"codex", "s", ""}, {"codex", "missing", "new"}, {"claude", "s", "new"},
	} {
		if m.UpdateRuntimeState(tc.provider, tc.id, tc.turn, model.StateWorking) || !reflect.DeepEqual(m.Snapshot().Sessions[0], waiting) {
			t.Fatal("unrelated runtime status released active wait")
		}
	}
	_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventEnded})
	if m.UpdateRuntimeState("codex", "s", "new", model.StateWorking) || m.UpdateRuntimeState("codex", "s", "new", model.StatePermissionRequired) {
		t.Fatal("runtime notification reopened ended session")
	}
	if len(m.runtimeWaits) != 0 {
		t.Fatal("ended session retained wait protection")
	}
}

func TestRuntimeWaitNewTurnDisconnectAndProcessExit(t *testing.T) {
	for _, action := range []string{"new_turn", "disconnect", "closed", "process_exit"} {
		t.Run(action, func(t *testing.T) {
			m := testManager(time.Minute)
			_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, TurnID: "old", ProcessPID: 1234, ProcessStart: "start"})
			m.UpdateRuntimeState("codex", "s", "old", model.StatePermissionRequired)
			turn := "old"
			switch action {
			case "new_turn":
				turn = "new"
			case "disconnect":
				m.ClearRuntimeStates("codex")
			case "closed":
				m.ClearRuntimeState("codex", "s")
			case "process_exit":
				m.isAlive = func(process.Identity) (bool, error) { return false, nil }
				m.Expire(time.Now())
			}
			_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, TurnID: turn, SourceHook: "PostToolUse"})
			want := model.StateWorking
			if action == "process_exit" {
				want = model.StateEnded
			}
			if got := m.Snapshot().Sessions[0].State; got != want || len(m.runtimeWaits) != 0 {
				t.Fatalf("%s: state %s, retained waits %v", action, got, m.runtimeWaits)
			}
		})
	}
}

func TestRuntimeActiveDoesNotExtendInactivityAndIdleOnlyReleasesWait(t *testing.T) {
	m := testManager(time.Minute)
	base := time.Now()
	now := base
	m.clock = func() time.Time { return now }
	_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, TurnID: "t"})
	now = base.Add(2 * time.Minute)
	for _, state := range []string{model.StateWorking, model.StateReady, "unknown"} {
		if m.UpdateRuntimeState("codex", "s", "t", state) {
			t.Fatal("ordinary runtime status modified non-waiting session")
		}
	}
	if m.Expire(now) != 1 || m.Snapshot().Sessions[0].State != model.StateStale {
		t.Fatal("runtime observation masked inactivity timeout")
	}
	m.UpdateRuntimeState("codex", "s", "t", model.StateWaitingForInput)
	now = now.Add(15 * time.Second)
	m.UpdateRuntimeState("codex", "s", "t", model.StateReady)
	s := m.Snapshot().Sessions[0]
	if s.State != model.StateReady || s.LastTask != nil || !s.TaskRunningAt.IsZero() || s.TaskSeconds != 135 {
		t.Fatalf("idle release timing or invented task result: %+v", s)
	}
	if m.UpdateRuntimeState("codex", "s", "t", model.StateWaitingForInput) {
		t.Fatal("late runtime wait reopened idle turn")
	}
}
