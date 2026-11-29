package service

import (
	"bytes"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"agentmate/internal/model"
	"agentmate/internal/process"
)

func testManager(timeout time.Duration) *Manager {
	return NewManager(timeout, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestChangeInactivityTimeout(t *testing.T) {
	for _, state := range []string{model.StateWorking, model.StateThinking} {
		t.Run(state, func(t *testing.T) {
			m := testManager(5 * time.Minute)
			base := time.Now()
			m.clock = func() time.Time { return base }
			if _, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "long", Event: model.EventWorking, Timestamp: base, TurnID: "turn-1"}); err != nil {
				t.Fatal(err)
			}
			for key, session := range m.sessions {
				session.State = state
				m.sessions[key] = session
			}
			if err := m.SetInactivityTimeout(30 * time.Minute); err != nil {
				t.Fatal(err)
			}
			if got := m.Expire(base.Add(6 * time.Minute)); got != 0 {
				t.Fatal("long task expired using old timeout")
			}
			if got := m.Snapshot().Sessions[0]; !got.LastEventAt.Equal(base) {
				t.Fatal("timeout change reset event timestamp")
			}
			if err := m.SetInactivityTimeout(10 * time.Minute); err != nil {
				t.Fatal(err)
			}
			if m.Expire(base.Add(10*time.Minute)) != 1 || m.Snapshot().Sessions[0].State != model.StateStale {
				t.Fatal("shortened timeout did not apply to existing session")
			}
			if err := m.SetInactivityTimeout(time.Hour); err != nil {
				t.Fatal(err)
			}
			if m.Snapshot().Sessions[0].State != model.StateStale {
				t.Fatal("timeout change reopened stale session")
			}
			if _, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "long", Event: model.EventCompleted, Timestamp: base.Add(11 * time.Minute), TurnID: "turn-1"}); err != nil {
				t.Fatal(err)
			}
			if err := m.SetInactivityTimeout(30 * time.Minute); err != nil {
				t.Fatal(err)
			}
			if _, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "long", Event: model.EventWorking, Timestamp: base.Add(12 * time.Minute), TurnID: "turn-1"}); err != nil {
				t.Fatal(err)
			}
			if m.Snapshot().Sessions[0].State != model.StateTaskSuccess {
				t.Fatal("timeout change bypassed closed-turn guard")
			}
			for _, timeout := range []time.Duration{0, -time.Minute} {
				if m.SetInactivityTimeout(timeout) == nil || m.InactivityTimeout() != 30*time.Minute {
					t.Fatal("invalid timeout changed manager")
				}
			}
		})
	}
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
	if got := apply(model.EventCompleted, "turn1"); got != model.StateTaskSuccess {
		t.Fatalf("stop = %s", got)
	}
	if result := m.Snapshot().Sessions[0].LastTask; result == nil || result.Status != model.EventCompleted || result.TurnID != "turn1" || result.FinishedAt.IsZero() {
		t.Fatalf("completed result = %+v", result)
	}
	if got := apply(model.EventWorking, "turn1"); got != model.StateTaskSuccess {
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

// Claude Code 的 hook 不带 turn_id，且子代理工具事件与主 agent 共用 session_id、
// 异步乱序到达。Manager.Apply 会为 Claude 合成 turn，使 Stop 关闭回合后，迟到的
// 子代理工具事件（working）不再把已完成的会话打回 working。
func TestClaudeLateSubagentToolEventDoesNotReopenCompletedTurn(t *testing.T) {
	m := testManager(time.Minute)
	apply := func(event, sourceHook string) string {
		t.Helper()
		s, err := m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: event, SourceHook: sourceHook})
		if err != nil {
			t.Fatal(err)
		}
		return s.State
	}
	// 用户提交 prompt：开启第一个合成 turn。
	if got := apply(model.EventWorking, "UserPromptSubmit"); got != model.StateWorking {
		t.Fatalf("user prompt = %s", got)
	}
	// 主 agent Stop：关闭该 turn，置为 completed。
	if got := apply(model.EventCompleted, "Stop"); got != model.StateTaskSuccess {
		t.Fatalf("stop = %s", got)
	}
	if result := m.Snapshot().Sessions[0].LastTask; result == nil || result.Status != model.EventCompleted {
		t.Fatalf("completed result = %+v", result)
	}
	// 子代理工具事件在 Stop 之后迟到（working）：应被 closedTurns 守卫忽略，状态保持 ready。
	if got := apply(model.EventWorking, "PostToolUse"); got != model.StateTaskSuccess {
		t.Fatalf("late subagent tool = %s", got)
	}
	// 新一轮 UserPromptSubmit：开启新 turn，正常回到 working。
	if got := apply(model.EventWorking, "UserPromptSubmit"); got != model.StateWorking {
		t.Fatalf("next prompt = %s", got)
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
	if s.State != model.StateTaskSuccess || s.LastTask == nil || s.LastTask.Status != model.EventCompleted || s.LastTask.Message != "done" {
		t.Fatalf("completed: %+v", s)
	}
	apply(model.EventWorking, "turn2", "", 2*time.Second)
	s = apply(model.EventCancelled, "turn2", "", 3*time.Second)
	if s.State != model.StateTaskCanceled || s.LastTask == nil || s.LastTask.Status != model.EventCancelled || s.LastTask.TurnID != "turn2" || !s.LastTask.FinishedAt.Equal(now.Add(3*time.Second)) {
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
	if s.State != model.StateTaskFailed || s.LastTask == nil || s.LastTask.Status != model.EventFailed || s.LastTask.Message != "connection timeout" {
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

func TestTaskStatesExpireWithoutClearingLastResult(t *testing.T) {
	for _, tc := range []struct {
		event, state string
	}{
		{model.EventCompleted, model.StateTaskSuccess},
		{model.EventCancelled, model.StateTaskCanceled},
		{model.EventFailed, model.StateTaskFailed},
	} {
		t.Run(tc.event, func(t *testing.T) {
			m := testManager(5 * time.Minute)
			base := time.Unix(1000, 0)
			m.clock = func() time.Time { return base }
			_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventWorking, TurnID: "turn1", Timestamp: base.Add(-time.Second)})
			result, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: tc.event, TurnID: "turn1", Timestamp: base})
			if err != nil || result.State != tc.state || !result.TaskStateAt.Equal(base) {
				t.Fatalf("result state: %+v, error: %v", result, err)
			}
			_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventHeartbeat, Timestamp: base.Add(30 * time.Second)})
			if changed := m.Expire(base.Add(59 * time.Second)); changed != 0 {
				t.Fatalf("expired early: %d", changed)
			}
			if changed := m.Expire(base.Add(time.Minute)); changed != 1 {
				t.Fatalf("expiry changes: %d", changed)
			}
			s := m.Snapshot().Sessions[0]
			if s.State != model.StateReady || s.LastTask == nil || s.LastTask.Status != tc.event || !s.TaskStateAt.IsZero() {
				t.Fatalf("expired result: %+v", s)
			}
			if changed := m.Expire(base.Add(2 * time.Minute)); changed != 0 {
				t.Fatalf("repeated expiry: %d", changed)
			}
		})
	}
}

