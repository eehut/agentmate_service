package device

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/service"
	"go.bug.st/serial"
)

type releasePort struct {
	serial.Port
	closed, reading, closing chan struct{}
	closeGate                chan struct{}
	readOnce                 sync.Once
	closeErr                 error
	writes, closes           atomic.Int32
}

func newReleasePort() *releasePort {
	return &releasePort{closed: make(chan struct{}), reading: make(chan struct{}), closing: make(chan struct{})}
}
func (p *releasePort) Write(b []byte) (int, error) {
	select {
	case <-p.closed:
		return 0, io.ErrClosedPipe
	default:
		p.writes.Add(1)
		return len(b), nil
	}
}
func (p *releasePort) Read([]byte) (int, error) {
	p.readOnce.Do(func() { close(p.reading) })
	<-p.closed
	return 0, io.EOF
}
func (p *releasePort) ResetInputBuffer() error { return nil }
func (p *releasePort) Close() error {
	p.closes.Add(1)
	close(p.closing)
	if p.closeGate != nil {
		<-p.closeGate
	}
	close(p.closed)
	return p.closeErr
}

func releaseManager(t *testing.T) (*Manager, string) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m, err := New(service.NewManager(time.Minute, logger), codexusage.New(), logger, []string{"test-port"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.cancelChanges)
	id := strings.Repeat("a", 32)
	m.history[id] = Status{DeviceID: id, Port: "test-port", State: "offline"}
	m.discover = func([]string) ([]string, error) { return []string{"test-port"}, nil }
	m.present = func([]string) ([]string, error) { return []string{"test-port"}, nil }
	return m, id
}

func waitRelease(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(4 * time.Second):
		t.Fatal("worker did not reach expected stage")
	}
}

