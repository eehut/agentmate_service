package device

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// discoveryPort supports the real handshake and initialization sequence. Only
// the worker accesses its protocol buffers; Close may interrupt it concurrently.
type discoveryPort struct {
	fakePort
	closed atomic.Bool
}

func (p *discoveryPort) Read(b []byte) (int, error) {
	if p.closed.Load() {
		return 0, io.EOF
	}
	return p.fakePort.Read(b)
}
func (p *discoveryPort) Write(b []byte) (int, error) {
	if p.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	return p.fakePort.Write(b)
}
func (p *discoveryPort) Close() error {
	p.closed.Store(true)
	return nil
}

func discoveryPeer(m *Manager, id string) *discoveryPort {
	p := &discoveryPort{}
	p.answer = func(command string) string {
		switch {
		case strings.HasPrefix(command, "AT+HELLO=2,"):
			brand := "agentmate"
			peerID := id
			if id == "unsupported" {
				brand, peerID = "other", strings.Repeat("c", 32)
			}
			return "+HELLO:2," + brand + "," + strings.TrimPrefix(command, "AT+HELLO=2,") + "," + peerID + ",AGM-C3,v1.0,8,4,NORMAL\r\nOK\r\n"
		case strings.HasPrefix(command, "AT+TIME="):
			fields := strings.Split(strings.TrimPrefix(command, "AT+TIME="), ",")
			return "+TIME:" + fields[0] + ",0," + fields[1] + "\r\nOK\r\n"
		case command == "AT+LIST?":
			return "+LIST:" + m.epoch + ",0,8\r\nOK\r\n"
		case command == "AT+TFTBRIGHT?":
			return "+TFTBRIGHT:50\r\nOK\r\n"
		case command == "AT+LEDBRIGHT?":
			return "+LEDBRIGHT:50\r\nOK\r\n"
		case command == "AT+TFTROTATE?":
			return "+TFTROTATE:0\r\nOK\r\n"
		case strings.HasPrefix(command, "AT+PING="):
			return "+PONG:" + strings.TrimPrefix(command, "AT+PING=") + ",0\r\nOK\r\n"
		default:
			return "OK\r\n"
		}
	}
	return p
}

