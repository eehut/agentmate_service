package service

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"agentmate/internal/model"
	"agentmate/internal/process"
)

func testManager(timeout time.Duration) *Manager {
	return NewManager(timeout, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestApplyAndAggregate(t *testing.T) {
	m := testManager(time.Minute)
	now := time.Now()
	if _, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "a", Event: model.EventWorking, Timestamp: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply(model.AgentEvent{Provider: "claude", SessionID: "a", Event: model.EventPermissionRequired, Timestamp: now}); err != nil {
		t.Fatal(err)
	}
	s := m.Snapshot()
	if s.Total != 2 || s.OverallState != model.StatePermissionRequired {
		t.Fatalf("unexpected status: %+v", s)
	}
}

func TestExpire(t *testing.T) {
	m := testManager(time.Minute)
	now := time.Now()
	_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "a", Event: model.EventWorking, Timestamp: now})
	m.Expire(now.Add(time.Minute))
	if got := m.Snapshot().Sessions[0].State; got != model.StateStale {
		t.Fatalf("state = %s", got)
	}
}

func TestCodexTurnLifecycleAndLateToolEvent(t *testing.T) {
	m := testManager(time.Minute)
	apply := func(event, turn string) string {
		t.Helper()
		s, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: event, TurnID: turn})
		if err != nil {
			t.Fatal(err)
		}
		return s.State
	}
	if got := apply(model.EventStarted, ""); got != model.StateReady {
		t.Fatalf("started = %s", got)
	}
	if got := apply(model.EventWorking, "turn1"); got != model.StateWorking {
		t.Fatalf("working = %s", got)
	}
	if got := apply(model.EventCompleted, "turn1"); got != model.StateReady {
		t.Fatalf("stop = %s", got)
	}
	if result := m.Snapshot().Sessions[0].LastTask; result == nil || result.Status != model.EventCompleted || result.TurnID != "turn1" || result.FinishedAt.IsZero() {
		t.Fatalf("completed result = %+v", result)
	}
	if got := apply(model.EventWorking, "turn1"); got != model.StateReady {
		t.Fatalf("late tool = %s", got)
	}
	if got := apply(model.EventWorking, "turn2"); got != model.StateWorking {
		t.Fatalf("next turn = %s", got)
	}
	if result := m.Snapshot().Sessions[0].LastTask; result == nil || result.TurnID != "turn1" {
		t.Fatalf("previous result during next turn = %+v", result)
	}
	if got := apply(model.EventEnded, ""); got != model.StateEnded {
		t.Fatalf("end = %s", got)
	}
	if got := apply(model.EventWorking, "turn2"); got != model.StateEnded {
		t.Fatalf("late event after end = %s", got)
	}
}

func TestTaskResultIsSeparateFromSessionState(t *testing.T) {
	m := testManager(time.Minute)
	now := time.Now()
	apply := func(event, turn, message string, offset time.Duration) model.Session {
		t.Helper()
		s, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: event, TurnID: turn, Message: message, Timestamp: now.Add(offset)})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	apply(model.EventWorking, "turn1", "", 0)
	s := apply(model.EventCompleted, "turn1", "done", time.Second)
	if s.State != model.StateReady || s.LastTask == nil || s.LastTask.Status != model.EventCompleted || s.LastTask.Message != "done" {
		t.Fatalf("completed: %+v", s)
	}
	apply(model.EventWorking, "turn2", "", 2*time.Second)
	s = apply(model.EventCancelled, "turn2", "", 3*time.Second)
	if s.State != model.StateReady || s.LastTask == nil || s.LastTask.Status != model.EventCancelled || s.LastTask.TurnID != "turn2" || !s.LastTask.FinishedAt.Equal(now.Add(3*time.Second)) {
		t.Fatalf("cancelled: %+v", s)
	}
	if got := apply(model.EventCompleted, "turn2", "late stop", 4*time.Second); got.LastTask.Status != model.EventCancelled {
		t.Fatalf("late stop replaced cancellation: %+v", got.LastTask)
	}
	apply(model.EventWorking, "turn3", "", 5*time.Second)
	if got := apply(model.EventCompleted, "turn1", "late prior stop", 5*time.Second); got.State != model.StateWorking || got.LastTask.Status != model.EventCancelled {
		t.Fatalf("old turn changed active turn: %+v", got)
	}
	s = apply(model.EventFailed, "turn3", "connection timeout", 6*time.Second)
	if s.State != model.StateReady || s.LastTask == nil || s.LastTask.Status != model.EventFailed || s.LastTask.Message != "connection timeout" {
		t.Fatalf("failed: %+v", s)
	}
	s = apply(model.EventEnded, "", "", 7*time.Second)
	if s.State != model.StateEnded || s.LastTask.Status != model.EventFailed {
		t.Fatalf("ended: %+v", s)
	}
}

func TestInterruptCorrectsStopForSameTurn(t *testing.T) {
	m := testManager(time.Minute)
	_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventCompleted, TurnID: "turn1"})
	s, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventCancelled, TurnID: "turn1"})
	if err != nil || s.LastTask == nil || s.LastTask.Status != model.EventCancelled {
		t.Fatalf("interrupt after stop: %+v, err=%v", s, err)
	}
}

func TestProcessExitAndIdleDoNotGoStale(t *testing.T) {
	m := testManager(time.Minute)
	now := time.Now()
	s, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventStarted, Timestamp: now, ProcessPID: 123, ProcessStart: "start"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventCompleted, TurnID: "turn1", Timestamp: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	m.isAlive = func(id process.Identity) (bool, error) { return true, nil }
	m.Expire(now.Add(2 * time.Minute))
	if got := m.Snapshot().Sessions[0].State; got != model.StateReady {
		t.Fatalf("idle state = %s", got)
	}
	m.isAlive = func(id process.Identity) (bool, error) {
		if id.PID != s.ProcessPID || id.Start != s.ProcessStart {
			t.Fatalf("identity = %+v", id)
		}
		return false, nil
	}
	m.Expire(now.Add(3 * time.Minute))
	if got := m.Snapshot().Sessions[0]; got.State != model.StateEnded || got.LastTask == nil || got.LastTask.Status != model.EventCompleted {
		t.Fatalf("exit state and result = %+v", got)
	}
}

func TestClaudeProcessExitEndsAnyActiveState(t *testing.T) {
	m := testManager(time.Hour)
	now := time.Now()
	s, err := m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventPermissionRequired, Timestamp: now, ProcessPID: 321, ProcessStart: "claude-start"})
	if err != nil {
		t.Fatal(err)
	}
	m.isAlive = func(id process.Identity) (bool, error) {
		if id != (process.Identity{PID: 321, Start: "claude-start"}) {
			t.Fatalf("identity = %+v", id)
		}
		return false, nil
	}
	if changed := m.Expire(now.Add(5 * time.Second)); changed != 1 {
		t.Fatalf("changed = %d", changed)
	}
	got := m.Snapshot().Sessions[0]
	if got.State != model.StateEnded || got.ProcessPID != s.ProcessPID || got.LastMessage != "Agent process exited" {
		t.Fatalf("session after process exit = %+v", got)
	}
}