func TestTaskStateIsPreemptedByNextTurnAndCorrection(t *testing.T) {
	m := testManager(5 * time.Minute)
	base := time.Unix(1000, 0)
	apply := func(event, turn string, offset time.Duration) model.Session {
		t.Helper()
		m.clock = func() time.Time { return base.Add(offset) }
		s, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: event, TurnID: turn, Timestamp: base.Add(offset)})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	apply(model.EventWorking, "turn1", 0)
	apply(model.EventCompleted, "turn1", time.Second)
	corrected := apply(model.EventCancelled, "turn1", 2*time.Second)
	if corrected.State != model.StateTaskCanceled || !corrected.TaskStateAt.Equal(base.Add(2*time.Second)) {
		t.Fatalf("corrected state: %+v", corrected)
	}
	if got := apply(model.EventWorking, "turn1", 3*time.Second).State; got != model.StateTaskCanceled {
		t.Fatalf("late same-turn work: %s", got)
	}
	working := apply(model.EventWorking, "turn2", 4*time.Second)
	if working.State != model.StateWorking || !working.TaskStateAt.IsZero() || working.LastTask.Status != model.EventCancelled {
		t.Fatalf("next turn: %+v", working)
	}
	if changed := m.Expire(base.Add(time.Minute + 3*time.Second)); changed != 0 {
		t.Fatalf("old completion expired new turn: %d", changed)
	}
}

