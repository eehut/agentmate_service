package service

import (
	"time"

	"agentmate/internal/adapter"
	"agentmate/internal/model"
	"agentmate/internal/process"
)

// Keep the ended CLI's last turn closed even after another CLI resumes the
// same session, so its delayed tool events cannot replace the new turn.
func (m *Manager) closeEndedTurn(key, turnID string) {
	if turnID == "" {
		return
	}
	if m.closedTurns[key] == nil {
		m.closedTurns[key] = make(map[string]string)
	}
	if _, closed := m.closedTurns[key][turnID]; !closed {
		m.closedTurns[key][turnID] = model.EventEnded
	}
	if len(m.closedTurns[key]) > 32 {
		m.closedTurns[key] = map[string]string{turnID: m.closedTurns[key][turnID]}
	}
}

// resumeProcess runs with the manager lock held. A fresh turn alone is not
// sufficient: delayed hooks from the old CLI must not revive ended sessions.
func (m *Manager) resumeProcess(s model.Session, event model.AgentEvent, at time.Time) (process.Identity, bool) {
	a, known := adapter.Get(event.Provider)
	resumer, supported := a.(adapter.SessionResumeAdapter)
	if !known || !supported || !resumer.IsResumeEvent(event) || !at.After(s.LastEventAt) ||
		event.TurnID == s.LastTurnID || s.ProcessPID <= 1 || s.ProcessStart == "" {
		return process.Identity{}, false
	}
	if _, closed := m.closedTurns[event.Provider+":"+event.SessionID][event.TurnID]; closed {
		return process.Identity{}, false
	}
	old := process.Identity{PID: s.ProcessPID, Start: s.ProcessStart}
	if alive, err := m.isAlive(old); err != nil || alive {
		return process.Identity{}, false
	}
	id := process.Identity{PID: event.ProcessPID, Start: event.ProcessStart}
	if id.PID <= 1 || id.Start == "" {
		// A shared app-server is outside the CLI's ancestry. Discovery must
		// resolve a unique CLI tree in the session's original directory.
		var found bool
		id, found = m.discover(s.Provider, s.CWD)
		if !found {
			return process.Identity{}, false
		}
	}
	if id.PID <= 1 || id.Start == "" || id == old {
		return process.Identity{}, false
	}
	alive, err := m.isAlive(id)
	return id, err == nil && alive
}

// ResumeRuntimeTurn recovers only an existing ended session. Normal runtime
// observations retain UpdateRuntimeState's guards and inactivity semantics.
func (m *Manager) ResumeRuntimeTurn(provider, sessionID, turnID string, startedAt time.Time) bool {
	if startedAt.IsZero() {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	key := provider + ":" + sessionID
	s, exists := m.sessions[key]
	if !exists {
		s, exists = m.deleted[key]
	}
	if !exists || s.State != model.StateEnded {
		return false
	}
	event := model.AgentEvent{Provider: provider, SessionID: sessionID, Event: model.EventWorking,
		SourceHook: "turn/started", TurnID: turnID, Timestamp: startedAt}
	s, err := m.applyLocked(event, key, startedAt, m.clock())
	return err == nil && s.State != model.StateEnded
}
