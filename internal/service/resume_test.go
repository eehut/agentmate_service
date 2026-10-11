package service

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"agentmate/internal/model"
	"agentmate/internal/process"
)

func endedResumeManager(t *testing.T) (*Manager, time.Time) {
	t.Helper()
	m := testManager(time.Minute)
	base := time.Unix(1000, 0)
	m.clock = func() time.Time { return base.Add(10 * time.Second) }
	for _, event := range []model.AgentEvent{
		{Provider: "codex", SessionID: "s", Event: model.EventStarted, CWD: "/project", ProcessPID: 123, ProcessStart: "old", Timestamp: base},
		{Provider: "codex", SessionID: "s", Event: model.EventWorking, TurnID: "closed", Timestamp: base.Add(time.Second)},
		{Provider: "codex", SessionID: "s", Event: model.EventCompleted, TurnID: "closed", Timestamp: base.Add(2 * time.Second)},
		{Provider: "codex", SessionID: "s", Event: model.EventWorking, TurnID: "old-turn", Timestamp: base.Add(3 * time.Second)},
	} {
		if _, err := m.Apply(event); err != nil {
			t.Fatal(err)
		}
	}
	m.isAlive = func(id process.Identity) (bool, error) { return id == (process.Identity{PID: 456, Start: "new"}), nil }
	if m.Expire(base.Add(5*time.Second)) != 1 {
		t.Fatal("old CLI did not end session")
	}
	m.discover = func(provider, cwd string) (process.Identity, bool) {
		if provider != "codex" || cwd != "/project" {
			t.Fatalf("unexpected discovery: %s %s", provider, cwd)
		}
		return process.Identity{PID: 456, Start: "new"}, true
	}
	return m, base
}

func TestCodexResumeWithoutSessionStart(t *testing.T) {
	for _, runtime := range []bool{false, true} {
		t.Run(map[bool]string{false: "prompt_hook", true: "runtime_turn"}[runtime], func(t *testing.T) {
			m, base := endedResumeManager(t)
			ended := m.Snapshot().Sessions[0]
			changes, cancel := m.Subscribe()
			defer cancel()
			if runtime {
				if !m.ResumeRuntimeTurn("codex", "s", "new-turn", base.Add(10*time.Second)) {
					t.Fatal("runtime turn did not recover resumed session")
				}
			} else {
				_, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking,
					SourceHook: "UserPromptSubmit", TurnID: "new-turn", Timestamp: base.Add(10 * time.Second)})
				if err != nil {
					t.Fatal(err)
				}
			}
			s := m.Snapshot().Sessions[0]
			if s.State != model.StateWorking || s.ProcessPID != 456 || s.ProcessStart != "new" || s.LastTurnID != "new-turn" ||
				s.LastMessage != "" || s.TaskSeconds != 0 || !s.TaskRunningAt.Equal(base.Add(10*time.Second)) ||
				!s.FirstSeenAt.Equal(ended.FirstSeenAt) || s.SessionShortName != ended.SessionShortName || !reflect.DeepEqual(s.LastTask, ended.LastTask) {
				t.Fatalf("resumed session: %+v", s)
			}
			select {
			case change := <-changes:
				if change.Kind != model.EventWorking || change.SessionID != "s" {
					t.Fatalf("resume change: %+v", change)
				}
			default:
				t.Fatal("resume was not published to device/source subscribers")
			}
			if m.Expire(base.Add(11*time.Second)) != 0 || m.Snapshot().Sessions[0].State != model.StateWorking {
				t.Fatal("resumed session still tracked exited CLI")
			}
			if !m.UpdateRuntimeState("codex", "s", "new-turn", model.StatePermissionRequired) {
				t.Fatal("resumed turn could not display approval wait")
			}
			waiting := m.Snapshot().Sessions[0]
			for _, turn := range []string{"old-turn", "closed"} {
				_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, SourceHook: "PostToolUse", TurnID: turn})
				if !reflect.DeepEqual(m.Snapshot().Sessions[0], waiting) {
					t.Fatal("ended CLI's tool event replaced the resumed turn")
				}
			}
			_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventCompleted, TurnID: "new-turn"})
			finished := m.Snapshot().Sessions[0]
			_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, SourceHook: "PostToolUse", TurnID: "new-turn"})
			if !reflect.DeepEqual(m.Snapshot().Sessions[0], finished) {
				t.Fatal("late tool event reopened resumed turn after completion")
			}
		})
	}
}