func TestEjectInterruptsSerialReadAndDrainsPendingJobs(t *testing.T) {
	m, id := releaseManager(t)
	p := newReleasePort()
	m.open = func(string, *slog.Logger) (*atClient, error) { return &atClient{port: p}, nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.scan(ctx)
	m.mu.Lock()
	c := m.byPort["test-port"]
	m.mu.Unlock()
	waitRelease(t, p.reading) // The actual probe is blocked in serial Read.
	pending := make(chan error, 1)
	c.jobs <- job{kind: "show_info", done: pending}
	var callers sync.WaitGroup
	for range 6 {
		callers.Add(1)
		go func() {
			defer callers.Done()
			if err := m.Eject(context.Background(), id); err != nil {
				t.Error(err)
			}
		}()
	}
	callers.Wait()
	if !errors.Is(<-pending, ErrOffline) {
		t.Fatal("pending operation was not canceled")
	}
	if s := m.List()[0]; s.State != "released" {
		t.Fatalf("not released: %+v", s)
	}
	if p.closes.Load() != 1 {
		t.Fatal("descriptor closed multiple times")
	}
	before := p.writes.Load()
	for range 3 {
		m.scan(ctx)
	}
	if p.writes.Load() != before || len(m.byPort) != 0 {
		t.Fatal("released port was reopened")
	}
	if err := m.Eject(context.Background(), id); err != nil {
		t.Fatal("repeat eject:", err)
	}
}

func TestEjectTimeoutKeepsPauseAndDoesNotBlockOtherDevices(t *testing.T) {
	m, id := releaseManager(t)
	p := newReleasePort()
	p.closeGate = make(chan struct{})
	m.open = func(string, *slog.Logger) (*atClient, error) { return &atClient{port: p}, nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.scan(ctx)
	m.mu.Lock()
	c := m.byPort["test-port"]
	c.status.DeviceID, c.status.State = id, "online"
	m.byID[id] = c
	other := strings.Repeat("b", 32)
	m.byID[other] = &connection{status: Status{DeviceID: other, Port: "other-port", State: "online"}, jobs: make(chan job, 8)}
	m.mu.Unlock()
	deadlineReady := time.Now().Add(time.Second)
	for {
		c.clientMu.Lock()
		attached := c.client != nil
		c.clientMu.Unlock()
		if attached {
			break
		}
		if time.Now().After(deadlineReady) {
			t.Fatal("serial client not attached")
		}
		time.Sleep(time.Millisecond)
	}
	deadline, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()
	if err := m.Eject(deadline, id); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	waitRelease(t, p.closing)
	if err := m.Reconnect(id); !errors.Is(err, ErrConflict) {
		t.Fatal("reconnected before release finished", err)
	}
	if err := m.ShowInfo(id, 10); !errors.Is(err, ErrConflict) {
		t.Fatal("queued write during release", err)
	}
	if err := m.ShowInfo(other, 10); err != nil {
		t.Fatal("other device was blocked", err)
	}
	if s := m.List()[0]; s.State != "ejecting" {
		t.Fatalf("premature release: %+v", s)
	}
	close(p.closeGate)
	if err := m.Eject(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := m.Reconnect(id); err != nil {
		t.Fatal(err)
	}
	if len(m.paused) != 0 || len(m.wake) != 1 {
		t.Fatal("reconnect did not enable immediate scanning")
	}
}

func TestEjectDuringPortOpenWaitsForDescriptor(t *testing.T) {
	m, id := releaseManager(t)
	p := newReleasePort()
	opening, proceed := make(chan struct{}), make(chan struct{})
	m.open = func(string, *slog.Logger) (*atClient, error) {
		close(opening)
		<-proceed
		return &atClient{port: p}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.scan(ctx)
	waitRelease(t, opening)
	deadline, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()
	if err := m.Eject(deadline, id); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	close(proceed)
	if err := m.Eject(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if p.writes.Load() != 0 || p.closes.Load() != 1 {
		t.Fatal("late open was not closed before any probe")
	}
}

func TestCloseFailureNeverReportsReleased(t *testing.T) {
	m, id := releaseManager(t)
	p := newReleasePort()
	p.closeErr = errors.New("close failed")
	m.open = func(string, *slog.Logger) (*atClient, error) { return &atClient{port: p}, nil }
	opened := make(chan struct{})
	original := m.open
	m.open = func(port string, logger *slog.Logger) (*atClient, error) {
		client, err := original(port, logger)
		close(opened)
		return client, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.scan(ctx)
	waitRelease(t, opened)
	if err := m.Eject(context.Background(), id); !errors.Is(err, p.closeErr) {
		t.Fatal(err)
	}
	if s := m.List()[0]; s.State != "ejecting" || s.Error == "" {
		t.Fatalf("close failure hidden: %+v", s)
	}
	if err := m.Reconnect(id); !errors.Is(err, ErrConflict) {
		t.Fatal("reconnect after failed close", err)
	}
	m.present = func([]string) ([]string, error) { return nil, nil }
	m.refreshPausedPorts()
	if len(m.paused) != 1 {
		t.Fatal("disappearance released a failed close")
	}
}

func TestPausedPortPresenceAndExplicitPortConfiguration(t *testing.T) {
	m, id := releaseManager(t)
	if err := m.Eject(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	m.attempts["test-port"], m.nextAttempt["test-port"] = 4, time.Now().Add(time.Hour)
	// Explicit discovery always returns the configured path; presence must be independent.
	m.refreshPausedPorts()
	if len(m.paused) != 1 {
		t.Fatal("configured port prematurely resumed")
	}
	m.present = func([]string) ([]string, error) { return nil, errors.New("enumeration failed") }
	m.refreshPausedPorts()
	if len(m.paused) != 1 {
		t.Fatal("enumeration failure interpreted as unplug")
	}
	m.present = func([]string) ([]string, error) { return nil, nil }
	m.refreshPausedPorts()
	if len(m.paused) != 0 || m.attempts["test-port"] != 0 || !m.nextAttempt["test-port"].IsZero() {
		t.Fatal("unplug did not rearm connection")
	}
	if err := m.Reconnect("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := m.Eject(context.Background(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestReleasedPortReconnectsAfterObservedReinsert(t *testing.T) {
	m, id := releaseManager(t)
	ports := []string{"test-port"}
	m.discover = func([]string) ([]string, error) { return ports, nil }
	m.present = func([]string) ([]string, error) { return ports, nil }
	opened := make(chan struct{}, 1)
	m.open = func(string, *slog.Logger) (*atClient, error) {
		opened <- struct{}{}
		return nil, errors.New("test probe ended")
	}
	if err := m.Eject(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	m.scan(context.Background())
	if len(opened) != 0 {
		t.Fatal("released port reopened while still plugged in")
	}
	ports = nil
	m.scan(context.Background())
	if len(m.paused) != 0 || len(opened) != 0 {
		t.Fatal("unplug did not rearm without opening")
	}
	ports = []string{"test-port"}
	m.scan(context.Background())
	select {
	case <-opened:
	case <-time.After(time.Second):
		t.Fatal("reinsert did not trigger a new probe")
	}
}

func TestOldWorkerCleanupPreservesReplacement(t *testing.T) {
	m, id := releaseManager(t)
	old := &connection{mgr: m, port: "test-port", status: Status{DeviceID: id, State: "online"}, jobs: make(chan job), done: make(chan struct{})}
	newer := &connection{status: Status{DeviceID: id, Port: "test-port", State: "online"}}
	m.byPort["test-port"], m.byID[id] = newer, newer
	old.finish()
	if m.byPort["test-port"] != newer || m.byID[id] != newer || len(m.attempts) != 0 {
		t.Fatal("old worker removed or delayed replacement")
	}
}

func TestDeviceListShowsReconnectingProbe(t *testing.T) {
	m, id := releaseManager(t)
	m.byPort["test-port"] = &connection{status: Status{Port: "test-port", State: "probing"}}
	if s := m.List()[0]; s.State != "probing" {
		t.Fatalf("reconnect progress hidden: %+v", s)
	}
	m.paused["test-port"] = &portPause{id: id}
	if s := m.List()[0]; s.State != "released" {
		t.Fatalf("probe overwrote pause: %+v", s)
	}
}

func TestPresenceIncludesExplicitUnixAlias(t *testing.T) {
	path := filepath.Join(t.TempDir(), "port-alias")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	ports, err := presentPorts([]string{path, path + "-absent"})
	if err != nil {
		t.Skip("serial enumeration unavailable:", err)
	}
	found := false
	for _, port := range ports {
		if port == path {
			found = true
		}
	}
	if !found {
		t.Fatal("explicit path excluded from presence")
	}
}
