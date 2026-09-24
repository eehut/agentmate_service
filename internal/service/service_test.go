package service

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"agentmate/internal/model"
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
	if got := m.Snapshot().Sessions[0].State; got != model.StateOffline {
		t.Fatalf("state = %s", got)
	}
}