func TestDelayedResultGetsFullDisplayWindow(t *testing.T) {
	m := testManager(time.Minute)
	receivedAt := time.Unix(2000, 0)
	m.clock = func() time.Time { return receivedAt }
	s, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventFailed, Timestamp: receivedAt.Add(-2 * time.Minute)})
	if err != nil || !s.TaskStateAt.Equal(receivedAt) || !s.LastTask.FinishedAt.Equal(receivedAt.Add(-2*time.Minute)) {
		t.Fatalf("delayed result: %+v, error: %v", s, err)
	}
	if changed := m.Expire(receivedAt.Add(59 * time.Second)); changed != 0 {
		t.Fatalf("delayed result expired early: %d", changed)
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

func TestUpdateContextValidation(t *testing.T) {
	m := testManager(time.Minute)
	now := time.Now()
	_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventStarted, Timestamp: now})

	valid := &model.ContextUsage{UsedPercent: 40, UsedTokens: 80000, WindowTokens: 200000, UpdatedAt: now}
	if !m.UpdateContext("codex", "s", valid) {
		t.Fatal("valid update rejected")
	}
	if got := m.Snapshot().Sessions[0].ContextUsage; got == nil || got.UsedPercent != 40 {
		t.Fatalf("context not stored: %+v", got)
	}

	// stale timestamp rejected
	older := &model.ContextUsage{UsedPercent: 10, UsedTokens: 20000, WindowTokens: 200000, UpdatedAt: now.Add(-time.Second)}
	if m.UpdateContext("codex", "s", older) {
		t.Fatal("stale timestamp accepted")
	}
	if got := m.Snapshot().Sessions[0].ContextUsage; got.UsedPercent != 40 {
		t.Fatalf("stale update overwrote newer value: %+v", got)
	}

	// nil clears
	if !m.UpdateContext("codex", "s", nil) {
		t.Fatal("nil clear rejected")
	}
	if got := m.Snapshot().Sessions[0].ContextUsage; got != nil {
		t.Fatalf("nil did not clear context: %+v", got)
	}

	// unknown session
	if m.UpdateContext("codex", "unknown", valid) {
		t.Fatal("unknown session accepted")
	}

	// invalid provider
	if m.UpdateContext("gemini", "s", valid) {
		t.Fatal("invalid provider accepted")
	}

	// empty session id
	if m.UpdateContext("codex", "", valid) {
		t.Fatal("empty session id accepted")
	}

	// invalid data: zero window
	if m.UpdateContext("codex", "s", &model.ContextUsage{UsedPercent: 10, WindowTokens: 0, UpdatedAt: now}) {
		t.Fatal("zero window accepted")
	}

	// invalid data: negative percent
	if m.UpdateContext("codex", "s", &model.ContextUsage{UsedPercent: -1, UsedTokens: 100, WindowTokens: 200000, UpdatedAt: now}) {
		t.Fatal("negative percent accepted")
	}

	// invalid data: percent > 100
	if m.UpdateContext("codex", "s", &model.ContextUsage{UsedPercent: 101, UsedTokens: 100, WindowTokens: 200000, UpdatedAt: now}) {
		t.Fatal("percent > 100 accepted")
	}
}