func TestResumeGuardsRejectLateAndUnverifiedEvents(t *testing.T) {
	for _, name := range []string{"same_turn", "closed_turn", "old_timestamp", "tool_hook", "result", "no_turn", "old_pid", "dead_pid", "invalid_pid", "discovery_failure", "old_alive", "old_lookup_error", "new_lookup_error", "same_pid_new_start"} {
		t.Run(name, func(t *testing.T) {
			m, base := endedResumeManager(t)
			before := m.Snapshot().Sessions[0]
			event := model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, SourceHook: "UserPromptSubmit", TurnID: "new-turn", Timestamp: base.Add(10 * time.Second), ProcessPID: 456, ProcessStart: "new"}
			wantResume := false
			switch name {
			case "same_turn":
				event.TurnID = "old-turn"
			case "closed_turn":
				event.TurnID = "closed"
			case "old_timestamp":
				event.Timestamp = base.Add(4 * time.Second)
			case "tool_hook":
				event.SourceHook = "PostToolUse"
			case "result":
				event.Event = model.EventCompleted
			case "no_turn":
				event.TurnID = ""
			case "old_pid":
				event.ProcessPID, event.ProcessStart = 123, "old"
			case "dead_pid":
				event.ProcessPID = 789
			case "invalid_pid", "discovery_failure":
				event.ProcessPID, event.ProcessStart = 0, ""
				m.discover = func(string, string) (process.Identity, bool) {
					return process.Identity{PID: 1}, name != "discovery_failure"
				}
			case "old_alive":
				m.isAlive = func(process.Identity) (bool, error) { return true, nil }
			case "old_lookup_error", "new_lookup_error":
				m.isAlive = func(id process.Identity) (bool, error) {
					if name == "old_lookup_error" || id.PID == 456 {
						return false, errors.New("lookup unavailable")
					}
					return false, nil
				}
			case "same_pid_new_start":
				event.ProcessPID = 123
				m.isAlive = func(id process.Identity) (bool, error) { return id.Start == "new", nil }
				wantResume = true
			}
			got, err := m.Apply(event)
			if err != nil {
				t.Fatal(err)
			}
			if wantResume {
				if got.State != model.StateWorking || got.ProcessStart != "new" {
					t.Fatal("PID reuse with new process identity did not resume")
				}
			} else if !reflect.DeepEqual(got, before) {
				t.Fatalf("unverified event changed ended session: %+v", got)
			}
		})
	}
}

func TestRuntimeResumeDoesNotCreateOrOverwriteSessions(t *testing.T) {
	m, base := endedResumeManager(t)
	before := m.Snapshot()
	for _, tc := range []struct{ provider, session, turn string }{
		{"codex", "missing", "new"}, {"claude", "s", "new"}, {"unknown", "s", "new"}, {"codex", "s", ""},
	} {
		if m.ResumeRuntimeTurn(tc.provider, tc.session, tc.turn, base.Add(10*time.Second)) {
			t.Fatal("invalid runtime resume accepted")
		}
	}
	if m.ResumeRuntimeTurn("codex", "s", "new", time.Time{}) || !reflect.DeepEqual(m.Snapshot(), before) {
		t.Fatal("invalid runtime resume mutated sessions")
	}
	_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventStarted})
	before = m.Snapshot()
	if m.ResumeRuntimeTurn("codex", "s", "new", base.Add(10*time.Second)) || !reflect.DeepEqual(m.Snapshot(), before) {
		t.Fatal("runtime resume overwrote an existing active session")
	}
}
