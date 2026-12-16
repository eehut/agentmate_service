package device

import (
	"agentmate/internal/firmware"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Uploads are bounded before parsing; the actual limit is queried from the device.
const MaxFirmwareBytes = firmware.MaxImageBytes

var ErrUnsupported = errors.New("device feature unsupported")
var firmwareVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+$`)

type Firmware struct {
	Version string
	SHA256  string
	Image   []byte
}

// ParseFirmware accepts only an ESP32-C3 AgentMate application, never a merged flash image.
func ParseFirmware(image []byte) (*Firmware, error) {
	if len(image) < 288 || len(image) > MaxFirmwareBytes || image[0] != 0xe9 || binary.LittleEndian.Uint16(image[12:14]) != 5 || binary.LittleEndian.Uint32(image[32:36]) != 0xabcd5432 {
		return nil, errors.New("expected an ESP32-C3 application .bin")
	}
	field := func(b []byte) string {
		i := strings.IndexByte(string(b), 0)
		if i < 0 {
			return ""
		}
		return string(b[:i])
	}
	if field(image[80:112]) != "agentmate_esp32" {
		return nil, errors.New("firmware belongs to another project")
	}
	version := "v" + field(image[48:80])
	if len(version) >= 32 || !firmwareVersion.MatchString(version) {
		return nil, errors.New("invalid firmware version")
	}
	sum := sha256.Sum256(image)
	return &Firmware{Version: version, SHA256: hex.EncodeToString(sum[:]), Image: append([]byte(nil), image...)}, nil
}

type OTAStatus struct {
	BLEBlock      int `json:"ble_block,omitempty"`
	writeLimit    int
	State         string `json:"state"`
	Received      int    `json:"received"`
	Size          int    `json:"size"`
	TargetVersion string `json:"target_version,omitempty"`
	Error         string `json:"error,omitempty"`
	MaxImageSize  int    `json:"max_image_size"`
}

func parseOTA(lines []string) (*OTAStatus, error) {
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "+OTA:") {
		return nil, errors.New("missing OTA response")
	}
	f := strings.Split(strings.TrimPrefix(lines[0], "+OTA:"), ",")
	if len(f) != 7 || f[6] != "XMODEM1K_CRC" {
		return nil, errors.New("unsupported OTA response")
	}
	switch f[0] {
	case "IDLE", "RECEIVING", "VERIFYING", "READY", "FAILED":
	default:
		return nil, errors.New("invalid OTA state")
	}
	received, e1 := strconv.Atoi(f[1])
	size, e2 := strconv.Atoi(f[2])
	max, e3 := strconv.Atoi(f[5])
	if e1 != nil || e2 != nil || e3 != nil || received < 0 || size < received || max < 288 || max > MaxFirmwareBytes || size > max || f[3] != "-" && (len(f[3]) >= 32 || !firmwareVersion.MatchString(f[3])) || f[4] != "-" && !validLabel(f[4], 32) {
		return nil, errors.New("invalid OTA metadata")
	}
	o := &OTAStatus{State: f[0], Received: received, Size: size, MaxImageSize: max}
	if f[3] != "-" {
		o.TargetVersion = f[3]
	}
	if f[4] != "-" {
		o.Error = f[4]
	}
	return o, nil
}

func (c *connection) queryOTA() error {
	lines, err := c.send("AT+OTA?")
	if err != nil {
		return err
	}
	o, err := parseOTA(lines)
	if err != nil {
		return err
	}
	if c.transportKind() == TransportBLE {
		lines, capErr := c.send("AT+OTACAP?")
		if capErr == nil {
			o.parseBLECapability(lines)
		} else if !optionalUnsupported(capErr) {
			return capErr
		}
	}
	c.mgr.mu.Lock()
	c.status.OTA = o
	c.remember()
	c.mgr.mu.Unlock()
	return nil
}

type UpgradeOperation struct {
	Deferred      bool      `json:"deferred,omitempty"`
	Pending       bool      `json:"pending_verification,omitempty"`
	TargetVersion string    `json:"target_version"`
	Phase         string    `json:"phase"`
	Received      int       `json:"received"`
	Size          int       `json:"size"`
	StartedAt     time.Time `json:"started_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	Error         string    `json:"error,omitempty"`
}

type upgradeTask struct {
	ble       bool
	pending   *pendingBoot
	operation UpgradeOperation // Protected by Manager.mu.
	ctx       context.Context
	cancel    context.CancelFunc
}

func (m *Manager) upgradeActive(id string) bool {
	t := m.upgrades[id]
	if t == nil {
		return false
	}
	switch t.operation.Phase {
	case "succeeded", "failed", "cancelled", "unconfirmed":
		return false
	}
	return true
}

