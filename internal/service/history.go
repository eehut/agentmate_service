package service

import (
	"errors"

	"agentmate/internal/model"
)

var ErrSessionNotFound = errors.New("session not found")
var ErrSessionNotEnded = errors.New("session is not ended")

// DeleteEnded removes history without ending a live agent or discarding the
// process/turn guards needed to reject delayed hooks and recognize a resume.
func (m *Manager) DeleteEnded(ref model.SessionRef) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := ref.Provider + ":" + ref.SessionID
	s, ok := m.sessions[key]
	if !ok || ref.SourceID != m.nodeID || ref.SourceEpoch != "" {
		return ErrSessionNotFound
	}
	if s.State != model.StateEnded {
		return ErrSessionNotEnded
	}
	m.deleteEndedLocked(key, s)
	return nil
}

func (m *Manager) ClearEnded(sourceID, epoch string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sourceID != "" && sourceID != m.nodeID || epoch != "" {
		return 0
	}
	count := 0
	for key, s := range m.sessions {
		if s.State == model.StateEnded {
			m.deleteEndedLocked(key, s)
			count++
		}
	}
	return count
}

func (m *Manager) deleteEndedLocked(key string, s model.Session) {
	if m.deleted == nil {
		m.deleted = make(map[string]model.Session)
	}
	m.closeEndedTurn(key, s.LastTurnID)
	m.deleted[key] = model.Session{
		SourceID: s.SourceID, HostLabel: s.HostLabel, SessionShortName: s.SessionShortName,
		Provider: s.Provider, SessionID: s.SessionID, CWD: s.CWD, State: model.StateEnded,
		FirstSeenAt: s.FirstSeenAt, LastEventAt: s.LastEventAt, LastTurnID: s.LastTurnID,
		ProcessPID: s.ProcessPID, ProcessStart: s.ProcessStart,
	}
	delete(m.sessions, key)
	delete(m.runtimeWaits, key)
	m.logger.Info("ended session deleted", sessionAttrs(s)...)
	m.notify(Change{Provider: s.Provider, SessionID: s.SessionID})
}
