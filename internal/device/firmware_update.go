package device

import (
	"context"
	"errors"
	"fmt"
	"time"

	"agentmate/internal/firmware"
)

type FirmwareUpdateView struct {
	Model             string            `json:"model"`
	CurrentVersion    string            `json:"current_version"`
	CheckedAt         *time.Time        `json:"checked_at,omitempty"`
	Latest            *firmware.Release `json:"latest,omitempty"`
	Checking          bool              `json:"checking"`
	Available         bool              `json:"available"`
	CanCheck          bool              `json:"can_check"`
	CanUpgrade        bool              `json:"can_upgrade"`
	NoRelease         bool              `json:"no_release,omitempty"`
	CheckError        string            `json:"check_error,omitempty"`
	UnsupportedReason string            `json:"unsupported_reason,omitempty"`
}

type firmwareCheck struct {
	model      string
	latest     *firmware.Release
	checkedAt  *time.Time
	checking   bool
	noRelease  bool
	checkError string
}

// firmwareView and observedDevice are called with m.mu held. GET never contacts the repository.
func (m *Manager) firmwareView(s Status) FirmwareUpdateView {
	v := FirmwareUpdateView{Model: s.Model, CurrentVersion: s.Firmware, CanCheck: firmware.ValidModel(s.Model) && m.firmwareReleases != nil && !m.closing}
	if check := m.firmwareChecks[s.Model]; check != nil && check.model == s.Model {
		v.Checking = check.checking
		v.CheckError = check.checkError
		v.NoRelease = check.noRelease
		if check.checkedAt != nil {
			copy := *check.checkedAt
			v.CheckedAt = &copy
		}
		if check.latest != nil {
			copy := *check.latest
			v.Latest = &copy
			cmp, err := firmware.Compare(copy.Version, s.Firmware)
			v.Available = err == nil && cmp > 0
		}
	}
	switch {
	case !v.CanCheck:
		v.UnsupportedReason = "firmware releases unavailable for this device model"
	case !firmware.ValidVersion(s.Firmware):
		v.UnsupportedReason = "current device firmware version is not supported"
	case s.Transport == string(TransportBLE) && (s.OTA == nil || s.OTA.BLEBlock == 0 || !s.Paired):
		v.UnsupportedReason = "connect via USB serial cable to upgrade device firmware"
	case s.Transport == string(TransportBLE) && (s.OTA.State != "IDLE" && s.OTA.State != "FAILED" || v.Latest != nil && !bleTarget(v.Latest.Version)):
		v.UnsupportedReason = "Bluetooth upgrade requires an idle receiver and a BLE-compatible image"
	case s.OTA == nil:
		v.UnsupportedReason = "device requires a base firmware with serial OTA support"
	case m.pendingBoot(s.DeviceID) != nil:
		v.UnsupportedReason = "waiting for boot verification"
	case s.State != "online" || m.upgradeActive(s.DeviceID):
		v.UnsupportedReason = "device is offline or busy"
	case v.Latest != nil && v.Latest.Size > s.OTA.MaxImageSize:
		v.UnsupportedReason = "published firmware exceeds device capacity"
	}
	c := m.byID[s.DeviceID]
	v.CanUpgrade = v.Available && v.UnsupportedReason == "" && !v.Checking && v.CheckError == "" && c != nil && !c.jobPending
	return v
}

func (m *Manager) observedDevice(id string) (Status, error) {
	if c := m.byID[id]; c != nil {
		return c.status, nil
	}
	if r, ok := m.history[id]; ok {
		return r.status(), nil
	}
	return Status{}, ErrNotFound
}

func (m *Manager) FirmwareUpdate(id string) (FirmwareUpdateView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.observedDevice(id)
	if err != nil {
		return FirmwareUpdateView{}, err
	}
	return m.firmwareView(s), nil
}

