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