func TestUpdateContextRejectsEndedSession(t *testing.T) {
	m := testManager(time.Minute)
	now := time.Now()
	_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventStarted, Timestamp: now})
	_, _ = m.Apply(model.AgentEvent{Provider: "claude", SessionID: "s", Event: model.EventEnded, Timestamp: now.Add(time.Second)})
	usage := &model.ContextUsage{UsedPercent: 50, UsedTokens: 100000, WindowTokens: 200000, UpdatedAt: now.Add(2 * time.Second)}
	if m.UpdateContext("claude", "s", usage) {
		t.Fatal("ended session accepted context update")
	}
}

func TestContextUsageClearedOnStartAndEnd(t *testing.T) {
	m := testManager(time.Minute)
	now := time.Now()
	_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventStarted, Timestamp: now})
	m.UpdateContext("codex", "s", &model.ContextUsage{UsedPercent: 60, UsedTokens: 120000, WindowTokens: 200000, UpdatedAt: now})
	if got := m.Snapshot().Sessions[0].ContextUsage; got == nil {
		t.Fatal("context not set before end")
	}
	_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventEnded, Timestamp: now.Add(time.Second)})
	if got := m.Snapshot().Sessions[0].ContextUsage; got != nil {
		t.Fatalf("context not cleared on end: %+v", got)
	}
}

func TestExpireRetriesPIDDiscovery(t *testing.T) {
	m := testManager(time.Minute)
	now := time.Now()
	// session starts without a PID (discover returns false at start)
	m.discover = func(provider, cwd string) (process.Identity, bool) { return process.Identity{}, false }
	_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventStarted, CWD: "/tmp/proj", Timestamp: now})
	if got := m.Snapshot().Sessions[0].ProcessPID; got != 0 {
		t.Fatalf("unexpected PID at start: %d", got)
	}
	// on next Expire, discover succeeds
	m.discover = func(provider, cwd string) (process.Identity, bool) {
		if provider != "codex" || cwd != "/tmp/proj" {
			t.Fatalf("discover called with provider=%s cwd=%s", provider, cwd)
		}
		return process.Identity{PID: 999, Start: "start-time"}, true
	}
	m.isAlive = func(id process.Identity) (bool, error) { return true, nil }
	m.Expire(now.Add(5 * time.Second))
	got := m.Snapshot().Sessions[0]
	if got.ProcessPID != 999 || got.ProcessStart != "start-time" {
		t.Fatalf("PID not updated by discovery: %+v", got)
	}
}

func TestExpireDiscoveryFailureDoesNotChangePID(t *testing.T) {
	m := testManager(time.Minute)
	now := time.Now()
	m.discover = func(provider, cwd string) (process.Identity, bool) { return process.Identity{}, false }
	_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventStarted, CWD: "/tmp/proj", Timestamp: now})
	m.isAlive = func(id process.Identity) (bool, error) { return true, nil }
	m.Expire(now.Add(5 * time.Second))
	if got := m.Snapshot().Sessions[0].ProcessPID; got != 0 {
		t.Fatalf("PID changed despite discovery failure: %d", got)
	}
}