func (m *Manager) CheckFirmware(ctx context.Context, id string) (FirmwareUpdateView, error) {
	m.mu.Lock()
	s, err := m.observedDevice(id)
	if err != nil {
		m.mu.Unlock()
		return FirmwareUpdateView{}, err
	}
	if m.closing || m.upgradeActive(id) {
		v := m.firmwareView(s)
		m.mu.Unlock()
		return v, ErrConflict
	}
	if !m.firmwareView(s).CanCheck {
		v := m.firmwareView(s)
		m.mu.Unlock()
		return v, ErrUnsupported
	}
	check := m.firmwareChecks[s.Model]
	if check != nil && check.checking {
		v := m.firmwareView(s)
		m.mu.Unlock()
		return v, ErrConflict
	}
	if m.firmwareChecks == nil {
		m.firmwareChecks = make(map[string]*firmwareCheck)
	}
	check = &firmwareCheck{model: s.Model, checking: true}
	m.firmwareChecks[s.Model] = check
	releases := m.firmwareReleases
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	latest, checkErr := releases.Latest(ctx, s.Model)
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	check.checking = false
	check.checkedAt = &now
	if errors.Is(checkErr, firmware.ErrNoRelease) {
		check.noRelease = true
		checkErr = nil
	} else if checkErr != nil {
		check.checkError = checkErr.Error()
	} else if latest.Model != s.Model || !firmware.ValidVersion(latest.Version) {
		checkErr = errors.New("invalid firmware release identity")
		check.checkError = checkErr.Error()
	} else {
		check.latest = &latest
	}
	// The view is based on current observations, not the device state at request start.
	if current, e := m.observedDevice(id); e == nil {
		s = current
	}
	return m.firmwareView(s), checkErr
}

func (m *Manager) UpgradeLatest(id, target string) (*UpgradeOperation, error) {
	return m.UpgradeWhen(id, target, nil)
}

func (m *Manager) UpgradeWhen(id, target string, allowed func() bool) (*UpgradeOperation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.byID[id]
	if c == nil {
		return nil, ErrOffline
	}
	if m.closing || m.pendingBoot(id) != nil || c.ctx.Err() != nil || m.paused[c.port] != nil || c.jobPending || m.upgradeActive(id) {
		return nil, ErrConflict
	}
	v := m.firmwareView(c.status)
	if c.status.OTA == nil || m.firmwareReleases == nil || c.transportKind() == TransportBLE && (!c.bleUpgradeAllowed() || !bleTarget(target)) {
		return nil, ErrUnsupported
	}
	if !v.CanUpgrade || v.Latest == nil || target != v.Latest.Version {
		return nil, fmt.Errorf("%w: check the latest firmware release first", ErrConflict)
	}
	release := *v.Latest
	ctx, cancel := context.WithCancel(c.ctx)
	now := time.Now()
	task := &upgradeTask{ble: c.transportKind() == TransportBLE, ctx: ctx, cancel: cancel, operation: UpgradeOperation{TargetVersion: release.Version, Phase: "checking_release", Size: release.Size, StartedAt: now, UpdatedAt: now}}
	if m.upgrades == nil {
		m.upgrades = make(map[string]*upgradeTask)
	}
	m.upgrades[id] = task
	c.jobPending = true
	m.downloads.Add(1)
	go c.downloadUpgrade(task, release, m.firmwareReleases, allowed)
	m.logger.Info("device online firmware upgrade requested", "device_id", id, "target_version", target)
	copy := task.operation
	return &copy, nil
}

