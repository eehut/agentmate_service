package device

import (
	"errors"
	"os"
	"time"

	"agentmate/internal/securestore"
)

// Persist only commit intent. No firmware bytes or BLE credentials are needed.
type pendingBoot struct {
	Model, Slot, Digest, Version string
	Started                      time.Time
}

type runningImage struct{ slot, state, digest string }

func validSlot(slot string) bool { return slot == "ota_0" || slot == "ota_1" }

func (c *connection) runningImage() (runningImage, error) {
	lines, err := c.send("AT+OTARUN?")
	if err != nil {
		return runningImage{}, err
	}
	v, err := otaFields(lines, "+OTARUN:", 3)
	if err != nil || !validSlot(v[0]) || !validHex(v[2], 64) || (v[1] != "VALID" && v[1] != "UNKNOWN" && v[1] != "PENDING_VERIFY") {
		return runningImage{}, errors.New("invalid running image identity")
	}
	return runningImage{v[0], v[1], v[2]}, nil
}

// Manager.mu protects all upgrade and journal state.
func (m *Manager) pendingBoot(id string) *pendingBoot {
	if t := m.upgrades[id]; t != nil {
		return t.pending
	}
	return nil
}

func (m *Manager) bleUpgradeActive(id string) bool {
	t := m.upgrades[id]
	return t != nil && t.ble && m.upgradeActive(id)
}

func (m *Manager) loadBoots(storePath string) error {
	if storePath == "" {
		return nil
	}
	m.bootPath = storePath + ".ota"
	var boots map[string]pendingBoot
	if err := securestore.Read(m.bootPath, &boots); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for id, p := range boots {
		if !validHex(id, 32) || !validSlot(p.Slot) || !validHex(p.Digest, 64) || !bleTarget(p.Version) || p.Started.IsZero() {
			return errors.New("invalid pending firmware record")
		}
		m.upgrades[id] = &upgradeTask{ble: true, pending: &p, operation: UpgradeOperation{
			TargetVersion: p.Version, Phase: "restarting", StartedAt: p.Started, UpdatedAt: p.Started,
		}}
	}
	return nil
}

func (m *Manager) saveBoots() error {
	if m.bootPath == "" {
		return nil
	}
	boots := make(map[string]pendingBoot)
	for id, t := range m.upgrades {
		if t.pending != nil {
			boots[id] = *t.pending
		}
	}
	return securestore.Write(m.bootPath, boots)
}

func (c *connection) reserveCommit(t *upgradeTask, p *pendingBoot) error {
	m := c.mgr
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := t.ctx.Err(); err != nil {
		return err
	}
	if m.closing || m.byID[c.status.DeviceID] != c || m.upgrades[c.status.DeviceID] != t {
		return ErrConflict
	}
	t.pending = p
	if err := m.saveBoots(); err != nil {
		t.pending = nil
		return err
	}
	t.operation.Phase = "committing"
	t.operation.UpdatedAt = time.Now()
	return nil
}

func (m *Manager) finishBoot(id string, t *upgradeTask, phase, problem string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t != m.upgrades[id] || t.pending == nil {
		return
	}
	t.pending = nil
	t.operation.Phase = phase
	t.operation.Error = problem
	t.operation.UpdatedAt = time.Now()
	if err := m.saveBoots(); err != nil {
		m.logger.Warn("could not clear pending firmware record", "error", err)
	}
	m.logger.Info("device firmware verification completed", "device_id", id, "phase", phase)
}

func (m *Manager) expireBoots() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.upgrades {
		if t.pending != nil && t.operation.Phase == "restarting" && time.Since(t.pending.Started) >= 90*time.Second {
			t.operation.Phase = "unconfirmed"
			t.operation.Error = "waiting for device identity and boot state"
			t.operation.UpdatedAt = time.Now()
		}
	}
}

// A new authenticated BLE worker, or the same device on a selected serial port,
// can finish a pending verification. A successful HELLO alone is insufficient.
func (c *connection) verifyPendingBoot() {
	m := c.mgr
	m.mu.Lock()
	id := c.status.DeviceID
	t := m.upgrades[id]
	if t == nil || t.pending == nil || m.byID[id] != c || t.operation.Phase == "committing" || time.Now().Before(c.nextBootCheck) {
		m.mu.Unlock()
		return
	}
	p := *t.pending
	version, model := c.status.Firmware, c.status.Model
	interval := 2 * time.Second
	if t.operation.Phase == "unconfirmed" {
		interval = 30 * time.Second
	}
	c.nextBootCheck = time.Now().Add(interval)
	m.mu.Unlock()
	running, err := c.runningImage()
	if err != nil || running.state == "PENDING_VERIFY" {
		return
	}
	if running.slot != p.Slot {
		if time.Since(p.Started) > 5*time.Second {
			m.finishBoot(id, t, "failed", "device is running the previous slot (commit not applied or rolled back)")
		}
		return
	}
	if running.state != "VALID" {
		return
	}
	if p.Model != model || p.Version != version || p.Digest != running.digest {
		m.finishBoot(id, t, "failed", "running firmware identity differs from target")
		return
	}
	m.finishBoot(id, t, "succeeded", "")
}

func (m *Manager) DismissVerification(id string) error {
	m.mu.Lock()
	t := m.upgrades[id]
	if t == nil || t.pending == nil || t.operation.Phase != "unconfirmed" {
		m.mu.Unlock()
		return ErrConflict
	}
	m.mu.Unlock()
	m.finishBoot(id, t, "unconfirmed", "verification ended without confirmation")
	return nil
}
