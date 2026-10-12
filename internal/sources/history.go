package sources

import (
	"time"

	"agentmate/internal/model"
	"agentmate/internal/service"
)

type sessionHistory interface {
	DeleteEnded(model.SessionRef) error
	ClearEnded(string, string) int
}

// Remote subscriptions are read-only: clearing their history affects this
// node's aggregate, without issuing commands to the source node.
func (m *Manager) DeleteEnded(ref model.SessionRef) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ref.SourceID == m.config.NodeID && ref.SourceEpoch == "" {
		if local, ok := m.local.(sessionHistory); ok {
			return local.DeleteEnded(ref)
		}
		return service.ErrSessionNotFound
	}
	for _, cfg := range m.config.Sources {
		c := m.connections[cfg.ID]
		if !cfg.Enabled || c == nil || c.projected == nil || c.serverID != ref.SourceID || c.epoch != ref.SourceEpoch {
			continue
		}
		for _, s := range c.projected.Snapshot().Sessions {
			if s.Ref() != ref || m.dismissedLocked(s) {
				continue
			}
			if s.State != model.StateEnded {
				return service.ErrSessionNotEnded
			}
			m.dismissLocked(s)
			m.logger.Info("remote ended session deleted", "source", cfg.Name, "provider", s.Provider)
			m.notify(service.Change{})
			return nil
		}
	}
	return service.ErrSessionNotFound
}

func (m *Manager) ClearEnded(sourceID, epoch string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	if (sourceID == "" || sourceID == m.config.NodeID) && epoch == "" {
		if local, ok := m.local.(sessionHistory); ok {
			count += local.ClearEnded(sourceID, epoch)
		}
	}
	for _, cfg := range m.config.Sources {
		c := m.connections[cfg.ID]
		if !cfg.Enabled || c == nil || c.projected == nil || sourceID != "" && (c.serverID != sourceID || c.epoch != epoch) {
			continue
		}
		cleared := 0
		for _, s := range c.projected.Snapshot().Sessions {
			if s.State == model.StateEnded && !m.dismissedLocked(s) {
				m.dismissLocked(s)
				cleared++
			}
		}
		if cleared > 0 {
			m.logger.Info("remote ended session history cleared", "source", cfg.Name, "count", cleared)
			count += cleared
		}
	}
	if count > 0 {
		m.notify(service.Change{})
	}
	return count
}

func (m *Manager) dismissLocked(s model.Session) {
	if m.dismissed == nil {
		m.dismissed = make(map[model.SessionRef]time.Time)
	}
	m.dismissed[s.Ref()] = s.LastEventAt
}

func (m *Manager) dismissedLocked(s model.Session) bool {
	ref := s.Ref()
	endedAt, ok := m.dismissed[ref]
	if !ok {
		return false
	}
	if s.State == model.StateEnded && s.LastEventAt.Equal(endedAt) {
		return true
	}
	// A resumed session or a new end event belongs to new history.
	delete(m.dismissed, ref)
	return false
}