// Network preparation runs separately, so the device worker keeps heartbeat and
// session sync alive until the verified image is queued for exclusive transfer.
func (c *connection) downloadUpgrade(task *upgradeTask, release firmware.Release, releases firmware.Releases, allowed func() bool) {
	defer c.mgr.downloads.Done()
	queued := false
	defer func() {
		if !queued {
			task.cancel()
		}
	}()
	fail := func(err error) {
		phase := "failed"
		if task.ctx.Err() != nil {
			err = task.ctx.Err()
			phase = "cancelled"
		}
		c.mgr.mu.Lock()
		received := task.operation.Received
		c.mgr.mu.Unlock()
		c.upgradeProgress(task, phase, received, err)
		c.mgr.mu.Lock()
		if errors.Is(err, ErrConflict) {
			if check := c.mgr.firmwareChecks[release.Model]; check != nil {
				check.latest = nil
				check.checkError = err.Error()
			}
		}
		if c.mgr.byID[c.status.DeviceID] == c {
			c.jobPending = false
		}
		c.mgr.mu.Unlock()
	}
	ctx, cancel := context.WithTimeout(task.ctx, firmware.DownloadTimeout)
	defer cancel()
	latest, err := releases.Latest(ctx, release.Model)
	if err != nil {
		fail(err)
		return
	}
	if latest != release {
		fail(fmt.Errorf("%w: firmware release changed; check again", ErrConflict))
		return
	}
	c.upgradeProgress(task, "downloading", 0, nil)
	image, err := releases.Download(ctx, release, func(n int) { c.upgradeProgress(task, "downloading", n, nil) })
	if err != nil {
		fail(err)
		return
	}
	c.upgradeProgress(task, "verifying_download", len(image), nil)
	parsed, err := ParseFirmware(image)
	if err != nil {
		fail(err)
		return
	}
	if parsed.Version != release.Version || parsed.SHA256 != release.SHA256 || len(image) != release.Size {
		fail(errors.New("downloaded firmware identity or checksum mismatch"))
		return
	}
	if allowed != nil && !allowed() {
		c.mgr.mu.Lock()
		task.operation.Deferred = true
		c.mgr.mu.Unlock()
		fail(errors.New("automatic upgrade deferred: no longer idle or enabled"))
		return
	}
	m := c.mgr
	m.mu.Lock()
	if task.ctx.Err() != nil || m.closing || task.ble && !c.bleUpgradeAllowed() || m.byID[c.status.DeviceID] != c || m.paused[c.port] != nil || c.status.Model != release.Model || c.status.OTA == nil || len(image) > c.status.OTA.MaxImageSize || c.status.State != "online" {
		m.mu.Unlock()
		fail(ErrConflict)
		return
	}
	cmp, compareErr := firmware.Compare(release.Version, c.status.Firmware)
	if compareErr != nil || cmp <= 0 {
		m.mu.Unlock()
		fail(ErrConflict)
		return
	}
	select {
	case c.jobs <- job{kind: "upgrade", firmware: parsed, upgrade: task}:
		task.operation.Phase = "queued"
		task.operation.Received = 0
		task.operation.UpdatedAt = time.Now()
		queued = true
		m.mu.Unlock()
	default:
		m.mu.Unlock()
		fail(ErrConflict)
	}
}

// MaintenanceBusy includes BLE commits still waiting for a boot report.
func (m *Manager) MaintenanceBusy() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closing || m.activePair != nil {
		return true
	}
	for id := range m.upgrades {
		if m.upgradeActive(id) || m.pendingBoot(id) != nil {
			return true
		}
	}
	return false
}

func firmwareNotice(v FirmwareUpdateView) string {
	if cmp, err := firmware.Compare(v.CurrentVersion, "v3.3"); err != nil || cmp < 0 {
		return ""
	}
	if v.Available && v.CheckError == "" && v.Latest != nil && len(v.Latest.Version) < 16 {
		return v.Latest.Version
	}
	return "-"
}

// The connection worker serializes this optional hint with AT traffic.
func (c *connection) syncFirmwareNotice(previous string) string {
	v, err := c.mgr.FirmwareUpdate(c.status.DeviceID)
	if err != nil || v.Checking {
		return previous
	}
	value := firmwareNotice(v)
	if value != "" && value != previous {
		if _, err := c.send("AT+FWNOTICE=" + value); err != nil {
			return previous
		}
	}
	return value
}
