package device

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func TestEmptyPortSelectionNeverDiscoversOrOpens(t *testing.T) {
	m, _ := releaseManager(t)
	m.ports = nil
	m.present = func([]string) ([]string, error) { return []string{"test-port", "other-port"}, nil }
	m.discover = func([]string) ([]string, error) {
		t.Error("empty selection invoked discovery")
		return []string{"test-port"}, nil
	}
	var opens atomic.Int32
	m.open = func(string, *slog.Logger) (*atClient, error) {
		opens.Add(1)
		return nil, errors.New("unexpected open")
	}
	for range 3 {
		m.scan(context.Background())
	}
	snapshot := m.Ports()
	if len(snapshot.Ports) != 2 || len(snapshot.SelectedPorts) != 0 || opens.Load() != 0 {
		t.Fatalf("listing ports must not probe: %+v, opens=%d", snapshot, opens.Load())
	}
}

func TestScanOpensOnlySelectedPresentPorts(t *testing.T) {
	m, _ := releaseManager(t)
	m.ports = []string{"test-port", "missing-port"}
	m.present = func([]string) ([]string, error) { return []string{"test-port", "other-port"}, nil }
	// Even a stale or over-broad discovery result cannot grant permission.
	m.discover = func([]string) ([]string, error) { return []string{"test-port", "other-port", "missing-port"}, nil }
	opened := make(chan string, 3)
	m.open = func(port string, _ *slog.Logger) (*atClient, error) {
		opened <- port
		return nil, errors.New("test probe ended")
	}
	m.scan(context.Background())
	m.mu.Lock()
	c := m.byPort["test-port"]
	m.mu.Unlock()
	waitRelease(t, c.done)
	if len(opened) != 1 || <-opened != "test-port" {
		t.Fatal("unselected or absent port was opened")
	}
	if err := m.SetPorts(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		m.scan(context.Background())
	}
	if len(opened) != 0 {
		t.Fatal("deselected failed probe was retried")
	}
}