func waitDeviceOnline(t *testing.T, m *Manager, ctx context.Context, id, port string) *connection {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m.scan(ctx)
		m.mu.Lock()
		c := m.byID[id]
		online := c != nil && c.port == port && c.status.State == "online"
		m.mu.Unlock()
		if online {
			return c
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("device %s did not connect on %s: %+v", id, port, m.List())
	return nil
}

func assertHistoricalOffline(t *testing.T, m *Manager, ids ...string) {
	t.Helper()
	for _, id := range ids {
		found := false
		for _, s := range m.List() {
			if s.DeviceID == id {
				found = true
				if s.State != "offline" || s.Port != "" {
					t.Fatalf("historical device still associated with a channel: %+v", s)
				}
			}
		}
		if !found {
			t.Fatalf("device history was lost: %s", id)
		}
	}
}

func TestDiscoverySeparatesSharedPortFromDeviceHistory(t *testing.T) {
	m, a := releaseManager(t)
	// Every port used in this discovery scenario is explicitly authorized.
	m.ports = []string{"test-port", "other-port", "duplicate-port", "unsupported-port"}
	b := strings.Repeat("b", 32)
	m.history[b] = deviceRecord{DeviceID: b, State: "offline"}
	// Historical devices must not consume connection capacity.
	for _, id := range []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"} {
		id = strings.Repeat(id, 32)
		m.history[id] = deviceRecord{DeviceID: id, State: "offline"}
	}
	ports, peerID := []string{"test-port"}, a
	m.discover = func([]string) ([]string, error) { return ports, nil }
	m.present = func([]string) ([]string, error) { return ports, nil }
	var opens atomic.Int32
	m.open = func(string, *slog.Logger) (*atClient, error) {
		opens.Add(1)
		return &atClient{port: discoveryPeer(m, peerID)}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		m.mu.Lock()
		workers := make([]*connection, 0, len(m.byPort))
		for _, c := range m.byPort {
			workers = append(workers, c)
		}
		m.mu.Unlock()
		for _, c := range workers {
			c.interrupt()
			waitRelease(t, c.done)
		}
	})

	// A -> B -> A, each time on the same path with both histories retained.
	for turn, id := range []string{a, b, a} {
		peerID, ports = id, []string{"test-port"}
		m.scan(ctx)
		assertHistoricalOffline(t, m, a, b)
		c := waitDeviceOnline(t, m, ctx, id, "test-port")
		other := b
		if id == b {
			other = a
		}
		assertHistoricalOffline(t, m, other)
		if err := m.Eject(ctx, other); !errors.Is(err, ErrOffline) {
			t.Fatal("historical device could release another device's port:", err)
		}
		before := opens.Load()
		m.scan(ctx)
		m.scan(ctx)
		if opens.Load() != before {
			t.Fatal("a busy port was opened more than once")
		}
		if turn == 2 {
			break // Keep the third connection for the release/replacement case.
		}
		ports = nil
		m.scan(ctx)
		waitRelease(t, c.done)
		assertHistoricalOffline(t, m, a, b)
	}
	if opens.Load() != 3 {
		t.Fatal("unexpected number of serial opens", opens.Load())
	}

	if err := m.Eject(ctx, a); err != nil {
		t.Fatal(err)
	}
	peerID = b
	if err := m.Reconnect(b); err != nil {
		t.Fatal(err)
	}
	m.scan(ctx)
	if opens.Load() != 3 {
		t.Fatal("another device's reconnect resumed the paused port")
	}
	assertHistoricalOffline(t, m, b)
	if err := m.Reconnect(a); err != nil {
		t.Fatal(err)
	}
	assertHistoricalOffline(t, m, a, b)
	c := waitDeviceOnline(t, m, ctx, b, "test-port")
	assertHistoricalOffline(t, m, a)

	// An enumeration failure is not an unplug.
	m.present = func([]string) ([]string, error) { return nil, errors.New("enumeration failed") }
	m.scan(ctx)
	if c.ctx.Err() != nil {
		t.Fatal("enumeration failure interrupted an online connection")
	}
	m.present = func([]string) ([]string, error) { return ports, nil }
	ports = nil
	m.scan(ctx)
	waitRelease(t, c.done)
	assertHistoricalOffline(t, m, b)

	// The same identity can reconnect on a different channel.
	ports = []string{"other-port"}
	c = waitDeviceOnline(t, m, ctx, b, "other-port")
	assertHistoricalOffline(t, m, a)

	// A genuinely duplicate live ID is rejected without corrupting its history.
	ports = []string{"other-port", "duplicate-port"}
	m.scan(ctx)
	m.mu.Lock()
	duplicate := m.byPort["duplicate-port"]
	m.mu.Unlock()
	waitRelease(t, duplicate.done)
	m.mu.Lock()
	if m.byID[b] != c || m.history[b].State != "online" {
		t.Error("duplicate connection replaced the live device")
	}
	m.mu.Unlock()

	// Unsupported channels are closed without adding a historical device.
	peerID, ports = "unsupported", []string{"other-port", "unsupported-port"}
	m.scan(ctx)
	m.mu.Lock()
	unsupported := m.byPort["unsupported-port"]
	m.mu.Unlock()
	waitRelease(t, unsupported.done)
	if len(m.List()) != 11 {
		t.Fatal("unsupported device entered device history")
	}
}

func TestReconnectHistoryOnlyWakesDiscovery(t *testing.T) {
	m, id := releaseManager(t)
	m.nextAttempt["other-port"] = time.Now().Add(time.Hour)
	if err := m.Reconnect(id); err != nil {
		t.Fatal(err)
	}
	if len(m.wake) != 1 || len(m.paused) != 0 || len(m.byPort) != 0 || m.nextAttempt["other-port"].IsZero() {
		t.Fatal("reconnecting a history record modified a serial channel")
	}
	if err := m.Eject(context.Background(), id); !errors.Is(err, ErrOffline) {
		t.Fatal("offline history can be released:", err)
	}
}
