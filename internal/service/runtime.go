package service

import (
	"time"

	"agentmate/internal/model"
)

// UpdateRuntimeState projects a provider's live waiting flags onto an existing
// turn. Ordinary active/idle observations only release a wait; they never start
// work, refresh inactivity timers, or invent a task result.
func (m *Manager) UpdateRuntimeState(provider, sessionID, turnID, state string) bool {
	if turnID == "" {
		return false
	}
	waiting := state == model.StateWaitingForInput || state == model.StatePermissionRequired
	if !waiting && state != model.StateWorking && state != model.StateReady {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	key := provider + ":" + sessionID
	s, ok := m.sessions[key]
	if !ok || s.LastTurnID != turnID || s.State == model.StateEnded || isTaskState(s.State) {
		return false
	}
	if _, closed := m.closedTurns[key][turnID]; closed {
		return false
	}
	if waiting {
		if !isActiveState(s.State) && s.State != model.StateStale {
			return false
		}
		if m.runtimeWaits == nil {
			m.runtimeWaits = make(map[string]string)
		}
		m.runtimeWaits[key] = turnID
	} else {
		_, protected := m.runtimeWaits[key]
		delete(m.runtimeWaits, key)
		if !protected && s.State != model.StateWaitingForInput && s.State != model.StatePermissionRequired {
			return false
		}
	}
	if s.State == state {
		return true
	}
	now := m.clock()
	oldState := s.State
	if waiting && !isWaitState(oldState) {
		s.WaitToolIDs = append([]string(nil), s.RecentToolIDs...)
		s.WaitToolSignature = ""
	} else if !waiting && isWaitState(oldState) {
		for _, id := range s.WaitToolIDs {
			s.RecentToolIDs = removeToolID(s.RecentToolIDs, id)
			s.ToolSignatures = withoutToolSignature(s.ToolSignatures, id)
		}
		s.WaitToolIDs = nil
		s.WaitToolSignature = ""
	}
	s.State, s.LastEventAt, s.LastSourceHook = state, now, "thread/status/changed"
	s.LastEvent = model.EventWorking
	if waiting {
		s.LastEvent = state
	} else if state == model.StateReady {
		s.LastEvent = model.EventHeartbeat
	}
	if isActiveState(state) && !isActiveState(oldState) {
		s.TaskRunningAt = now
	} else if !isActiveState(state) && !s.TaskRunningAt.IsZero() {
		if seconds := now.Sub(s.TaskRunningAt) / time.Second; seconds > 0 {
			if uint64(s.TaskSeconds)+uint64(seconds) > uint64(^uint32(0)) {
				s.TaskSeconds = ^uint32(0)
			} else {
				s.TaskSeconds += uint32(seconds)
			}
		}
		s.TaskRunningAt = time.Time{}
	}
	m.sessions[key] = s
	kind := ""
	if waiting {
		kind = state
	}
	m.notify(Change{Provider: provider, SessionID: sessionID, Kind: kind, At: now})
	m.logger.Info("session state changed", append(sessionAttrs(s), "from", oldState, "to", state, "reason", "runtime_status")...)
	return true
}

// ClearRuntimeStates removes observer authority on disconnect. The last known
// session state is retained, and subsequent hooks can update it normally.
func (m *Manager) ClearRuntimeStates(provider string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key := range m.runtimeWaits {
		if m.sessions[key].Provider == provider {
			delete(m.runtimeWaits, key)
		}
	}
}

func (m *Manager) ClearRuntimeState(provider, sessionID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.runtimeWaits, provider+":"+sessionID)
}
