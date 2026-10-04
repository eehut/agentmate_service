package sources

import (
	"strings"
	"sync"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/model"
	"agentmate/internal/remote"
	"agentmate/internal/service"
)

type source struct {
	mu         sync.RWMutex
	status     model.Status
	usage      codexusage.Snapshot
	generation string
	changes    map[chan service.Change]struct{}
}

func newSource() *source {
	return &source{status: model.Status{OverallState: "idle", Counts: map[string]int{}, Sessions: []model.Session{}}, changes: map[chan service.Change]struct{}{}}
}
func cloneStatus(in model.Status) model.Status {
	out := in
	out.Counts = map[string]int{}
	for k, v := range in.Counts {
		out.Counts[k] = v
	}
	out.Sessions = append([]model.Session(nil), in.Sessions...)
	for i := range out.Sessions {
		s := &out.Sessions[i]
		if s.ContextUsage != nil {
			v := *s.ContextUsage
			s.ContextUsage = &v
		}
		if s.LastTask != nil {
			v := *s.LastTask
			s.LastTask = &v
		}
	}
	return out
}
func (s *source) Snapshot() model.Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneStatus(s.status)
}
func (s *source) Generation() string { s.mu.RLock(); defer s.mu.RUnlock(); return s.generation }
func (s *source) SubscribeChanges() <-chan service.Change {
	ch, _ := s.Subscribe()
	return ch
}
func (s *source) Subscribe() (<-chan service.Change, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch := make(chan service.Change, 256)
	s.changes[ch] = struct{}{}
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if _, ok := s.changes[ch]; ok {
				delete(s.changes, ch)
				close(ch)
			}
		})
	}
}
func (s *source) notify(change service.Change) {
	for ch := range s.changes {
		select {
		case ch <- change:
		default:
			close(ch)
			delete(s.changes, ch)
		}
	}
}
func (s *source) apply(snapshot *remote.Snapshot, generation string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.generation = generation
	s.status = model.Status{OverallState: "idle", Counts: map[string]int{}, Sessions: []model.Session{}}
	s.usage = codexusage.Snapshot{}
	if snapshot != nil {
		s.status = cloneStatus(snapshot.Status)
		s.status.Sessions = make([]model.Session, 0, len(snapshot.Sessions))
		now := time.Now()
		for _, wire := range snapshot.Sessions {
			session := wire.Session
			session.SourceID, session.SourceEpoch, _ = strings.Cut(generation, ":")
			session.TaskSeconds = wire.TaskSeconds
			if !wire.TaskRunningAt.IsZero() {
				elapsed := snapshot.At.Sub(wire.TaskRunningAt)
				if elapsed < 0 {
					elapsed = 0
				}
				session.TaskRunningAt = now.Add(-elapsed)
			}
			s.status.Sessions = append(s.status.Sessions, session)
		}
		s.usage = snapshot.Usage
	}
	s.notify(service.Change{})
}
func (s *source) offline() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.Counts = map[string]int{}
	s.status.OverallState = "offline"
	for i := range s.status.Sessions {
		session := &s.status.Sessions[i]
		if session.State != model.StateEnded {
			session.State = model.StateOffline
		}
		if !session.TaskRunningAt.IsZero() {
			elapsed := time.Since(session.TaskRunningAt) / time.Second
			if elapsed > 0 {
				total := uint64(session.TaskSeconds) + uint64(elapsed)
				if total > uint64(^uint32(0)) {
					total = uint64(^uint32(0))
				}
				session.TaskSeconds = uint32(total)
			}
			session.TaskRunningAt = time.Time{}
		}
		s.status.Counts[session.State]++
	}
	s.usage = codexusage.Snapshot{}
	s.notify(service.Change{})
}
func (s *source) alert(alert remote.Alert) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notify(service.Change{SourceID: s.generation, Provider: alert.Provider, SessionID: alert.SessionID, Kind: alert.Kind, At: alert.At})
}

type usageView struct{ source *source }

func (u usageView) Snapshot() codexusage.Snapshot {
	u.source.mu.RLock()
	defer u.source.mu.RUnlock()
	return u.source.usage
}
