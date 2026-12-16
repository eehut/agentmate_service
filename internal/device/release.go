package device

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.bug.st/serial"
)

var ErrNotFound = errors.New("unknown device")

type portPause struct {
	id         string
	worker     *connection
	absent     bool
	deselected bool
}

func (p *portPause) finished() bool {
	if p.worker == nil {
		return true
	}
	select {
	case <-p.worker.done:
		return true
	default:
		return false
	}
}

func (p *portPause) error() error {
	if p.worker != nil {
		return p.worker.closeErr // Caller has observed done closing.
	}
	return nil
}

// pausedStatus is called with m.mu held. Pausing overlays the worker's state
// rather than modifying fields the worker reads without locking.
func (m *Manager) pausedStatus(s Status) Status {
	if port, p := m.pausedPort(s.DeviceID); p != nil {
		s.Port = port
		s.State, s.Error = "ejecting", ""
		if p.finished() {
			if err := p.error(); err != nil {
				s.Error = "could not close serial port: " + err.Error()
			} else if p.deselected {
				s.Port, s.State = "", "offline"
			} else {
				s.State = "released"
			}
		}
	}
	return s
}

// pausedPort is called with m.mu held. The device ID labels the release action;
// it does not assert which device will next be found on this port.
func (m *Manager) pausedPort(id string) (string, *portPause) {
	if c := m.byID[id]; c != nil {
		if p := m.paused[c.port]; p != nil && p.id == id {
			return c.port, p
		}
		return "", nil
	}
	for port, p := range m.paused {
		if p.id == id {
			return port, p
		}
	}
	return "", nil
}