func TestExpireSkipsDiscoveryForEndedSessions(t *testing.T) {
	m := testManager(time.Minute)
	now := time.Now()
	_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventStarted, CWD: "/tmp/proj", Timestamp: now})
	_, _ = m.Apply(model.AgentEvent{Provider: "codex", SessionID: "s", Event: model.EventEnded, Timestamp: now.Add(time.Second)})
	called := false
	m.discover = func(provider, cwd string) (process.Identity, bool) {
		called = true
		return process.Identity{PID: 1, Start: "x"}, true
	}
	m.Expire(now.Add(2 * time.Second))
	if called {
		t.Fatal("discover called for ended session")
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

func TestTaskTimingAcrossStaleAndCompletion(t *testing.T) {
	m := testManager(5 * time.Second)
	base := time.Unix(1000, 0)
	apply := func(event string, at time.Time) {
		t.Helper()
		if _, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "timed", Event: event, Timestamp: at, TurnID: "turn-1"}); err != nil {
			t.Fatal(err)
		}
	}
	apply(model.EventWorking, base)
	if changed := m.Expire(base.Add(6 * time.Second)); changed != 1 {
		t.Fatalf("expire changed %d", changed)
	}
	s := m.Snapshot().Sessions[0]
	if s.State != model.StateStale || s.TaskSeconds != 6 || !s.TaskRunningAt.IsZero() {
		t.Fatalf("stale timing: %+v", s)
	}
	apply(model.EventWorking, base.Add(10*time.Second))
	apply(model.EventCompleted, base.Add(14*time.Second))
	s = m.Snapshot().Sessions[0]
	if s.TaskSeconds != 10 || !s.TaskRunningAt.IsZero() || s.LastTask.Status != model.EventCompleted {
		t.Fatalf("completed timing: %+v", s)
	}
}

func TestSessionLifecycleLogsAndIgnoredEventDebug(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	m := NewManager(time.Minute, logger)
	if _, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "session-abcd1234", Event: model.EventWorking, TurnID: "turn-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "session-abcd1234", Event: model.EventCompleted, TurnID: "turn-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "session-abcd1234", Event: model.EventWorking, TurnID: "turn-1"}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "session created") || !strings.Contains(out, "session state changed") || !strings.Contains(out, "from=working") || !strings.Contains(out, "to=task_success") {
		t.Fatalf("missing session lifecycle logs: %s", out)
	}
	if !strings.Contains(out, "session event ignored") || !strings.Contains(out, "reason=closed_turn") {
		t.Fatalf("missing ignored-event debug log: %s", out)
	}
}

func TestSessionShortNamesStableAcrossProviders(t *testing.T) {
	m := NewManager(time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil)))
	a, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "same", Event: model.EventStarted})
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.Apply(model.AgentEvent{Provider: "claude", SessionID: "same", Event: model.EventStarted})
	if err != nil {
		t.Fatal(err)
	}
	again, err := m.Apply(model.AgentEvent{Provider: "codex", SessionID: "same", Event: model.EventWorking})
	if err != nil {
		t.Fatal(err)
	}
	if a.HostLabel != "LOCAL" || a.SessionShortName != "S1" || b.SessionShortName != "S2" || again.SessionShortName != a.SessionShortName {
		t.Fatal(a, b, again)
	}
}

func TestAgyLifecycleAndContextRejection(t *testing.T) {
	m := NewManager(time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := m.Apply(model.AgentEvent{Provider: "agy", SessionID: "conv-1", Event: model.EventStarted, SourceHook: "SessionStart", CWD: "/tmp/proj"}); err != nil {
		t.Fatal(err)
	}
	if m.UpdateContext("agy", "conv-1", &model.ContextUsage{UsedPercent: 10, UsedTokens: 10, WindowTokens: 100}) {
		t.Fatal("UpdateContext should reject providers without context support")
	}
	if s, err := m.Apply(model.AgentEvent{Provider: "agy", SessionID: "conv-1", Event: model.EventWorking, SourceHook: "PreInvocation"}); err != nil || s.State != model.StateWorking {
		t.Fatalf("PreInvocation state = %+v, err=%v", s, err)
	}
	if s, err := m.Apply(model.AgentEvent{Provider: "agy", SessionID: "conv-1", Event: model.EventCancelled, SourceHook: "Stop"}); err != nil || s.State != model.StateTaskCanceled || s.LastTask == nil || s.LastTask.Status != model.EventCancelled {
		t.Fatalf("Stop cancel state = %+v, err=%v", s, err)
	}
	if s, err := m.Apply(model.AgentEvent{Provider: "agy", SessionID: "conv-1", Event: model.EventWorking, SourceHook: "PreInvocation"}); err != nil || s.State != model.StateWorking {
		t.Fatalf("next turn PreInvocation state = %+v, err=%v", s, err)
	}
}