func (m *Manager) upgradeStatus(s Status) Status {
	view := m.firmwareView(s)
	s.FirmwareUpdate = &view
	if s.OTA != nil {
		copy := *s.OTA
		s.OTA = &copy
	}
	if t := m.upgrades[s.DeviceID]; t != nil {
		copy := t.operation
		copy.Pending = t.pending != nil
		s.Upgrade = &copy
		if m.upgradeActive(s.DeviceID) {
			s.State = "upgrading"
		}
	}
	return s
}

func (m *Manager) Upgrade(id string, image []byte) (*UpgradeOperation, error) {
	firmware, err := ParseFirmware(image)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.byID[id]
	if c == nil {
		return nil, ErrOffline
	}
	if c.transportKind() == TransportBLE {
		if !c.bleUpgradeAllowed() || !bleTarget(firmware.Version) {
			return nil, ErrUnsupported
		}
	}
	if m.closing || m.pendingBoot(id) != nil || m.paused[c.port] != nil || c.jobPending || c.status.State != "online" || m.upgradeActive(id) {
		return nil, ErrConflict
	}
	if c.status.OTA == nil {
		return nil, ErrUnsupported
	}
	if len(firmware.Image) > c.status.OTA.MaxImageSize {
		return nil, errors.New("firmware exceeds device capacity")
	}
	if c.status.OTA.State != "IDLE" && c.status.OTA.State != "FAILED" && c.status.OTA.State != "READY" {
		return nil, ErrConflict
	}
	ctx, cancel := context.WithCancel(c.ctx)
	now := time.Now()
	task := &upgradeTask{ble: c.transportKind() == TransportBLE, ctx: ctx, cancel: cancel, operation: UpgradeOperation{TargetVersion: firmware.Version, Phase: "queued", Size: len(firmware.Image), StartedAt: now, UpdatedAt: now}}
	select {
	case c.jobs <- job{kind: "upgrade", firmware: firmware, upgrade: task}:
		if m.upgrades == nil {
			m.upgrades = make(map[string]*upgradeTask)
		}
		m.upgrades[id] = task
		c.jobPending = true
		m.logger.Info("device firmware upgrade requested", "device_id", id, "target_version", firmware.Version, "size", len(firmware.Image))
		copy := task.operation
		return &copy, nil
	default:
		cancel()
		return nil, ErrConflict
	}
}

func (m *Manager) CancelUpgrade(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.upgradeActive(id) {
		return ErrConflict
	}
	t := m.upgrades[id]
	// Once committed, cancellation cannot undo the boot selection.
	if t.operation.Phase == "committing" || t.operation.Phase == "restarting" {
		return ErrConflict
	}
	t.cancel()
	return nil
}

func (c *connection) upgradeProgress(t *upgradeTask, phase string, received int, err error) {
	c.mgr.mu.Lock()
	previous := t.operation.Phase
	t.operation.Phase = phase
	t.operation.Received = received
	t.operation.UpdatedAt = time.Now()
	if err != nil {
		t.operation.Error = err.Error()
	}
	c.mgr.mu.Unlock()
	if previous != phase {
		c.mgr.logger.Info("device firmware upgrade state changed", "device_id", c.status.DeviceID, "phase", phase, "target_version", t.operation.TargetVersion)
	}
}

func (c *connection) runUpgrade(f *Firmware, t *upgradeTask) {
	defer t.cancel()
	// A failed binary operation closes this worker. Rediscovery restores AT only after
	// the receiver's own cleanup; it must never resume heartbeat writes into XMODEM.
	phase := "failed"
	result := c.performUpgrade(f, t)
	if errors.Is(result, errAwaitingBoot) {
		// Re-discovery owns verification. End the old worker, even if COMMIT lost its reply.
		c.cancel()
		return
	}
	if result != nil && t.ctx.Err() != nil && !t.ble {
		result = t.ctx.Err()
	}
	if result == nil {
		phase = "succeeded"
	} else if errors.Is(result, context.Canceled) {
		phase = "cancelled"
	}
	if result != nil {
		c.setState("degraded", result.Error())
	}
	c.mgr.mu.Lock()
	received := t.operation.Received
	c.mgr.mu.Unlock()
	c.upgradeProgress(t, phase, received, result)
}

