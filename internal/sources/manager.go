// Package sources aggregates local sessions and independent remote subscriptions.
package sources

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/model"
	"agentmate/internal/nodeconfig"
	"agentmate/internal/remote"
	"agentmate/internal/securestore"
	"agentmate/internal/service"
)

type Status struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	URL      string     `json:"url"`
	Enabled  bool       `json:"enabled"`
	State    string     `json:"state"`
	Error    string     `json:"error,omitempty"`
	LastSeen *time.Time `json:"last_seen,omitempty"`
}
type View struct {
	Config  nodeconfig.Config `json:"config"`
	Sources []Status          `json:"sources"`
}
type connection struct {
	config                         nodeconfig.Source
	cancel                         context.CancelFunc
	signal                         chan struct{}
	state, error                   string
	snapshot                       *remote.Snapshot
	projected                      *source
	lease, serverID, epoch, lastID string
	seen                           map[string]time.Time
	start                          time.Time
	lastSeen                       time.Time
}
type Manager struct {
	mu          sync.Mutex
	path        string
	config      nodeconfig.Config
	local       remote.Source
	localUsage  remote.Usage
	generation  string
	source      *source // bounded notification fanout; snapshots are assembled per source
	connections map[string]*connection
	ctx         context.Context
	logger      *slog.Logger
	workers     sync.WaitGroup
	dismissed   map[model.SessionRef]time.Time // remote history removed from this node's view
}

func New(path string, local remote.Source, usage remote.Usage, logger *slog.Logger) (*Manager, error) {
	c, err := nodeconfig.Load(path)
	if err != nil {
		return nil, err
	}
	return &Manager{path: path, config: c, local: local, localUsage: usage, generation: remote.RandomID(), source: newSource(), connections: map[string]*connection{}, logger: logger}, nil
}
func (m *Manager) Subscribe() (<-chan service.Change, func()) { return m.source.Subscribe() }
func (m *Manager) SubscribeChanges() <-chan service.Change    { ch, _ := m.Subscribe(); return ch }
func (m *Manager) Generation() string                         { return m.generation }
func (m *Manager) notify(ch service.Change) {
	m.source.mu.Lock()
	defer m.source.mu.Unlock()
	m.source.notify(ch)
}
func (m *Manager) Snapshot() model.Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	all := []model.Session{}
	if m.local != nil {
		for _, s := range m.local.Snapshot().Sessions {
			s.SourceID = m.config.NodeID
			s.HostLabel = "LOCAL"
			all = append(all, s)
		}
	}
	for _, cfg := range m.config.Sources {
		c := m.connections[cfg.ID]
		if !cfg.Enabled || c == nil || c.projected == nil {
			continue
		}
		for _, s := range c.projected.Snapshot().Sessions {
			if m.dismissedLocked(s) {
				continue
			}
			s.HostLabel = cfg.Name
			all = append(all, s)
		}
	}
	sort.Slice(all, func(i, j int) bool {
		return all[i].SourceID+":"+all[i].Provider+":"+all[i].SessionID < all[j].SourceID+":"+all[j].Provider+":"+all[j].SessionID
	})
	counts := map[string]int{}
	for _, s := range all {
		counts[s.State]++
	}
	overall := "idle"
	for _, s := range []string{model.StatePermissionRequired, model.StateWaitingForInput, model.StateThinking, model.StateWorking, model.StateStale, model.StateTaskFailed, model.StateTaskCanceled, model.StateTaskSuccess, model.StateReady, model.StateInitializing, model.StateOffline} {
		if counts[s] > 0 {
			overall = s
			break
		}
	}
	return model.Status{OverallState: overall, Total: len(all), Counts: counts, Sessions: all}
}

type UsageSnapshot struct {
	ID   string `json:"source_id"`
	Name string `json:"host_label"`
	codexusage.Snapshot
}

func (m *Manager) UsageSources() []UsageSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []UsageSnapshot{}
	if m.localUsage != nil {
		out = append(out, UsageSnapshot{m.config.NodeID, "LOCAL", m.localUsage.Snapshot()})
	}
	for _, cfg := range m.config.Sources {
		c := m.connections[cfg.ID]
		if cfg.Enabled && c != nil && c.projected != nil {
			out = append(out, UsageSnapshot{c.serverID, cfg.Name, usageView{c.projected}.Snapshot()})
		}
	}
	return out
}

type usage struct{ m *Manager }

