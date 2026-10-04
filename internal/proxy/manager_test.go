package proxy

import (
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/device"
	"agentmate/internal/model"
	"agentmate/internal/remote"
	"agentmate/internal/service"
)

type testDevices struct {
	mu    sync.Mutex
	value int
	calls int
}

func (d *testDevices) List() []device.Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	return []device.Status{{DeviceID: strings.Repeat("a", 32), State: "online", Settings: map[string]int{"rotation": d.value}}}
}
func (d *testDevices) Execute(id, kind, setting string, value int, guard func() error) (<-chan error, error) {
	if err := guard(); err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.calls++
	d.value = value
	d.mu.Unlock()
	done := make(chan error, 1)
	done <- nil
	return done, nil
}
func eventually(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition did not become true")
}
func relayFixture(t *testing.T, name string, logger *slog.Logger) (*remote.Server, *httptest.Server, ServerConfig, *service.Manager) {
	t.Helper()
	access, cert, err := remote.LoadAccess(filepath.Join(t.TempDir(), "server.json"))
	if err != nil {
		t.Fatal(err)
	}
	sessions := service.NewManager(time.Minute, logger)
	_, _ = sessions.Apply(model.AgentEvent{Provider: "codex", SessionID: "same-id", Project: name, Event: model.EventWorking})
	relay := remote.NewServer(sessions, codexusage.New(), access, remote.AccessInfo{}, logger)
	server := httptest.NewUnstartedServer(relay.Handler())
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	ctx, cancel := context.WithCancel(context.Background())
	go relay.Run(ctx)
	t.Cleanup(func() { cancel(); server.Close() })
	return relay, server, ServerConfig{ID: name, Name: name, URL: server.URL, Token: access.Token, Fingerprint: remote.Fingerprint(cert)}, sessions
}
func TestMultipleServersSelectionDeviceCommandsAndDisconnect(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a, _, configA, _ := relayFixture(t, "A", logger)
	b, serverB, configB, _ := relayFixture(t, "B", logger)
	manager, err := New(filepath.Join(t.TempDir(), "proxy.json"), logger)
	if err != nil {
		t.Fatal(err)
	}
	config := manager.View().Config
	config.Servers = []ServerConfig{configA, configB}
	config.Selected = "A"
	if err := manager.Update(config); err != nil {
		t.Fatal(err)
	}
	devices := &testDevices{}
	manager.SetDevices(devices)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go manager.Run(ctx)
	eventually(t, func() bool {
		return len(a.List()) == 1 && a.List()[0].Online && len(b.List()) == 1 && b.List()[0].Online && len(manager.Snapshot().Sessions) == 1
	})
	if got := manager.Snapshot().Sessions[0].Project; got != "A" {
		t.Fatal(got)
	}
	eventually(t, func() bool { return len(a.List()[0].Devices) == 1 })
	if _, err := b.Queue(manager.config.ProxyID, strings.Repeat("a", 32), "settings", "rotation", 90); err == nil {
		t.Fatal("standby server allowed to configure")
	}
	op, err := a.Queue(manager.config.ProxyID, strings.Repeat("a", 32), "settings", "rotation", 90)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { result, _ := a.Operation(op.ID); return result.State == "succeeded" })
	devices.mu.Lock()
	if devices.value != 90 || devices.calls != 1 {
		t.Fatal(devices.value, devices.calls)
	}
	devices.mu.Unlock()
	oldGeneration := manager.View().Generation
	if err := manager.Select("B"); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		return !a.List()[0].Active && b.List()[0].Active && manager.Snapshot().Sessions[0].Project == "B"
	})
	manager.mu.Lock()
	oldConnection := manager.connections["A"]
	manager.mu.Unlock()
	if err := manager.guard(ctx, oldConnection, remote.Command{Generation: oldGeneration, ExpiresAt: time.Now().Add(time.Second)}); err == nil {
		t.Fatal("old selection guard allowed command")
	}
	persisted, err := LoadConfig(manager.path)
	if err != nil || persisted.Selected != "B" {
		t.Fatal("selection not saved", err)
	}
	serverB.CloseClientConnections()
	serverB.Close()
	eventually(t, func() bool { return manager.Snapshot().OverallState == "offline" })
	frozen := manager.Snapshot().Sessions[0]
	if !frozen.TaskRunningAt.IsZero() || frozen.State != model.StateOffline {
		t.Fatal("offline projection still running", frozen)
	}
	if manager.View().Config.Selected != "B" {
		t.Fatal("unexpected automatic failover")
	}
	eventually(t, func() bool { return a.List()[0].Online })
}
func TestConfigurationDefaultsRedactionAndSaveFailure(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	_, _, server, _ := relayFixture(t, "only", logger)
	path := filepath.Join(t.TempDir(), "proxy.json")
	manager, err := New(path, logger)
	if err != nil {
		t.Fatal(err)
	}
	config := manager.View().Config
	config.Servers = []ServerConfig{server}
	if err := manager.Update(config); err != nil {
		t.Fatal(err)
	}
	view := manager.View()
	if view.Config.Selected != "only" || view.Config.Servers[0].Token != "" || !view.Config.Servers[0].HasToken {
		t.Fatal("singleton or redaction incorrect", view.Config.Selected)
	}
	if err := manager.Update(view.Config); err != nil {
		t.Fatal("blank secret did not preserve existing", err)
	}
	saved, err := LoadConfig(path)
	if err != nil || saved.Servers[0].Token != server.Token {
		t.Fatal("secret not preserved")
	}
	before := manager.View().Config.Selected
	config = manager.View().Config
	config.Selected = "missing"
	if manager.Update(config) == nil {
		t.Fatal("accepted nonexistent selection")
	}
	if manager.View().Config.Selected != before {
		t.Fatal("failed save altered selection")
	}
	config = manager.View().Config
	config.Servers[0].URL = "http://example.com"
	if manager.Update(config) == nil {
		t.Fatal("accepted plaintext origin")
	}
}
func TestSourceTimingAndNamespaceAndNoHistoricalAlerts(t *testing.T) {
	source := newSource()
	changes := source.SubscribeChanges()
	at := time.Now()
	snapshot := &remote.Snapshot{Status: model.Status{OverallState: "working", Total: 1, Counts: map[string]int{"working": 1}}, At: at, Sessions: []remote.WireSession{{Session: model.Session{Provider: "codex", SessionID: "same", State: model.StateWorking}, TaskSeconds: 5, TaskRunningAt: at.Add(-10 * time.Second)}}}
	source.apply(snapshot, "A:generation")
	<-changes
	session := source.Snapshot().Sessions[0]
	if session.SourceID != "A:generation" || time.Since(session.TaskRunningAt) < 9*time.Second {
		t.Fatal("timing not restored")
	}
	source.offline()
	<-changes
	session = source.Snapshot().Sessions[0]
	if session.TaskSeconds < 15 || !session.TaskRunningAt.IsZero() {
		t.Fatal("timing not frozen")
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m, err := New(filepath.Join(t.TempDir(), "proxy.json"), logger)
	if err != nil {
		t.Fatal(err)
	}
	c := &connection{config: ServerConfig{ID: "A"}, seen: map[string]time.Time{}}
	m.connections["A"] = c
	m.config.Selected = "A"
	ch := m.SubscribeChanges()
	m.receive(c, remote.Envelope{Kind: "alert", Alert: &remote.Alert{ID: "old", Kind: "completed", At: time.Now().Add(-time.Minute)}})
	select {
	case <-ch:
		t.Fatal("historical alert emitted")
	default:
	}
}

func TestFailedConfigurationWritePreservesSelection(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	manager, err := New(filepath.Join(t.TempDir(), "proxy.json"), logger)
	if err != nil {
		t.Fatal(err)
	}
	config := manager.View().Config
	config.Servers = []ServerConfig{{ID: "A", URL: "https://first.example"}, {ID: "B", URL: "https://second.example"}}
	config.Selected = "A"
	if err := manager.Update(config); err != nil {
		t.Fatal(err)
	}
	before := manager.View()
	blocked := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	manager.path = filepath.Join(blocked, "proxy.json")
	if err := manager.Select("B"); err == nil {
		t.Fatal("failed save accepted")
	}
	after := manager.View()
	if before.Generation != after.Generation || after.Config.Selected != "A" {
		t.Fatal("failed save changed live selection")
	}
}