func TestDeselectClosesConnectionAndReselectResumes(t *testing.T) {
	m, id := releaseManager(t)
	p := newReleasePort()
	c := startReleaseConnection(m, context.Background(), id, p)
	waitRelease(t, p.reading)
	if err := m.SetPorts(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	waitRelease(t, c.done)
	if p.closes.Load() != 1 || len(m.byPort) != 0 {
		t.Fatal("deselection returned before releasing the port")
	}
	if status := m.List()[0]; status.State != "offline" || status.Port != "" {
		t.Fatal("deselected device still exposes an active port", status)
	}
	opened := make(chan struct{}, 1)
	m.open = func(string, *slog.Logger) (*atClient, error) {
		opened <- struct{}{}
		return nil, errors.New("test probe ended")
	}
	// The old reconnect action may clear a pause, but cannot select a port.
	if err := m.Reconnect(id); err != nil {
		t.Fatal(err)
	}
	m.scan(context.Background())
	if len(opened) != 0 {
		t.Fatal("reconnect bypassed port selection")
	}
	if err := m.SetPorts(context.Background(), []string{"test-port"}); err != nil {
		t.Fatal(err)
	}
	m.scan(context.Background())
	select {
	case <-opened:
	case <-time.After(time.Second):
		t.Fatal("reselection did not resume probing")
	}
}

func TestDeselectDoesNotInterruptOtherSelectedConnection(t *testing.T) {
	m, id := releaseManager(t)
	p, otherPort := newReleasePort(), newReleasePort()
	c := startReleaseConnection(m, context.Background(), id, p)
	other := startReleaseConnectionOnPort(m, context.Background(), "other-device", "other-port", otherPort)
	t.Cleanup(func() { other.interrupt(); waitRelease(t, other.done) })
	waitRelease(t, p.reading)
	waitRelease(t, otherPort.reading)
	if err := m.SetPorts(context.Background(), []string{"other-port"}); err != nil {
		t.Fatal(err)
	}
	waitRelease(t, c.done)
	if other.ctx.Err() != nil || otherPort.closes.Load() != 0 {
		t.Fatal("deselection interrupted another selected port")
	}
}

func TestDeselectCloseFailureRemainsVisibleOnRepeatedSave(t *testing.T) {
	m, id := releaseManager(t)
	p := newReleasePort()
	p.closeErr = errors.New("close failed")
	c := startReleaseConnection(m, context.Background(), id, p)
	waitRelease(t, p.reading)
	for range 2 {
		if err := m.SetPorts(context.Background(), nil); !errors.Is(err, p.closeErr) {
			t.Fatal("failed close incorrectly reported success", err)
		}
	}
	waitRelease(t, c.done)
	if err := m.SetPorts(context.Background(), []string{"test-port"}); err != nil {
		t.Fatal(err)
	}
	m.scan(context.Background())
	if len(m.byPort) != 0 || m.paused["test-port"] == nil {
		t.Fatal("failed close allowed the port to be reopened")
	}
}

func TestDeselectDuringOpenClosesLateDescriptorWithoutProbe(t *testing.T) {
	m, _ := releaseManager(t)
	p := newReleasePort()
	opening, proceed := make(chan struct{}), make(chan struct{})
	m.open = func(string, *slog.Logger) (*atClient, error) {
		close(opening)
		<-proceed
		return &atClient{port: p}, nil
	}
	m.scan(context.Background())
	waitRelease(t, opening)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := m.SetPorts(ctx, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("open still in progress should time out", err)
	}
	m.mu.Lock()
	c := m.byPort["test-port"]
	m.mu.Unlock()
	close(proceed)
	waitRelease(t, c.done)
	if p.writes.Load() != 0 || p.closes.Load() != 1 || len(m.Ports().SelectedPorts) != 0 {
		t.Fatal("late open was not closed without probing")
	}
	// Selecting the same port again clears only the deselection pause.
	if err := m.SetPorts(context.Background(), []string{"test-port"}); err != nil {
		t.Fatal(err)
	}
	m.open = func(string, *slog.Logger) (*atClient, error) { return nil, errors.New("test probe ended") }
	m.scan(context.Background())
	m.mu.Lock()
	_, paused := m.paused["test-port"]
	c = m.byPort["test-port"]
	m.mu.Unlock()
	if paused {
		t.Fatal("deselection pause blocked a new selection")
	}
	if c != nil {
		waitRelease(t, c.done)
	}
}

func TestSelectionChangedDuringEnumerationDoesNotStartProbe(t *testing.T) {
	m, _ := releaseManager(t)
	enumerating, proceed, scanned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	m.discover = func([]string) ([]string, error) {
		close(enumerating)
		<-proceed
		return []string{"test-port"}, nil
	}
	var opens atomic.Int32
	m.open = func(string, *slog.Logger) (*atClient, error) {
		opens.Add(1)
		return nil, errors.New("unexpected open")
	}
	go func() { m.scan(context.Background()); close(scanned) }()
	waitRelease(t, enumerating)
	if err := m.SetPorts(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	close(proceed)
	waitRelease(t, scanned)
	if opens.Load() != 0 || len(m.byPort) != 0 {
		t.Fatal("stale scan opened a deselected port")
	}
}

func TestPortInventoryRetainsOfflineSelectionAndDoesNotMutateIt(t *testing.T) {
	m, _ := releaseManager(t)
	m.ports = []string{"offline", "COM3"}
	m.present = func([]string) ([]string, error) { return []string{"com3", "unselected", "COM3"}, nil }
	snapshot := m.Ports()
	if len(snapshot.Ports) != 3 || !snapshot.Ports[0].Selected || !snapshot.Ports[0].Present || snapshot.Ports[1].Present || !snapshot.Ports[1].Selected {
		t.Fatalf("unexpected port inventory: %+v", snapshot)
	}
	snapshot.SelectedPorts[0] = "changed"
	if !reflect.DeepEqual(m.ports, []string{"offline", "COM3"}) {
		t.Fatal("port snapshot aliases live configuration")
	}
	m.present = func([]string) ([]string, error) { return nil, errors.New("enumeration failed") }
	snapshot = m.Ports()
	if snapshot.Error == "" || len(snapshot.SelectedPorts) != 2 || len(snapshot.Ports) != 2 {
		t.Fatal("enumeration failure lost selections")
	}
}
