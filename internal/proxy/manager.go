package proxy

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"sync"
	"time"

	"agentmate/internal/device"
	"agentmate/internal/model"
	"agentmate/internal/remote"
	"agentmate/internal/securestore"
	"agentmate/internal/service"
)

type Devices interface {
	List() []device.Status
	Execute(string, string, string, int, func() error) (<-chan error, error)
}
type ServerStatus struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	State    string `json:"state"`
	Error    string `json:"error,omitempty"`
	Selected bool   `json:"selected"`
}
type View struct {
	Mode       string         `json:"mode"`
	Config     Config         `json:"config"`
	Servers    []ServerStatus `json:"servers"`
	Generation string         `json:"generation"`
}
type connection struct {
	config   ServerConfig
	cancel   context.CancelFunc
	signal   chan struct{}
	state    string
	error    string
	snapshot *remote.Snapshot
	lease    string
	serverID string
	epoch    string
	lastID   string
	seen     map[string]time.Time
}
type Manager struct {
	selectionStart time.Time
	mu             sync.Mutex
	path           string
	config         Config
	generation     string
	source         *source
	connections    map[string]*connection
	devices        Devices
	ctx            context.Context
	logger         *slog.Logger
	workers        sync.WaitGroup
}

func New(path string, logger *slog.Logger) (*Manager, error) {
	config, err := LoadConfig(path)
	if err != nil {
		return nil, err
	}
	if len(config.Servers) == 1 {
		config.Selected = config.Servers[0].ID
	}
	return &Manager{path: path, config: config, generation: remote.RandomID(), selectionStart: time.Now(), source: newSource(), connections: map[string]*connection{}, logger: logger}, nil
}
func (m *Manager) Snapshot() model.Status                     { return m.source.Snapshot() }
func (m *Manager) SubscribeChanges() <-chan service.Change    { return m.source.SubscribeChanges() }
func (m *Manager) Subscribe() (<-chan service.Change, func()) { return m.source.Subscribe() }
func (m *Manager) Generation() string                         { return m.source.Generation() }
func (m *Manager) Usage() usageView                           { return usageView{m.source} }
func (m *Manager) SetDevices(devices Devices)                 { m.mu.Lock(); m.devices = devices; m.mu.Unlock() }
func (m *Manager) Run(ctx context.Context) {
	m.mu.Lock()
	m.ctx = ctx
	m.startLocked()
	m.mu.Unlock()
	<-ctx.Done()
	m.mu.Lock()
	for _, c := range m.connections {
		c.cancel()
	}
	m.mu.Unlock()
	m.workers.Wait()
}
func (m *Manager) startLocked() {
	if m.ctx == nil || m.ctx.Err() != nil {
		return
	}
	for _, config := range m.config.Servers {
		if _, ok := m.connections[config.ID]; ok {
			continue
		}
		ctx, cancel := context.WithCancel(m.ctx)
		c := &connection{config: config, cancel: cancel, signal: make(chan struct{}, 1), state: "connecting", seen: map[string]time.Time{}}
		m.connections[config.ID] = c
		m.workers.Add(1)
		go func() {
			defer m.workers.Done()
			m.connect(ctx, c)
		}()
	}
}
func (m *Manager) View() View {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := View{Mode: "proxy", Config: redacted(m.config), Generation: m.generation, Servers: []ServerStatus{}}
	for _, config := range m.config.Servers {
		status := ServerStatus{ID: config.ID, Name: config.Name, URL: config.URL, State: "connecting", Selected: config.ID == m.config.Selected}
		if c := m.connections[config.ID]; c != nil {
			status.State = c.state
			status.Error = c.error
		}
		out.Servers = append(out.Servers, status)
	}
	return out
}
func (m *Manager) Update(config Config) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.updateLocked(config)
}
func (m *Manager) updateLocked(config Config) error {
	config.ProxyID = m.config.ProxyID
	if config.Name == "" {
		config.Name = m.config.Name
	}
	for i := range config.Servers {
		if config.Servers[i].ID == "" {
			config.Servers[i].ID = remote.RandomID()
		}
		config.Servers[i].HasToken = false
		if config.Servers[i].Token == "" {
			for _, old := range m.config.Servers {
				if old.ID == config.Servers[i].ID {
					config.Servers[i].Token = old.Token
				}
			}
		}
	}
	if config.Selected != "" && len(config.Servers) > 0 {
		found := false
		for _, server := range config.Servers {
			if server.ID == config.Selected {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("selected server not configured")
		}
	}
	if len(config.Servers) == 1 {
		config.Selected = config.Servers[0].ID
	}
	if len(config.Servers) == 0 {
		config.Selected = ""
	}
	if err := validate(config); err != nil {
		return err
	}
	if err := securestore.Write(m.path, config); err != nil {
		return fmt.Errorf("save proxy configuration: %w", err)
	}
	reset := config.Selected != m.config.Selected
	for id, c := range m.connections {
		found := false
		for _, candidate := range config.Servers {
			if candidate.ID == id && reflect.DeepEqual(candidate, c.config) {
				found = true
			}
		}
		if !found {
			c.cancel()
			delete(m.connections, id)
			if id == config.Selected {
				reset = true
			}
		}
	}
	m.config = config
	if reset {
		m.selectionStart = time.Now()
		m.generation = remote.RandomID()
		m.source.apply(nil, m.generation)
	}
	m.startLocked()
	if reset {
		if c := m.connections[config.Selected]; c != nil && c.state == "online" {
			m.source.apply(c.snapshot, m.sourceID(c))
		}
	}
	for _, c := range m.connections {
		select {
		case c.signal <- struct{}{}:
		default:
		}
	}
	return nil
}

// A new server process must reset the device projection even if session IDs
// and the proxy selection have not changed.
func (m *Manager) sourceID(c *connection) string {
	return c.config.ID + ":" + c.epoch + ":" + m.generation
}
func (m *Manager) Select(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	config := m.config
	config.Servers = append([]ServerConfig(nil), config.Servers...)
	config.Selected = id
	return m.updateLocked(config)
}
func (m *Manager) setState(c *connection, state, message string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.connections[c.config.ID] != c {
		return
	}
	if c.state != state {
		m.logger.Info("proxy server connection changed", "name", c.config.Name, "state", state)
	}
	c.state = state
	c.error = message
	if state != "online" && m.config.Selected == c.config.ID {
		m.source.offline()
	}
}
func (m *Manager) report(c *connection) remote.Report {
	m.mu.Lock()
	defer m.mu.Unlock()
	report := remote.Report{Active: m.config.Selected == c.config.ID, Generation: m.generation, Devices: []device.Status{}}
	if m.devices != nil {
		report.Devices = m.devices.List()
	}
	return report
}
func (m *Manager) guard(ctx context.Context, c *connection, command remote.Command) error {
	if ctx.Err() != nil {
		return fmt.Errorf("connection closed")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.connections[c.config.ID] != c || c.state != "online" || m.config.Selected != c.config.ID || m.generation != command.Generation {
		return fmt.Errorf("server is no longer selected")
	}
	if time.Now().After(command.ExpiresAt) {
		return fmt.Errorf("operation expired")
	}
	return nil
}
func (m *Manager) receive(c *connection, e remote.Envelope) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.connections[c.config.ID] != c {
		return
	}
	if e.Kind == "snapshot" && e.Snapshot != nil {
		c.snapshot = e.Snapshot
		if m.config.Selected == c.config.ID {
			m.source.apply(e.Snapshot, m.sourceID(c))
		}
	}
	if e.Kind == "alert" && e.Alert != nil && m.config.Selected == c.config.ID && time.Since(e.Alert.At) <= 15*time.Second && !e.Alert.At.Before(m.selectionStart) && time.Since(e.Alert.At) >= -time.Second {
		if _, ok := c.seen[e.Alert.ID]; !ok {
			c.seen[e.Alert.ID] = time.Now()
			m.source.alert(*e.Alert)
		}
	}
	for id, at := range c.seen {
		if time.Since(at) > time.Minute {
			delete(c.seen, id)
		}
	}
}
