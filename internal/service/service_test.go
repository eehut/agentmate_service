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
	if got := apply(model.EventWorking, "turn1"); got != model.StateReady {
		t.Fatalf("late tool = %s", got)
	}
	if got := apply(model.EventWorking, "turn2"); got != model.StateWorking {
		t.Fatalf("next turn = %s", got)
	}
	if got := apply(model.EventEnded, ""); got != model.StateEnded {
		t.Fatalf("end = %s", got)
	}
	if got := apply(model.EventWorking, "turn2"); got != model.StateEnded {
		t.Fatalf("late event after end = %s", got)
	}
}

func TestProcessExitAndIdleDoNotGoStale(t *testing.T) {
	m := testManager(time.Minute)
	now := time.Now()
	s, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventStarted, Timestamp: now, ProcessPID: 123, ProcessStart: "start"})
	if err != nil {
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
	if got := m.Snapshot().Sessions[0].State; got != model.StateEnded {
		t.Fatalf("exit state = %s", got)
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