func (m *Manager) Usage() usage { return usage{m} }
func (u usage) Snapshot() codexusage.Snapshot {
	out := codexusage.Snapshot{}
	items := u.m.UsageSources()
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	for _, item := range items {
		if !item.Available {
			continue
		}
		out.Available = true
		if item.UpdatedAt.After(out.UpdatedAt) {
			out.UpdatedAt = item.UpdatedAt
		}
		for _, l := range item.Limits {
			l.ID = item.ID + ":" + l.ID
			l.Name = item.Name + " · " + l.Name
			out.Limits = append(out.Limits, l)
		}
	}
	return out
}
func (m *Manager) Run(ctx context.Context) {
	m.mu.Lock()
	nodeID := m.config.NodeID
	m.ctx = ctx
	m.startLocked()
	m.mu.Unlock()
	var changes <-chan service.Change
	cancel := func() {}
	if m.local != nil {
		changes, cancel = m.local.Subscribe()
	}
	defer func() { cancel() }()
	for {
		select {
		case <-ctx.Done():
			m.mu.Lock()
			for _, c := range m.connections {
				c.cancel()
			}
			m.mu.Unlock()
			m.workers.Wait()
			return
		case ch, ok := <-changes:
			if !ok {
				cancel()
				changes, cancel = m.local.Subscribe()
				continue
			}
			ch.SourceID = nodeID
			m.notify(ch)
		}
	}
}
func (m *Manager) startLocked() {
	if m.ctx == nil || m.ctx.Err() != nil {
		return
	}
	for _, cfg := range m.config.Sources {
		if !cfg.Enabled || m.connections[cfg.ID] != nil {
			continue
		}
		ctx, cancel := context.WithCancel(m.ctx)
		c := &connection{config: cfg, cancel: cancel, signal: make(chan struct{}, 1), state: "connecting", seen: map[string]time.Time{}, projected: newSource(), start: time.Now()}
		m.connections[cfg.ID] = c
		m.workers.Add(1)
		go func() { defer m.workers.Done(); m.connect(ctx, c) }()
	}
}
func (m *Manager) View() View {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := View{Config: nodeconfig.Redacted(m.config), Sources: []Status{}}
	for _, cfg := range m.config.Sources {
		s := Status{ID: cfg.ID, Name: cfg.Name, URL: cfg.URL, Enabled: cfg.Enabled, State: "disabled"}
		if cfg.Enabled {
			s.State = "connecting"
		}
		if c := m.connections[cfg.ID]; c != nil {
			s.State = c.state
			s.Error = c.error
			if !c.lastSeen.IsZero() {
				t := c.lastSeen
				s.LastSeen = &t
			}
		}
		out.Sources = append(out.Sources, s)
	}
	return out
}
func (m *Manager) Update(config nodeconfig.Config) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	config.NodeID = m.config.NodeID
	config.Schema = m.config.Schema
	config.Sources = append([]nodeconfig.Source{}, config.Sources...)
	for i := range config.Sources {
		c := &config.Sources[i]
		c.Name = strings.ToUpper(c.Name)
		if c.ID == "" {
			c.ID = remote.RandomID()
		}
		c.HasToken = false
		if c.Token == "" {
			for _, old := range m.config.Sources {
				if old.ID == c.ID {
					c.Token = old.Token
				}
			}
		}
	}
	if err := nodeconfig.Validate(config); err != nil {
		return err
	}
	if err := securestore.Write(m.path, config); err != nil {
		return fmt.Errorf("save node configuration: %w", err)
	}
	for id, c := range m.connections {
		var candidate *nodeconfig.Source
		for i := range config.Sources {
			if config.Sources[i].ID == id {
				candidate = &config.Sources[i]
				break
			}
		}
		if candidate != nil && candidate.Enabled {
			old, new := c.config, *candidate
			old.Name = new.Name
			if reflect.DeepEqual(old, new) {
				continue
			}
		}
		c.cancel()
		delete(m.connections, id)
	}
	m.config = config
	m.startLocked()
	m.notify(service.Change{})
	return nil
}
func (m *Manager) setState(c *connection, state, message string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.connections[c.config.ID] != c {
		return
	}
	if c.state != state {
		m.logger.Info("source connection changed", "name", c.config.Name, "state", state)
	}
	c.state = state
	c.error = message
	if state != "online" && c.projected != nil {
		c.projected.offline()
		m.notify(service.Change{})
	}
}
func (m *Manager) report(c *connection) remote.Report {
	return remote.Report{Active: true, Generation: m.generation}
}
func (m *Manager) sourceID(c *connection) string { return c.serverID + ":" + c.epoch }
func (m *Manager) receive(c *connection, e remote.Envelope) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.connections[c.config.ID] != c {
		return
	}
	c.lastSeen = time.Now()
	if e.Kind == "snapshot" && e.Snapshot != nil {
		c.snapshot = e.Snapshot
		c.projected.apply(e.Snapshot, m.sourceID(c))
		m.notify(service.Change{})
	}
	if e.Kind == "alert" && e.Alert != nil && time.Since(e.Alert.At) <= 15*time.Second && !e.Alert.At.Before(c.start) && time.Since(e.Alert.At) >= -time.Second {
		if _, ok := c.seen[e.Alert.ID]; !ok {
			c.seen[e.Alert.ID] = time.Now()
			m.notify(service.Change{SourceID: m.sourceID(c), Provider: e.Alert.Provider, SessionID: e.Alert.SessionID, Kind: e.Alert.Kind, At: e.Alert.At})
		}
	}
	for id, t := range c.seen {
		if time.Since(t) > time.Minute {
			delete(c.seen, id)
		}
	}
}
