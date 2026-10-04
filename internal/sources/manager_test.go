package sources

import (
	"agentmate/internal/codexusage"
	"agentmate/internal/model"
	"agentmate/internal/nodeconfig"
	"agentmate/internal/remote"
	"agentmate/internal/service"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func eventually(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition did not become true")
}
func fixture(t *testing.T, name string, logger *slog.Logger) (*remote.Server, *httptest.Server, nodeconfig.Source, *service.Manager) {
	t.Helper()
	access, cert, err := remote.LoadAccess(filepath.Join(t.TempDir(), "server.json"))
	if err != nil {
		t.Fatal(err)
	}
	local := service.NewManager(time.Minute, logger)
	_, _ = local.Apply(model.AgentEvent{Provider: "codex", SessionID: "same", Project: name, Event: model.EventWorking})
	relay := remote.NewServer(local, codexusage.New(), access, remote.AccessInfo{}, logger)
	server := httptest.NewUnstartedServer(relay.Handler())
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	ctx, cancel := context.WithCancel(context.Background())
	go relay.Run(ctx)
	t.Cleanup(func() { cancel(); server.Close() })
	return relay, server, nodeconfig.Source{ID: name, Name: name, URL: server.URL, Token: access.Token, Fingerprint: remote.Fingerprint(cert), Enabled: true}, local
}
func TestLocalAndMultipleSourcesRenameDisableAndOffline(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	local := service.NewManager(time.Minute, logger)
	_, _ = local.Apply(model.AgentEvent{Provider: "claude", SessionID: "same", Project: "local", Event: model.EventWorking})
	a, _, cfgA, _ := fixture(t, "WSL", logger)
	b, serverB, cfgB, _ := fixture(t, "SRV", logger)
	manager, err := New(filepath.Join(t.TempDir(), "config.json"), local, codexusage.New(), logger)
	if err != nil {
		t.Fatal(err)
	}
	config := manager.View().Config
	config.Sources = []nodeconfig.Source{cfgA, cfgB}
	if err = manager.Update(config); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); manager.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	eventually(t, func() bool {
		return len(a.List()) == 1 && a.List()[0].Online && len(b.List()) == 1 && b.List()[0].Online && manager.Snapshot().Total == 3
	})
	before := manager.Snapshot()
	ids := map[string]bool{}
	for _, s := range before.Sessions {
		if s.SessionShortName != "S1" || ids[s.SourceID] {
			t.Fatal("identity collision", s)
		}
		ids[s.SourceID] = true
	}
	var remoteID string
	for _, s := range before.Sessions {
		if s.HostLabel == "WSL" {
			remoteID = s.SourceID
		}
	}
	config = manager.View().Config
	config.Sources[0].Name = "desktop"
	if err = manager.Update(config); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range manager.Snapshot().Sessions {
		if s.SourceID == remoteID {
			found = s.HostLabel == "DESKTOP" && s.SessionShortName == "S1"
		}
	}
	if !found {
		t.Fatal("rename reset identity")
	}
	serverB.CloseClientConnections()
	serverB.Close()
	eventually(t, func() bool {
		for _, s := range manager.Snapshot().Sessions {
			if s.HostLabel == "SRV" {
				return s.State == model.StateOffline && s.TaskRunningAt.IsZero()
			}
		}
		return false
	})
	if manager.Snapshot().OverallState == "offline" {
		t.Fatal("one source disconnected local state")
	}
	config = manager.View().Config
	config.Sources[1].Enabled = false
	if err = manager.Update(config); err != nil {
		t.Fatal(err)
	}
	if manager.Snapshot().Total != 2 {
		t.Fatal("disabled source retained")
	}
	saved, err := nodeconfig.Load(manager.path)
	if err != nil || saved.Sources[1].Enabled || saved.Sources[0].Token != cfgA.Token {
		t.Fatal("persistence or secret retention", err)
	}
	config = manager.View().Config
	config.Sources = nil
	if err = manager.Update(config); err != nil || manager.Snapshot().Total != 1 {
		t.Fatal("delete affected local", err)
	}
}
func TestSaveFailureAndLabelsDoNotChangeLiveConfig(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m, err := New(filepath.Join(t.TempDir(), "config.json"), nil, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	cfg := m.View().Config
	cfg.Sources = []nodeconfig.Source{{ID: "one", Name: "WSL", URL: "https://one.example", Enabled: true, Token: remote.RandomID()}}
	if err = m.Update(cfg); err != nil {
		t.Fatal(err)
	}
	view := m.View()
	if view.Config.Sources[0].Token != "" || !view.Config.Sources[0].HasToken {
		t.Fatal("secret exposed")
	}
	cfg = view.Config
	cfg.Sources[0].Name = "LOCAL"
	if m.Update(cfg) == nil {
		t.Fatal("reserved name accepted")
	}
	blocked := filepath.Join(t.TempDir(), "blocked")
	if err = os.WriteFile(blocked, []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	m.path = filepath.Join(blocked, "config.json")
	cfg = m.View().Config
	cfg.Sources[0].Enabled = false
	if m.Update(cfg) == nil || !m.View().Config.Sources[0].Enabled {
		t.Fatal("failed write changed enabled state")
	}
}

func TestLocalEventsDuringConfigurationUpdates(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	local := service.NewManager(time.Minute, logger)
	m, err := New(filepath.Join(t.TempDir(), "config.json"), local, codexusage.New(), logger)
	if err != nil {
		t.Fatal(err)
	}
	nodeID := m.View().Config.NodeID
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	eventsDone := make(chan struct{})
	go func() {
		defer close(eventsDone)
		for i := 0; i < 40; i++ {
			_, _ = local.Apply(model.AgentEvent{Provider: "codex", SessionID: fmt.Sprintf("local-%d", i), Event: model.EventWorking})
		}
	}()
	for i := 0; i < 20; i++ {
		config := m.View().Config
		config.Name = fmt.Sprintf("node-%d", i)
		if err := m.Update(config); err != nil {
			t.Fatal(err)
		}
	}
	<-eventsDone
	status := m.Snapshot()
	if status.Total != 40 {
		t.Fatal("local sessions lost during updates", status.Total)
	}
	for _, session := range status.Sessions {
		if session.SourceID != nodeID || session.HostLabel != "LOCAL" {
			t.Fatal("local identity changed", session)
		}
	}
}
func TestRestartNamespaceAndAlertGuards(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m, err := New(filepath.Join(t.TempDir(), "config.json"), nil, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	c := &connection{config: nodeconfig.Source{ID: "one", Name: "WSL", Enabled: true}, projected: newSource(), serverID: remote.RandomID(), epoch: remote.RandomID(), seen: map[string]time.Time{}, start: time.Now()}
	m.config.Sources = []nodeconfig.Source{c.config}
	m.connections["one"] = c
	ch, stop := m.Subscribe()
	defer stop()
	snap := &remote.Snapshot{At: time.Now(), Sessions: []remote.WireSession{{Session: model.Session{Provider: "codex", SessionID: "same", SessionShortName: "S1", State: model.StateWorking}, TaskSeconds: 5, TaskRunningAt: time.Now().Add(-10 * time.Second)}}}
	m.receive(c, remote.Envelope{Kind: "snapshot", Snapshot: snap})
	<-ch
	first := m.Snapshot().Sessions[0]
	c.epoch = remote.RandomID()
	m.receive(c, remote.Envelope{Kind: "snapshot", Snapshot: snap})
	<-ch
	second := m.Snapshot().Sessions[0]
	if first.SourceID != second.SourceID || first.SourceEpoch == second.SourceEpoch {
		t.Fatal("restart identity")
	}
	alert := &remote.Alert{ID: remote.RandomID(), Provider: "codex", SessionID: "same", Kind: "completed", At: time.Now()}
	m.receive(c, remote.Envelope{Kind: "alert", Alert: alert})
	if event := <-ch; event.Kind != "completed" || event.SourceID != m.sourceID(c) {
		t.Fatal(event)
	}
	m.receive(c, remote.Envelope{Kind: "alert", Alert: alert})
	alert.ID = remote.RandomID()
	alert.At = time.Now().Add(-time.Minute)
	m.receive(c, remote.Envelope{Kind: "alert", Alert: alert})
	select {
	case <-ch:
		t.Fatal("duplicate or historical alert")
	default:
	}
	c.projected.offline()
	s := m.Snapshot().Sessions[0]
	if !s.TaskRunningAt.IsZero() || s.TaskSeconds < 15 {
		t.Fatal("offline timer not frozen")
	}
}

type quota struct{ snapshot codexusage.Snapshot }

func (q quota) Snapshot() codexusage.Snapshot { return q.snapshot }
func TestQuotaNamespacesAndIsolation(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	percent := 42.0
	limit := codexusage.Limit{ID: "same", Primary: &codexusage.Window{UsedPercent: &percent}}
	m, err := New(filepath.Join(t.TempDir(), "config.json"), nil, quota{codexusage.Snapshot{Available: true, Limits: []codexusage.Limit{limit}}}, logger)
	if err != nil {
		t.Fatal(err)
	}
	cfg := nodeconfig.Source{ID: "one", Name: "WSL", Enabled: true}
	c := &connection{config: cfg, serverID: remote.RandomID(), projected: newSource()}
	c.projected.apply(&remote.Snapshot{Usage: codexusage.Snapshot{Available: true, Limits: []codexusage.Limit{limit}}}, c.serverID+":"+remote.RandomID())
	m.connections["one"] = c
	m.config.Sources = []nodeconfig.Source{cfg}
	s := m.Usage().Snapshot()
	if len(s.Limits) != 2 || s.Limits[0].ID == s.Limits[1].ID || *s.Limits[0].Primary.UsedPercent != 42 {
		t.Fatal("quota merged", s)
	}
	c.projected.offline()
	if len(m.Usage().Snapshot().Limits) != 1 {
		t.Fatal("offline quota stale")
	}
	if !strings.Contains(m.Usage().Snapshot().Limits[0].Name, "LOCAL") {
		t.Fatal("missing host")
	}
}
