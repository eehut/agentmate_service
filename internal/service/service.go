package service

import (
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"agentmate/internal/model"
)

type Manager struct {
	mu       sync.RWMutex
	sessions map[string]model.Session
	timeout  time.Duration
	logger   *slog.Logger
}

func NewManager(timeout time.Duration, logger *slog.Logger) *Manager {
	return &Manager{sessions: make(map[string]model.Session), timeout: timeout, logger: logger}
}

func (m *Manager) Apply(event model.AgentEvent) (model.Session, error) {
	if event.Provider == "" || event.SessionID == "" || event.Event == "" {
		return model.Session{}, fmt.Errorf("provider, session_id and event are required")
	}
	if !validEvent(event.Event) {
		return model.Session{}, fmt.Errorf("unknown event %q", event.Event)
	}
	now := event.Timestamp
	if now.IsZero() {
		now = time.Now()
	}
	key := event.Provider + ":" + event.SessionID

	m.mu.Lock()
	defer m.mu.Unlock()
	s, exists := m.sessions[key]
	if !exists {
		s = model.Session{Provider: event.Provider, SessionID: event.SessionID, FirstSeenAt: now}
		m.logger.Info("session created", "provider", event.Provider, "session_id", event.SessionID)
	}
	oldState := s.State
	if event.CWD != "" {
		s.CWD = event.CWD
	}
	if event.Project != "" {
		s.Project = event.Project
	}
	if event.Message != "" {
		s.LastMessage = event.Message
	}
	s.LastEventAt, s.LastEvent, s.LastSourceHook = now, event.Event, event.SourceHook
	if event.Event != model.EventHeartbeat {
		s.State = stateForEvent(event.Event)
	}
	if oldState != s.State {
		m.logger.Info("session state changed", "provider", s.Provider, "session_id", s.SessionID, "from", oldState, "to", s.State)
	}
	m.sessions[key] = s
	return s, nil
}

func (m *Manager) Snapshot() model.Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	counts := map[string]int{}
	sessions := make([]model.Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
		counts[s.State]++
	}
	sort.Slice(sessions, func(i, j int) bool {
		return sessions[i].Provider+sessions[i].SessionID < sessions[j].Provider+sessions[j].SessionID
	})
	overall := "idle"
	for _, state := range []string{model.StateFailed, model.StatePermissionRequired, model.StateWaitingForInput, model.StateWorking, model.StateOffline} {
		if counts[state] > 0 {
			overall = state
			break
		}
	}
	return model.Status{OverallState: overall, Total: len(sessions), Counts: counts, Sessions: sessions}
}

func (m *Manager) Expire(now time.Time) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := 0
	for key, s := range m.sessions {
		if s.State == model.StateWorking || s.State == model.StateWaitingForInput || s.State == model.StatePermissionRequired {
			if now.Sub(s.LastEventAt) >= m.timeout {
				s.State = model.StateOffline
				m.sessions[key] = s
				changed++
				m.logger.Info("session became offline", "provider", s.Provider, "session_id", s.SessionID)
			}
		}
	}
	return changed
}

func (m *Manager) RunExpiry(stop <-chan struct{}, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case now := <-ticker.C:
			m.Expire(now)
		case <-stop:
			return
		}
	}
}

func validEvent(event string) bool {
	switch event {
	case model.EventStarted, model.EventWorking, model.EventWaitingForInput, model.EventPermissionRequired, model.EventCompleted, model.EventFailed, model.EventCancelled, model.EventHeartbeat:
		return true
	}
	return false
}

func stateForEvent(event string) string {
	switch event {
	case model.EventStarted, model.EventWorking, model.EventHeartbeat:
		return model.StateWorking
	case model.EventWaitingForInput:
		return model.StateWaitingForInput
	case model.EventPermissionRequired:
		return model.StatePermissionRequired
	case model.EventCompleted:
		return model.StateCompleted
	case model.EventFailed:
		return model.StateFailed
	case model.EventCancelled:
		return model.StateCancelled
	default:
		return model.StateOffline
	}
}
