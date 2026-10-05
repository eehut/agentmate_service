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
	id     string
	worker *connection
	absent bool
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
	if p := m.paused[s.Port]; p != nil && p.id == s.DeviceID {
		s.State, s.Error = "ejecting", ""
		if p.finished() {
			if err := p.error(); err != nil {
				s.Error = "could not close serial port: " + err.Error()
			} else {
				s.State = "released"
			}
		}
	}
	return s
}

// Eject prevents new probes before interrupting the worker. Success means the
// serial descriptor is closed and the worker can no longer write to it.
func (m *Manager) Eject(ctx context.Context, id string) error {
	m.mu.Lock()
	s, known := m.history[id]
	if c := m.byID[id]; c != nil {
		s, known = c.status, true
	}
	if !known || s.Port == "" {
		m.mu.Unlock()
		return ErrNotFound
	}
	p := m.paused[s.Port]
	if p != nil && p.id != id {
		m.mu.Unlock()
		return ErrConflict
	}
	if p == nil {
		c := m.byPort[s.Port]
		if c != nil && c.status.DeviceID != "" && c.status.DeviceID != id {
			m.mu.Unlock()
			return ErrConflict
		}
		p = &portPause{id: id, worker: c}
		m.paused[s.Port] = p
		m.logger.Info("device release requested", "device_id", id, "port", s.Port)
		if c != nil {
			// Cancellation is immediate; closing can block, so it runs without
			// holding the manager lock or delaying the caller's deadline.
			c.cancel()
			go c.interrupt()
		} else {
			m.logger.Info("device released", "device_id", id, "port", s.Port)
		}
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
	s, known := m.history[id]
	if !known {
		m.mu.Unlock()
		return ErrNotFound
	}
	if p := m.paused[s.Port]; p != nil {
		if p.id != id || !p.finished() || p.error() != nil {
			m.mu.Unlock()
			return ErrConflict
		}
		delete(m.paused, s.Port)
	}
	delete(m.attempts, s.Port)
	delete(m.nextAttempt, s.Port)
	m.mu.Unlock()
	m.logger.Info("device reconnect enabled", "device_id", id, "port", s.Port, "reason", "user_request")
	select {
	case m.wake <- struct{}{}:
	default:
	}
	return nil
}

func (m *Manager) refreshPausedPorts() {
	m.mu.Lock()
	observed := make(map[string]*portPause, len(m.paused))
	for port, p := range m.paused {
		observed[port] = p
	}
	m.mu.Unlock()
	if len(observed) == 0 {
		return
	}
	ports, err := m.present(m.ports)
	if err != nil {
		m.logger.Warn("serial presence enumeration failed", "error", err)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for port, p := range observed {
		if m.paused[port] != p {
			continue
		}
		present := false
		for _, candidate := range ports {
			if port == candidate || strings.HasPrefix(strings.ToUpper(port), "COM") && strings.EqualFold(port, candidate) {
				present = true
				break
			}
		}
		if !present {
			p.absent = true
		}
		if p.absent && p.finished() && p.error() == nil {
			delete(m.paused, port)
			delete(m.attempts, port)
			delete(m.nextAttempt, port)
			m.logger.Info("device reconnect enabled", "device_id", p.id, "port", port, "reason", "port_removed")
		}
	}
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
	m.mu.Lock()
	current := m.byPort[c.port] == c
	if current {
		delete(m.byPort, c.port)
	}
	c.jobPending = false
	for {
		select {
		case j := <-c.jobs:
			if j.done != nil {
				j.done <- ErrOffline
				close(j.done)
			}
		default:
			goto drained
		}
	}
drained:
	backoff := time.Duration(0)
	if current && m.paused[c.port] == nil {
		m.attempts[c.port]++
		shift := m.attempts[c.port] - 1
		if shift > 4 {
			shift = 4
		}
		backoff = time.Duration(1<<shift) * time.Second
		m.nextAttempt[c.port] = time.Now().Add(backoff)
	}
	id, previous := c.status.DeviceID, c.status.State
	if m.byID[id] == c {
		delete(m.byID, id)
		c.status.State = "offline"
		m.history[id] = c.status
	}
	if c.done != nil {
		close(c.done)
	}
	p := m.paused[c.port]
	released := p != nil && p.worker == c && c.closeErr == nil
	m.mu.Unlock()
	m.logger.Debug("device connection closed", "port", c.port, "device_id", id, "backoff_sec", int(backoff/time.Second))
	if released {
		m.logger.Info("device released", "device_id", p.id, "port", c.port)
	} else if c.closeErr != nil {
		m.logger.Warn("device serial close failed", "port", c.port, "error", c.closeErr)
	} else if current && id != "" && previous != "offline" {
		m.logger.Info("device state changed", "device_id", id, "port", c.port, "from", previous, "to", "offline", "reason", "connection_closed")
	}
}
