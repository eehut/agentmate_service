package update

import (
	"errors"
	"os"
	"path/filepath"

	"agentmate/internal/securestore"
)

// Policy is replaced as a whole. Published slices are immutable.
type Policy struct {
	Check   bool     `json:"check"`
	Service bool     `json:"service"`
	Devices []string `json:"devices"`
}

func (m *Manager) loadPolicy() {
	var p Policy
	err := securestore.Read(filepath.Join(m.root, "policy.json"), &p)
	if errors.Is(err, os.ErrNotExist) {
		p = Policy{Check: true}
	} else if err != nil {
		m.logger.Warn("automatic updates disabled: cannot read policy", "error", err)
		return
	}
	m.view.Policy = &p
}

func (m *Manager) SetPolicy(p Policy) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.view.Policy == nil {
		return errors.New("update policy unavailable")
	}
	if err := securestore.Write(filepath.Join(m.root, "policy.json"), p); err != nil {
		return err
	}
	m.view.Policy = &p
	return nil
}

// Cached avoids starting a platform probe on each scheduler tick.
func (m *Manager) Cached() View { return m.currentView() }
func (m *Manager) Busy() bool {
	op, err := m.read()
	return err != nil || op != nil && active(op.Phase)
}