// Eject prevents new probes before interrupting the worker. Success means the
// serial descriptor is closed and the worker can no longer write to it.
func (m *Manager) Eject(ctx context.Context, id string) error {
	m.mu.Lock()
	if m.upgradeActive(id) {
		m.mu.Unlock()
		return ErrConflict
	}
	port, p := m.pausedPort(id)
	if p == nil {
		c := m.byID[id]
		if c == nil {
			_, known := m.history[id]
			hasPaired := false
			if m.paired != nil {
				_, hasPaired = m.paired.Get(id)
			}
			m.mu.Unlock()
			if known || hasPaired {
				return ErrOffline
			}
			return ErrNotFound
		}
		if c.transportKind() == TransportBLE {
			m.blePaused[id] = true
			m.logger.Info("Bluetooth device release requested", "device_id", id)
			c.cancel()
			go c.interrupt()
			m.mu.Unlock()
			select {
			case <-c.done:
			case <-ctx.Done():
				return ctx.Err()
			}
			if c.closeErr != nil {
				return fmt.Errorf("close Bluetooth device link: %w", c.closeErr)
			}
			return nil
		}
		port = c.port
		if m.byPort[port] != c || m.paused[port] != nil {
			m.mu.Unlock()
			return ErrConflict
		}
		p = &portPause{id: id, worker: c}
		m.paused[port] = p
		m.logger.Info("device release requested", "device_id", id, "port", port)
		// Cancellation is immediate; closing can block, so it runs without
		// holding the manager lock or delaying the caller's deadline.
		c.cancel()
		go c.interrupt()
	}
	m.mu.Unlock()
	if p.worker != nil {
		select {
		case <-p.worker.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := p.error(); err != nil {
		return fmt.Errorf("close device serial port: %w", err)
	}
	return nil
}

func (m *Manager) Reconnect(id string) error {
	m.mu.Lock()
	if m.upgradeActive(id) {
		m.mu.Unlock()
		return ErrConflict
	}
	_, known := m.history[id]
	hasPaired := false
	var pairedBLEID string
	if m.paired != nil {
		if rec, ok := m.paired.Get(id); ok {
			hasPaired = true
			pairedBLEID = rec.BLEIdentifier
		}
	}
	if !known && !hasPaired && m.byID[id] == nil {
		m.mu.Unlock()
		return ErrNotFound
	}
	if m.blePaused[id] {
		delete(m.blePaused, id)
		if pairedBLEID != "" {
			delete(m.bleAttempts, pairedBLEID)
			delete(m.bleNextAttempt, pairedBLEID)
		}
		m.logger.Info("Bluetooth pause cleared", "device_id", id, "reason", "user_request")
	}
	for _, p := range m.paused {
		if p.id == id && (!p.finished() || p.error() != nil) {
			m.mu.Unlock()
			return ErrConflict
		}
	}
	for port, p := range m.paused {
		if p.id != id {
			continue
		}
		delete(m.paused, port)
		delete(m.attempts, port)
		delete(m.nextAttempt, port)
		if p.worker != nil && time.Now().Before(p.worker.retryAfter) {
			m.nextAttempt[port] = p.worker.retryAfter
		}
		m.logger.Info("serial port pause cleared", "device_id", id, "port", port, "reason", "user_request")
	}
	m.mu.Unlock()
	m.logger.Info("device reconnect enabled", "device_id", id, "reason", "user_request")
	select {
	case m.wake <- struct{}{}:
	default:
	}
	return nil
}

// refreshPortPresence checks channels without opening them or consulting device
// history. Failure to enumerate is not evidence that a channel was removed.
func (m *Manager) refreshPortPresence() ([]string, bool) {
	m.mu.Lock()
	connections := make(map[string]*connection, len(m.byPort))
	for port, c := range m.byPort {
		connections[port] = c
	}
	pauses := make(map[string]*portPause, len(m.paused))
	for port, p := range m.paused {
		pauses[port] = p
	}
	selected := append([]string{}, m.ports...)
	m.mu.Unlock()
	ports, err := m.present(selected)
	if err != nil {
		m.logger.Warn("serial presence enumeration failed", "error", err)
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for port, c := range connections {
		if m.byPort[port] == c && c.ctx.Err() == nil && !containsPort(ports, port) {
			c.cancel()
			go c.interrupt()
		}
	}
	for port, p := range pauses {
		// Do not apply an older enumeration result to a concurrent release.
		if m.paused[port] != p {
			continue
		}
		if !containsPort(ports, port) {
			p.absent = true
		}
		if p.absent && p.finished() && p.error() == nil {
			delete(m.paused, port)
			delete(m.attempts, port)
			delete(m.nextAttempt, port)
			m.logger.Info("device reconnect enabled", "device_id", p.id, "port", port, "reason", "port_removed")
		}
	}
	return ports, true
}

func containsPort(ports []string, port string) bool {
	for _, candidate := range ports {
		if port == candidate || strings.HasPrefix(strings.ToUpper(port), "COM") && strings.EqualFold(port, candidate) {
			return true
		}
	}
	return false
}

// presentPorts enumerates without opening devices. Explicit Unix paths may be
// symlinks outside the serial library's naming filters; stat them as well.
func presentPorts(explicit []string) ([]string, error) {
	ports, err := serial.GetPortsList()
	if err != nil {
		return nil, err
	}
	for _, port := range explicit {
		if !filepath.IsAbs(port) {
			continue
		}
		if _, err := os.Stat(port); err == nil {
			ports = append(ports, port)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("inspect serial port presence: %w", err)
		}
	}
	return ports, nil
}

func (c *connection) interrupt() {
	c.cancel()
	c.clientMu.Lock()
	c.stopping = true
	client := c.client
	c.clientMu.Unlock()
	if client != nil {
		_ = client.close()
	}
}

func (c *connection) finish() {
	if c.cancel != nil {
		c.cancel()
	}
	c.clientMu.Lock()
	client := c.client
	c.clientMu.Unlock()
	if client != nil {
		c.closeErr = client.close()
	}
	m := c.mgr
	isBLE := c.transportKind() == TransportBLE
	m.mu.Lock()
	var current bool
	if isBLE {
		current = m.byBLE[c.bleID] == c
		if current {
			delete(m.byBLE, c.bleID)
		}
	} else {
		current = m.byPort[c.port] == c
		if current {
			delete(m.byPort, c.port)
		}
	}
	c.jobPending = false
	for {
		select {
		case j := <-c.jobs:
			if j.upgrade != nil {
				j.upgrade.cancel()
				j.upgrade.operation.Phase = "cancelled"
				j.upgrade.operation.Error = "device disconnected before upgrade started"
				j.upgrade.operation.UpdatedAt = time.Now()
			}
			if j.done != nil {
				j.done <- ErrOffline
				close(j.done)
			}
		default:
			goto drained
		}
	}
drained:
	id, previous := c.status.DeviceID, c.status.State
	backoff := time.Duration(0)
	if isBLE {
		if current && !c.preempted && !m.blePaused[id] {
			m.bleAttempts[c.bleID]++
			shift := m.bleAttempts[c.bleID] - 1
			if shift > 4 {
				shift = 4
			}
			backoff = time.Duration(1<<shift) * time.Second
			m.bleNextAttempt[c.bleID] = time.Now().Add(backoff)
		}
	} else {
		if current && m.paused[c.port] == nil {
			m.attempts[c.port]++
			shift := m.attempts[c.port] - 1
			if shift > 4 {
				shift = 4
			}
			backoff = time.Duration(1<<shift) * time.Second
			m.nextAttempt[c.port] = time.Now().Add(backoff)
			if m.nextAttempt[c.port].Before(c.retryAfter) {
				m.nextAttempt[c.port] = c.retryAfter
				backoff = time.Until(c.retryAfter)
			}
		}
	}
	wasActive := m.byID[id] == c
	if wasActive {
		delete(m.byID, id)
		c.status.State = "offline"
		c.remember()
	}
	if c.done != nil {
		close(c.done)
	}
	var p *portPause
	var released bool
	if isBLE {
		released = m.blePaused[id] && c.closeErr == nil
	} else {
		p = m.paused[c.port]
		released = p != nil && p.worker == c && c.closeErr == nil
	}
	shouldWakeBLE := !isBLE && wasActive && m.bleEnabled && m.paired != nil
	m.mu.Unlock()
	if isBLE {
		m.logger.Debug("Bluetooth connection closed", "ble_id", c.bleID, "device_id", id, "backoff_sec", int(backoff/time.Second))
		if c.preempted {
			m.logger.Info("Bluetooth connection closed after wired handoff", "device_id", id)
		} else if released {
			m.logger.Info("Bluetooth device released", "device_id", id)
		} else if c.closeErr != nil {
			m.logger.Warn("Bluetooth close failed", "ble_id", c.bleID, "error", c.closeErr)
		} else if current && wasActive && id != "" && previous != "offline" {
			m.logger.Info("device state changed", "device_id", id, "ble_id", c.bleID, "from", previous, "to", "offline", "reason", "connection_closed")
		}
		return
	}
	m.logger.Debug("device connection closed", "port", c.port, "device_id", id, "backoff_sec", int(backoff/time.Second))
	if released {
		m.logger.Info("device released", "device_id", p.id, "port", c.port)
	} else if c.closeErr != nil {
		m.logger.Warn("device serial close failed", "port", c.port, "error", c.closeErr)
	} else if current && id != "" && previous != "offline" {
		m.logger.Info("device state changed", "device_id", id, "port", c.port, "from", previous, "to", "offline", "reason", "connection_closed")
	}
	if shouldWakeBLE {
		m.wakeScan()
	}
}
