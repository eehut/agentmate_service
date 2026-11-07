package device

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

type SerialPort struct {
	Name     string `json:"name"`
	Present  bool   `json:"present"`
	Selected bool   `json:"selected"`
	State    string `json:"state"`
	Error    string `json:"error,omitempty"`
}

type PortSnapshot struct {
	Ports         []SerialPort `json:"ports"`
	SelectedPorts []string     `json:"selected_ports"`
	Error         string       `json:"error,omitempty"`
}

func selectedPorts(ports []string) []string {
	selected := []string{}
	for _, port := range ports {
		if strings.HasPrefix(strings.ToUpper(port), "COM") {
			port = strings.ToUpper(port)
		}
		if !containsPort(selected, port) {
			selected = append(selected, port)
		}
	}
	return selected
}

// Ports only enumerates system names. It never opens a serial descriptor or
// sends a probe, and retains selected ports while they are unplugged.
func (m *Manager) Ports() PortSnapshot {
	m.mu.Lock()
	selected := append([]string{}, m.ports...)
	m.mu.Unlock()
	present, err := m.present(selected)
	snapshot := PortSnapshot{Ports: []SerialPort{}, SelectedPorts: selected}
	if err != nil {
		snapshot.Error = "could not enumerate serial ports: " + err.Error()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	snapshot.SelectedPorts = append([]string{}, m.ports...)
	names := selectedPorts(append(append([]string{}, present...), m.ports...))
	for _, name := range names {
		p := SerialPort{Name: name, Present: err == nil && containsPort(present, name), Selected: containsPort(m.ports, name), State: "idle"}
		if p.Selected {
			p.State = "waiting"
		}
		if c := m.byPort[name]; c != nil {
			p.State, p.Error = c.status.State, c.status.Error
		}
		if pause := m.paused[name]; pause != nil {
			p.State = "ejecting"
			if pause.finished() {
				p.State = "released"
				if err := pause.error(); err != nil {
					p.State, p.Error = "ejecting", "could not close serial port: "+err.Error()
				}
			}
		}
		snapshot.Ports = append(snapshot.Ports, p)
	}
	sort.Slice(snapshot.Ports, func(i, j int) bool { return snapshot.Ports[i].Name < snapshot.Ports[j].Name })
	return snapshot
}

// SetPorts applies an explicit allowlist. Removed ports are cancelled before
// releasing the lock, including workers still opening or probing the device.
// A successful return means all removed workers have closed their descriptors.
// A timeout leaves the selection applied and closure continuing in background.
func (m *Manager) SetPorts(ctx context.Context, ports []string) error {
	m.mu.Lock()
	previous := m.ports
	m.ports = selectedPorts(ports)
	for _, port := range m.ports {
		if containsPort(previous, port) {
			continue
		}
		delete(m.attempts, port)
		delete(m.nextAttempt, port)
	}
	var stopping []*connection
	seen := make(map[*connection]bool)
	for port, c := range m.byPort {
		if containsPort(m.ports, port) {
			continue
		}
		if m.paused[port] == nil {
			m.paused[port] = &portPause{id: c.status.DeviceID, worker: c, deselected: true}
		}
		c.cancel()
		go c.interrupt()
		stopping = append(stopping, c)
		seen[c] = true
	}
	// Keep reporting an earlier release failure until it is resolved. A repeated
	// save must not claim success merely because the worker has already exited.
	for port, pause := range m.paused {
		if !containsPort(m.ports, port) && pause.worker != nil && !seen[pause.worker] {
			stopping = append(stopping, pause.worker)
			seen[pause.worker] = true
		}
	}
	m.mu.Unlock()
	m.logger.Info("serial port selection changed", "selected", len(ports))
	select {
	case m.wake <- struct{}{}:
	default:
	}
	for _, c := range stopping {
		select {
		case <-c.done:
			if c.closeErr != nil {
				return fmt.Errorf("close deselected serial port: %w", c.closeErr)
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