func (c *connection) performUpgrade(f *Firmware, t *upgradeTask) error {
	if err := t.ctx.Err(); err != nil {
		return err
	}
	if err := c.queryOTA(); err != nil {
		return err
	}
	c.mgr.mu.Lock()
	o := *c.status.OTA
	c.mgr.mu.Unlock()
	if err := t.ctx.Err(); err != nil {
		return err
	}
	if c.transportKind() == TransportBLE {
		return c.performBLEUpgrade(f, t, o)
	}
	if o.State == "READY" {
		if _, err := c.send("AT+OTAABORT"); err != nil {
			return err
		}
		o.State = "IDLE"
	}
	if o.State != "IDLE" && o.State != "FAILED" {
		return ErrConflict
	}
	if len(f.Image) > o.MaxImageSize {
		return errors.New("firmware exceeds device capacity")
	}
	if err := t.ctx.Err(); err != nil {
		return err
	}
	c.upgradeProgress(t, "preparing", 0, nil)
	// Never retry BEGIN: a lost OK may already have switched the receiver to binary mode.
	if _, err := c.command(fmt.Sprintf("AT+OTABEGIN=%s,%d,%s", f.Version, len(f.Image), f.SHA256), 30*time.Second); err != nil {
		var at atError
		if !errors.As(err, &at) {
			c.retryAfter = time.Now().Add(40 * time.Second)
		}
		return err
	}
	c.upgradeProgress(t, "transferring", 0, nil)
	if err := c.client.uploadXMODEM(t.ctx, f.Image, func(n int) { c.upgradeProgress(t, "transferring", n, nil) }); err != nil {
		// Cancellation occurs at a packet boundary. If disconnected, closing the port
		// leaves the running image untouched and the receiver eventually times out.
		var writeErr binaryWriteError
		if errors.As(err, &writeErr) {
			c.retryAfter = time.Now().Add(40 * time.Second)
			return err
		}
		if cancelErr := c.client.writeBinary([]byte{xCAN, xCAN}); cancelErr != nil {
			c.retryAfter = time.Now().Add(40 * time.Second)
			return err
		}
		_, terminalErr := c.client.otaTerminal(40 * time.Second)
		var at atError
		if terminalErr != nil && !errors.As(terminalErr, &at) {
			c.retryAfter = time.Now().Add(40 * time.Second)
		}
		return err
	}
	c.upgradeProgress(t, "verifying", len(f.Image), nil)
	lines, err := c.client.otaTerminal(40 * time.Second)
	if err != nil && !errors.Is(err, errOTAResultTimeout) {
		return err
	}
	if err != nil {
		// The terminal result may have been lost; the documented cleanup window has elapsed.
		lines, err = c.send("AT+OTA?")
		if err != nil {
			return err
		}
	}
	ready, err := parseOTA(lines)
	if err != nil {
		return err
	}
	if ready.State != "READY" || ready.Size != len(f.Image) || ready.Received != len(f.Image) || ready.TargetVersion != f.Version || ready.Error != "" {
		return errors.New("firmware did not reach validated READY state")
	}
	// Hold the same lock as CancelUpgrade to make the commit boundary atomic.
	c.mgr.mu.Lock()
	if err := t.ctx.Err(); err != nil {
		c.mgr.mu.Unlock()
		_, _ = c.send("AT+OTAABORT")
		return err
	}
	t.operation.Phase = "committing"
	t.operation.UpdatedAt = time.Now()
	c.mgr.mu.Unlock()
	_, commitErr := c.command("AT+OTACOMMIT", 5*time.Second)
	var at atError
	if errors.As(commitErr, &at) {
		return commitErr
	}
	// An absent COMMIT response is ambiguous. Verify the running version after self-test.
	c.upgradeProgress(t, "restarting", len(f.Image), nil)
	return c.verifyUpgrade(f.Version, 35*time.Second)
}

func (c *connection) verifyUpgrade(version string, wait time.Duration) error {
	select {
	case <-c.ctx.Done():
		return c.ctx.Err()
	case <-time.After(wait):
	}
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		if c.ctx.Err() != nil {
			return c.ctx.Err()
		}
		if err := c.client.port.ResetInputBuffer(); err != nil {
			return err
		}
		h, err := c.client.handshake()
		if err == nil {
			if h.ID != c.status.DeviceID || h.Model != c.status.Model || h.Mode != "NORMAL" {
				return errors.New("device identity changed after firmware upgrade")
			}
			c.mgr.mu.Lock()
			c.status.Firmware = h.Firmware
			c.mgr.mu.Unlock()
			if h.Firmware != version {
				return fmt.Errorf("device running %s instead of %s after restart (possible rollback)", h.Firmware, version)
			}
			if err := c.initialize(); err != nil {
				return err
			}
			c.onlineSince = time.Now()
			c.setState("online", "")
			return nil
		}
		select {
		case <-c.ctx.Done():
			return c.ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return errors.New("could not verify running firmware after restart")
}
