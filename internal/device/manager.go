package device

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentmate/internal/adapter"
	"agentmate/internal/codexusage"
	"agentmate/internal/firmware"
	"agentmate/internal/model"
	"agentmate/internal/service"
)

type Status struct {
	FirmwareUpdate      *FirmwareUpdateView `json:"firmware_update,omitempty"`
	ClockTheme          string              `json:"clock_theme,omitempty"`
	ClockRGB            *ClockRGB           `json:"clock_rgb,omitempty"`
	OTA                 *OTAStatus          `json:"ota,omitempty"`
	Upgrade             *UpgradeOperation   `json:"upgrade,omitempty"`
	DeviceID            string              `json:"device_id"`
	Port                string              `json:"port"`
	Transport           string              `json:"transport,omitempty"`
	BLEIdentifier       string              `json:"ble_identifier,omitempty"`
	RSSI                *int                `json:"rssi,omitempty"`
	Paired              bool                `json:"paired,omitempty"`
	AlternateTransports []string            `json:"alternate_transports,omitempty"`
	Model               string              `json:"model,omitempty"`
	Firmware            string              `json:"firmware,omitempty"`
	State               string              `json:"state"`
	MaxSessions         int                 `json:"max_sessions,omitempty"`
	MaxUsageEntries     int                 `json:"max_usage_entries,omitempty"`
	LastHeartbeatAt     *time.Time          `json:"last_heartbeat_at,omitempty"`
	Error               string              `json:"error,omitempty"`
	Settings            map[string]int      `json:"settings,omitempty"`
}

// deviceRecord stores device identity and observations, never a serial path.
// A port belongs to a live connection or a temporary port pause.
type deviceRecord struct {
	ClockTheme      string
	ClockRGB        *ClockRGB
	OTA             *OTAStatus
	DeviceID        string
	Model           string
	Firmware        string
	State           string
	MaxSessions     int
	MaxUsageEntries int
	LastHeartbeatAt *time.Time
	Error           string
	Settings        map[string]int
}

func (r deviceRecord) status() Status {
	return Status{ClockTheme: r.ClockTheme, ClockRGB: cloneClockRGB(r.ClockRGB), OTA: r.OTA, DeviceID: r.DeviceID, Model: r.Model, Firmware: r.Firmware,
		State: r.State, MaxSessions: r.MaxSessions, MaxUsageEntries: r.MaxUsageEntries,
		LastHeartbeatAt: r.LastHeartbeatAt, Error: r.Error, Settings: cloneSettings(r.Settings)}
}

// remember is called with the manager lock held. Late workers cannot replace
// observations from a newer connection, even when the port has changed identity.
func (c *connection) remember() {
	m, s := c.mgr, c.status
	if s.DeviceID == "" || c.preempted {
		return
	}
	if other := m.byID[s.DeviceID]; other != nil && other != c {
		return
	}
	if c.transportKind() == TransportBLE {
		if other := m.byBLE[c.bleID]; other != nil && other != c {
			return
		}
	} else {
		if other := m.byPort[c.port]; other != nil && other != c {
			return
		}
	}
	m.history[s.DeviceID] = deviceRecord{ClockTheme: s.ClockTheme, ClockRGB: cloneClockRGB(s.ClockRGB), OTA: s.OTA, DeviceID: s.DeviceID, Model: s.Model, Firmware: s.Firmware,
		State: s.State, MaxSessions: s.MaxSessions, MaxUsageEntries: s.MaxUsageEntries,
		LastHeartbeatAt: s.LastHeartbeatAt, Error: s.Error, Settings: cloneSettings(s.Settings)}
}

type job struct {
	kind, setting string
	text          string
	firmware      *Firmware
	upgrade       *upgradeTask
	done          chan error
	guard         func() error
	value         int
}
type connection struct {
	batterySupported bool
	lastBattery      string
	lastBatterySync  time.Time
	mgr              *Manager
	transport        TransportKind
	port             string
	bleID            string
	bleName          string
	preempted        bool
	client           *atClient
	status           Status
	jobs             chan job
	changes          chan service.Change
	desired          map[string]projected
	everSelected     map[string]bool
	syncID           uint64
	lastUsage        string
	lastPing         time.Time
	lastTime         time.Time
	lastAudit        time.Time
	onlineSince      time.Time
	pingFailures     int
	jobPending       bool
	sourceGeneration string
	lastLocation     *time.Location
	lastOffset       int
	ctx              context.Context
	cancel           context.CancelFunc
	done             chan struct{}
	clientMu         sync.Mutex
	stopping         bool
	closeErr         error // Published when done closes.
	nextBootCheck    time.Time
	retryAfter       time.Time // Worker-owned quarantine after an ambiguous binary failure.
}

func (c *connection) transportKind() TransportKind {
	if c.transport == TransportBLE || c.bleID != "" || (c.client != nil && c.client.ble != nil) {
		return TransportBLE
	}
	return TransportSerial
}

type SessionSource interface {
	Snapshot() model.Status
	SubscribeChanges() <-chan service.Change
}

type usageSource interface {
	Snapshot() codexusage.Snapshot
}

type Manager struct {
	peripherals      peripheralSource
	mu               sync.Mutex
	firmwareReleases firmware.Releases
	firmwareChecks   map[string]*firmwareCheck
	downloads        sync.WaitGroup
	closing          bool
	upgrades         map[string]*upgradeTask
	bootPath         string
	logger           *slog.Logger
	sessions         SessionSource
	usage            usageSource
	epoch            string
	ports            []string
	byPort           map[string]*connection
	byID             map[string]*connection
	history          map[string]deviceRecord
	sessionKeys      map[string]string
	nextKey          uint64
	changes          <-chan service.Change
	cancelChanges    func()
	nextAttempt      map[string]time.Time
	attempts         map[string]int
	syncIDs          map[string]uint64
	usageIDs         map[string]uint64
	location         func() *time.Location
	paused           map[string]*portPause
	wake             chan struct{}
	discover         func([]string) ([]string, error)
	present          func([]string) ([]string, error)
	open             func(string, *slog.Logger) (*atClient, error)
	serverID         string
	paired           *PairedStore
	ble              BLECentral
	bleEnabled       bool
	bleScanMu        sync.Mutex // serialize adapter updates without blocking session state
	bleScanUntil     time.Time
	byBLE            map[string]*connection
	bleNextAttempt   map[string]time.Time
	bleAttempts      map[string]int
	blePaused        map[string]bool
	activePair       *blePairingSession
}

func New(sessions SessionSource, usage usageSource, logger *slog.Logger, ports []string) (*Manager, error) {
	epoch, err := randomHex(16)
	if err != nil {
		return nil, err
	}
	store, _ := NewPairedStore("")
	m := &Manager{logger: logger, sessions: sessions, usage: usage, epoch: epoch, ports: selectedPorts(ports), byPort: map[string]*connection{}, byID: map[string]*connection{}, history: map[string]deviceRecord{}, sessionKeys: map[string]string{}, nextAttempt: map[string]time.Time{}, attempts: map[string]int{}, syncIDs: map[string]uint64{}, usageIDs: map[string]uint64{}, location: newHostTimezone().location}
	m.paired = store
	m.ble = unsupportedBLECentral{}
	m.byBLE = make(map[string]*connection)
	m.bleNextAttempt = make(map[string]time.Time)
	m.bleAttempts = make(map[string]int)
	m.blePaused = make(map[string]bool)
	m.firmwareReleases = firmware.NewRepositoryClient()
	m.firmwareChecks = make(map[string]*firmwareCheck)
	m.upgrades = make(map[string]*upgradeTask)
	m.paused = make(map[string]*portPause)
	m.wake = make(chan struct{}, 1)
	m.discover, m.present, m.open = discoverPorts, presentPorts, openPort
	m.subscribe()
	return m, nil
}
func (m *Manager) subscribe() {
	if m.cancelChanges != nil {
		m.cancelChanges()
	}
	if source, ok := m.sessions.(interface {
		Subscribe() (<-chan service.Change, func())
	}); ok {
		m.changes, m.cancelChanges = source.Subscribe()
	} else {
		m.changes = m.sessions.SubscribeChanges()
	}
}
func (m *Manager) decoratePairingLocked(s Status) Status {
	if m.paired != nil {
		if rec, ok := m.paired.Get(s.DeviceID); ok && rec.LTKHex != "" {
			s.Paired = true
			if s.BLEIdentifier == "" && rec.BLEIdentifier != "" {
				s.BLEIdentifier = rec.BLEIdentifier
			}
			if s.Model == "" && rec.Model != "" {
				s.Model = rec.Model
			}
		}
	}
	if s.Port != "" && s.Transport == "" {
		s.Transport = string(TransportSerial)
	}
	if s.Transport == string(TransportSerial) && s.Paired {
		s.AlternateTransports = []string{"ble_standby"}
	}
	if s.Transport != string(TransportSerial) && m.blePaused[s.DeviceID] && m.byID[s.DeviceID] == nil {
		s.State = "released"
	}
	return s
}

func (m *Manager) List() []Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	items := make([]Status, 0, len(m.history)+len(m.byID))
	seen := make(map[string]bool, len(m.history)+len(m.byID))
	for id, record := range m.history {
		s := record.status()
		if c := m.byID[id]; c != nil {
			s = c.status
		}
		s.Settings = cloneSettings(s.Settings)
		s.ClockRGB = cloneClockRGB(s.ClockRGB)
		s = m.upgradeStatus(m.decoratePairingLocked(m.pausedStatus(s)))
		items = append(items, s)
		seen[id] = true
	}
	for id, c := range m.byID {
		if !seen[id] {
			s := c.status
			s.Settings = cloneSettings(s.Settings)
			s.ClockRGB = cloneClockRGB(s.ClockRGB)
			s = m.upgradeStatus(m.decoratePairingLocked(m.pausedStatus(s)))
			items = append(items, s)
			seen[id] = true
		}
	}
	if m.paired != nil {
		for _, rec := range m.paired.List() {
			if rec.LTKHex == "" || seen[rec.DeviceID] {
				continue
			}
			s := Status{
				DeviceID:      rec.DeviceID,
				Model:         rec.Model,
				BLEIdentifier: rec.BLEIdentifier,
				Paired:        true,
				State:         "offline",
			}
			s = m.upgradeStatus(m.decoratePairingLocked(m.pausedStatus(s)))
			items = append(items, s)
			seen[rec.DeviceID] = true
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].DeviceID < items[j].DeviceID })
	return items
}
func cloneSettings(in map[string]int) map[string]int {
	if in == nil {
		return nil
	}
	out := make(map[string]int, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

var ErrOffline = errors.New("device offline")
var ErrConflict = errors.New("device not ready")

func (m *Manager) Queue(id string, j job) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.byID[id]
	if c == nil {
		return ErrOffline
	}
	if (c.transportKind() == TransportSerial && m.paused[c.port] != nil) || (c.transportKind() == TransportBLE && m.blePaused[id]) || m.upgradeActive(id) {
		return ErrConflict
	}
	if c.jobPending {
		return ErrConflict
	}
	if c.status.State != "online" {
		return ErrConflict
	}
	if j.kind == "clock_theme" && c.status.ClockTheme == "" {
		return ErrUnsupported
	}
	if (j.kind == "clock_rgb" || (j.kind == "clock_theme" && j.text == "CUSTOM")) && c.status.ClockRGB == nil {
		return ErrUnsupported
	}
	select {
	case c.jobs <- j:
		c.jobPending = true
		return nil
	default:
		return ErrConflict
	}
}
func (m *Manager) Set(id, setting string, value int) error {
	if !validSettingValue(setting, value) {
		return errors.New("invalid device setting value")
	}
	return m.Queue(id, job{kind: "settings", setting: setting, value: value})
}

func validSettingValue(setting string, value int) bool {
	switch setting {
	case "tft_brightness", "led_brightness":
		return value >= 0 && value <= 100
	case "rotation":
		return value == 0 || value == 90 || value == 180 || value == 270
	default:
		return false
	}
}

// ShowInfo temporarily displays the device information screen; zero closes it.
func (m *Manager) ShowInfo(id string, seconds int) error {
	if seconds < 0 || seconds > 60 {
		return errors.New("invalid information display duration")
	}
	return m.Queue(id, job{kind: "show_info", value: seconds})
}

func (m *Manager) Run(ctx context.Context) {
	defer func() {
		if m.cancelChanges != nil {
			m.cancelChanges()
		}
	}()
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	m.scan(ctx)
	for {
		select {
		case <-ctx.Done():
			m.CancelBLEPairing()
			m.mu.Lock()
			m.closing = true
			connections := make([]*connection, 0, len(m.byPort)+len(m.byBLE))
			for _, c := range m.byPort {
				connections = append(connections, c)
			}
			for _, c := range m.byBLE {
				connections = append(connections, c)
			}
			central := m.ble
			m.mu.Unlock()
			for _, c := range connections {
				go c.interrupt()
			}
			for _, c := range connections {
				<-c.done
			}
			if central != nil {
				_ = central.Close()
			}
			m.downloads.Wait()
			return
		case <-ticker.C:
			m.scan(ctx)
		case <-m.wake:
			m.scan(ctx)
		case change, ok := <-m.changes:
			if !ok {
				m.subscribe()
				continue
			}
			m.mu.Lock()
			for _, c := range m.byPort {
				select {
				case c.changes <- change:
				default:
				}
			}
			for _, c := range m.byBLE {
				select {
				case c.changes <- change:
				default:
				}
			}
			m.mu.Unlock()
		}
	}
}
func (m *Manager) scan(ctx context.Context) {
	defer m.scanBLE(ctx)
	m.expireBoots()
	present, presenceKnown := m.refreshPortPresence()
	m.mu.Lock()
	selected := append([]string{}, m.ports...)
	m.mu.Unlock()
	// Empty selection must never fall through to automatic USB discovery.
	if len(selected) == 0 || !presenceKnown {
		return
	}
	ports, err := m.discover(selected)
	if err != nil {
		m.logger.Warn("serial enumeration failed", "error", err)
		return
	}
	if len(ports) > 0 {
		m.logger.Debug("serial scan", "ports", len(ports))
	}
	for _, port := range ports {
		if presenceKnown && !containsPort(present, port) {
			continue
		}
		m.mu.Lock()
		// Selection may have changed while enumeration was in progress.
		if !containsPort(m.ports, port) {
			m.mu.Unlock()
			continue
		}
		if p := m.paused[port]; p != nil && p.deselected && p.finished() && p.error() == nil {
			// retryAfter is worker-owned and safe to read only after done closes.
			if p.worker != nil && m.nextAttempt[port].Before(p.worker.retryAfter) {
				m.nextAttempt[port] = p.worker.retryAfter
			}
			delete(m.paused, port)
		}
		_, busy := m.byPort[port]
		switch {
		case ctx.Err() != nil:
			m.mu.Unlock()
			return
		case m.paused[port] != nil:
			m.logger.Debug("serial probe skipped", "port", port, "reason", "released")
		case busy:
			m.logger.Debug("serial probe skipped", "port", port, "reason", "busy")
		case len(m.byPort) >= 8:
			m.logger.Debug("serial probe skipped", "port", port, "reason", "connection_capacity")
		case time.Now().Before(m.nextAttempt[port]):
			m.logger.Debug("serial probe skipped", "port", port, "reason", "backoff")
		default:
			m.logger.Info("device probe started", "port", port)
			c := &connection{mgr: m, port: port, jobs: make(chan job, 8), changes: make(chan service.Change, 128), desired: map[string]projected{}, everSelected: map[string]bool{}, status: Status{Port: port, State: "probing"}}
			c.ctx, c.cancel = context.WithCancel(ctx)
			c.done = make(chan struct{})
			m.byPort[port] = c
			go c.run(c.ctx)
		}
		m.mu.Unlock()
	}
}
func (m *Manager) sessionKey(identity string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if key := m.sessionKeys[identity]; key != "" {
		return key
	}
	m.nextKey++
	key := "s" + strconv.FormatUint(m.nextKey, 36)
	m.sessionKeys[identity] = key
	return key
}
func (c *connection) setState(state, problem string) {
	if c.ctx != nil && c.ctx.Err() != nil {
		return
	}
	m := c.mgr
	m.mu.Lock()
	if c.preempted {
		m.mu.Unlock()
		return
	}
	previous := c.status.State
	c.status.State = state
	c.status.Error = problem
	c.remember()
	deviceID, port, bleID := c.status.DeviceID, c.port, c.bleID
	m.mu.Unlock()
	if previous == state && problem == "" {
		return
	}
	var attrs []any
	if port != "" {
		attrs = append(attrs, "port", port)
	} else if bleID != "" {
		attrs = append(attrs, "ble_id", bleID)
	}
	attrs = append(attrs, "from", previous, "to", state)
	if deviceID != "" {
		attrs = append([]any{"device_id", deviceID}, attrs...)
	}
	if problem != "" {
		attrs = append(attrs, "detail", problem)
	}
	switch state {
	case "degraded":
		m.logger.Warn("device state changed", attrs...)
	default:
		m.logger.Info("device state changed", attrs...)
	}
}
func (c *connection) run(ctx context.Context) {
	defer c.finish()
	if ctx.Err() != nil {
		return
	}
	client, err := c.mgr.open(c.port, c.mgr.logger)
	if err != nil {
		c.mgr.logger.Debug("serial probe failed", "port", c.port, "error", err)
		return
	}
	c.clientMu.Lock()
	c.client = client
	stopping := c.stopping || ctx.Err() != nil
	c.clientMu.Unlock()
	if stopping {
		return
	}
	// Opening the serial port can reset the board. Discard ROM startup output.
	select {
	case <-ctx.Done():
		return
	case <-time.After(1500 * time.Millisecond):
	}
	if err := client.port.ResetInputBuffer(); err != nil {
		c.mgr.logger.Debug("serial input reset failed", "port", c.port, "error", err)
		return
	}
	h, err := client.probe()
	if err != nil {
		c.mgr.logger.Debug("device handshake failed", "port", c.port, "error", err)
		return
	}
	c.mgr.mu.Lock()
	if ctx.Err() != nil {
		c.mgr.mu.Unlock()
		return
	}
	c.status.DeviceID = h.ID
	c.status.Model = h.Model
	c.status.Firmware = h.Firmware
	c.status.MaxSessions = h.Sessions
	c.status.MaxUsageEntries = h.Usage
	c.status.Transport = string(TransportSerial)
	c.mgr.logger.Info("device discovered", "device_id", h.ID, "port", c.port, "model", h.Model, "firmware", h.Firmware, "sessions", h.Sessions)
	if c.mgr.bleUpgradeActive(h.ID) && (c.mgr.pendingBoot(h.ID) == nil || c.mgr.byID[h.ID] != nil) {
		c.mgr.mu.Unlock()
		return
	}
	var preemptedBLE *connection
	if other := c.mgr.byID[h.ID]; other != nil && other != c {
		if other.transportKind() == TransportBLE {
			other.preempted = true
			preemptedBLE = other
		} else {
			c.mgr.mu.Unlock()
			c.mgr.logger.Warn("duplicate device ID", "device_id", h.ID, "port", c.port)
			c.setState("conflict", "duplicate device ID")
			return
		}
	}
	if preemptedBLE == nil && len(c.mgr.byID) >= 4 {
		c.mgr.mu.Unlock()
		c.setState("capacity_reached", "online device limit reached")
		return
	}
	c.mgr.byID[h.ID] = c
	c.remember()
	c.mgr.mu.Unlock()
	if preemptedBLE != nil {
		c.mgr.logger.Info("wired connection preempting Bluetooth connection", "device_id", h.ID, "port", c.port)
		preemptedBLE.cancel()
		go preemptedBLE.interrupt()
	}
	for h.Mode == "FACTORY" {
		c.setState("factory", "switch device to NORMAL mode after factory testing")
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
		h, err = client.handshake()
		if err != nil || h.ID != c.status.DeviceID {
			return
		}
	}
	if err := c.initialize(); err != nil {
		c.setState("degraded", err.Error())
		return
	} else {
		c.onlineSince = time.Now()
		c.mgr.mu.Lock()
		c.mgr.attempts[c.port] = 0
		c.mgr.mu.Unlock()
		c.setState("online", "")
	}
	c.serveLoop(ctx)
}

func (c *connection) serveLoop(ctx context.Context) {
	c.verifyPendingBoot()
	var notice string
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-c.jobs:
			c.handleJob(j)
			c.mgr.mu.Lock()
			c.jobPending = false
			c.mgr.mu.Unlock()
			if c.status.State == "degraded" {
				return
			}
		case ch := <-c.changes:
			if c.status.State == "online" {
				if err := c.reconcile(); err != nil {
					c.setState("degraded", err.Error())
					return
				}
				if !ch.At.Before(c.onlineSince) {
					c.sendEvent(ch)
				}
			}
		case <-tick.C:
			c.verifyPendingBoot()
			if c.status.State == "online" {
				if err := c.reconcile(); err != nil {
					c.setState("degraded", err.Error())
					return
				}
				if time.Since(c.lastAudit) > time.Minute {
					if err := c.audit(); err != nil {
						c.setState("degraded", err.Error())
						return
					}
				}
				if err := c.refreshClock(); err != nil {
					c.setState("degraded", err.Error())
					return
				}
				if time.Since(c.lastPing) >= 10*time.Second {
					notice = c.syncFirmwareNotice(notice)
					if err := c.ping(); err != nil {
						c.pingFailures++
						c.mgr.logger.Debug("device heartbeat failed", "device_id", c.status.DeviceID, "failures", c.pingFailures, "error", err)
						if c.pingFailures >= 3 {
							c.setState("offline", err.Error())
							return
						}
					} else {
						c.pingFailures = 0
					}
				}
			}
		}
	}
}
func (c *connection) send(command string) ([]string, error) {
	return c.command(command, 2*time.Second)
}
func (c *connection) command(command string, timeout time.Duration) ([]string, error) {
	if c.ctx != nil && c.ctx.Err() != nil {
		return nil, ErrOffline
	}
	return c.client.command(command, timeout)
}
func (c *connection) handleJob(j job) {
	var result error
	defer func() {
		if j.done != nil {
			j.done <- result
			close(j.done)
		}
	}()
	if c.ctx != nil && c.ctx.Err() != nil {
		result = ErrOffline
		return
	}
	if j.guard != nil {
		if result = j.guard(); result != nil {
			return
		}
	}
	switch j.kind {
	case "upgrade":
		c.runUpgrade(j.firmware, j.upgrade)
	case "clock_theme", "clock_rgb":
		command := "CLOCKTHEME"
		if j.kind == "clock_rgb" {
			command = "CLOCKRGB"
		}
		c.mgr.logger.Debug("device clock color apply", "device_id", c.status.DeviceID, "setting", j.kind)
		_, result = c.send("AT+" + command + "=" + j.text)
		if result == nil {
			result = c.queryClockTheme()
		}
		if result == nil && j.kind == "clock_rgb" {
			result = c.queryClockRGB()
		}
		if result != nil {
			c.setState("online", result.Error())
		} else {
			c.setState("online", "")
		}
	case "show_info":
		_, err := c.send(fmt.Sprintf("AT+SHOWINFO=%d", j.value))
		result = err
		if err != nil {
			c.setState("online", err.Error())
		} else {
			c.setState("online", "")
		}
	case "settings":
		command := map[string]string{"tft_brightness": "TFTBRIGHT", "led_brightness": "LEDBRIGHT", "rotation": "TFTROTATE"}[j.setting]
		c.mgr.logger.Debug("device setting apply", "device_id", c.status.DeviceID, "setting", j.setting, "value", j.value)
		_, err := c.send(fmt.Sprintf("AT+%s=%d", command, j.value))
		result = err
		if err != nil {
			c.setState("online", err.Error())
			return
		}
		result = c.querySetting(j.setting, command)
		if err = result; err != nil {
			c.setState("online", err.Error())
		} else {
			c.setState("online", "")
		}
	}
}
func (c *connection) initialize() error {
	c.mgr.logger.Info("device initializing", "device_id", c.status.DeviceID)
	if err := c.syncTime(); err != nil {
		return err
	}
	if err := c.fullSync(); err != nil {
		return err
	}
	for setting, command := range map[string]string{"tft_brightness": "TFTBRIGHT", "led_brightness": "LEDBRIGHT", "rotation": "TFTROTATE"} {
		if err := c.querySetting(setting, command); err != nil {
			c.mgr.logger.Warn("device setting query failed", "device_id", c.status.DeviceID, "setting", setting, "error", err)
		}
	}
	for _, query := range []func() error{c.queryClockTheme, c.queryClockRGB, c.queryOTA, c.queryBattery} {
		if err := query(); err != nil && !optionalUnsupported(err) {
			c.mgr.logger.Warn("device capability query failed", "device_id", c.status.DeviceID, "error", err)
		}
	}
	if err := c.syncBattery(true); err != nil {
		return err
	}
	c.lastPing = time.Now()
	c.mgr.logger.Info("device ready", "device_id", c.status.DeviceID)
	return nil
}
func (c *connection) querySetting(setting, command string) error {
	lines, err := c.send("AT+" + command + "?")
	if err != nil {
		return err
	}
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "+"+command+":") {
		return errors.New("invalid setting response")
	}
	v, err := strconv.Atoi(strings.TrimPrefix(lines[0], "+"+command+":"))
	if err != nil {
		return err
	}
	if !validSettingValue(setting, v) {
		return errors.New("invalid setting response value")
	}
	c.mgr.mu.Lock()
	if c.status.Settings == nil {
		c.status.Settings = map[string]int{}
	}
	c.status.Settings[setting] = v
	c.remember()
	c.mgr.mu.Unlock()
	c.mgr.logger.Debug("device setting read", "device_id", c.status.DeviceID, "setting", setting, "value", v)
	return nil
}
func (c *connection) ping() error {
	c.lastPing = time.Now()
	nonce, err := randomHex(4)
	if err != nil {
		return err
	}
	lines, err := c.command("AT+PING="+nonce, 5*time.Second)
	if err != nil {
		return err
	}
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "+PONG:"+nonce+",") {
		return errors.New("invalid PONG response")
	}
	if _, err := strconv.ParseUint(strings.TrimPrefix(lines[0], "+PONG:"+nonce+","), 10, 64); err != nil {
		return err
	}
	now := time.Now()
	c.mgr.mu.Lock()
	c.status.LastHeartbeatAt = &now
	c.remember()
	c.mgr.mu.Unlock()
	return nil
}
func (c *connection) syncTime() error {
	for tries := 0; tries < 3; tries++ {
		start := time.Now()
		location := c.mgr.hostLocation()
		offset := utcOffsetMinutes(start, location)
		lines, err := c.send(fmt.Sprintf("AT+TIME=%d,%d", start.UnixMilli(), offset))
		end := time.Now()
		if err != nil {
			return err
		}
		if len(lines) != 1 || !strings.HasPrefix(lines[0], "+TIME:") {
			return errors.New("invalid TIME response")
		}
		f := strings.Split(strings.TrimPrefix(lines[0], "+TIME:"), ",")
		if len(f) != 3 {
			return errors.New("invalid TIME fields")
		}
		deviceMS, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil {
			return err
		}
		if _, err = strconv.ParseUint(f[1], 10, 64); err != nil {
			return err
		}
		deviceOffset, err := strconv.Atoi(f[2])
		if err != nil || deviceOffset != offset {
			return errors.New("invalid TIME offset")
		}
		mid := start.Add(end.Sub(start) / 2).UnixMilli()
		delta := deviceMS - mid
		if delta < 0 {
			delta = -delta
		}
		tolerance := int64(100)
		if c.client != nil {
			tolerance = c.client.clockToleranceMillis()
		}
		if delta <= tolerance {
			c.lastTime = end
			c.lastLocation, c.lastOffset = location, offset
			return nil
		}
	}
	return errors.New("device clock synchronization exceeded tolerance")
}
func (c *connection) refreshClock() error {
	location := c.mgr.hostLocation()
	if time.Since(c.lastTime) > 30*time.Minute || location != c.lastLocation || utcOffsetMinutes(time.Now(), location) != c.lastOffset {
		if err := c.syncTime(); err != nil {
			return err
		}
		return c.syncUsage(true, time.Time{})
	}
	return nil
}
func (c *connection) sendEvent(ch service.Change) {
	if ch.Kind != "permission_required" && ch.Kind != "completed" && ch.Kind != "failed" && ch.Kind != "cancelled" {
		c.mgr.logger.Debug("device event skipped", "device_id", c.status.DeviceID, "kind", ch.Kind, "reason", "not_alertable")
		return
	}
	identity := sessionIdentity(ch.SourceID, ch.Provider, ch.SessionID)
	a, known := adapter.Get(ch.Provider)
	if !known {
		c.mgr.logger.Debug("device event skipped", "device_id", c.status.DeviceID, "kind", ch.Kind, "reason", "unknown_provider")
		return
	}
	key := c.mgr.sessionKey(identity)
	if !c.everSelected[key] {
		c.mgr.logger.Debug("device event skipped", "device_id", c.status.DeviceID, "session_key", key, "kind", ch.Kind, "reason", "not_selected")
		return
	}
	id, err := randomHex(16)
	if err != nil {
		return
	}
	when := ch.At.Unix()
	if when <= 0 {
		when = time.Now().Unix()
	}
	command := fmt.Sprintf("AT+EVENT=%s,%s,%s,%s,%s,%d", c.mgr.epoch, id, key, a.Name(), ch.Kind, when)
	c.mgr.logger.Debug("device event send", "device_id", c.status.DeviceID, "session_key", key, "kind", ch.Kind, "provider", a.Name())
	_, err = c.send(command)
	if err != nil {
		if _, retryErr := c.send(command); retryErr != nil {
			c.mgr.logger.Warn("device alert failed", "device_id", c.status.DeviceID, "kind", ch.Kind, "error", retryErr)
		}
	}
}
func (c *connection) desiredSessions() map[string]projected {
	result := map[string]projected{}
	for _, s := range selected(c.mgr.sessions.Snapshot(), c.status.MaxSessions) {
		identity := sessionIdentity(sessionSource(s), s.Provider, s.SessionID)
		key := c.mgr.sessionKey(identity)
		p := projected{key: key, identity: identity, payload: sessionPayload(s), session: s}
		if old, ok := c.desired[key]; ok {
			p.revision = old.revision
			if p.payload != old.payload {
				p.revision++
			}
		} else {
			p.revision = 1
		}
		result[key] = p
	}
	return result
}
func sortedKeys(in map[string]projected) []string {
	out := make([]string, 0, len(in))
	for k := range in {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
func (c *connection) reconcile() error {
	if src, ok := c.mgr.sessions.(interface{ Generation() string }); ok {
		gen := src.Generation()
		if gen != c.sourceGeneration {
			c.sourceGeneration = gen
			c.everSelected = map[string]bool{}
			c.desired = map[string]projected{}
			return c.fullSync()
		}
	}
	if c.everSelected == nil {
		c.everSelected = map[string]bool{}
	}
	next := c.desiredSessions()
	deleted, upserted := 0, 0
	for _, key := range sortedKeys(c.desired) {
		if _, ok := next[key]; !ok {
			if _, err := c.send("AT+DELETE=" + c.mgr.epoch + "," + key); err != nil {
				return err
			}
			delete(c.desired, key)
			deleted++
		}
	}
	for _, key := range sortedKeys(next) {
		p := next[key]
		old, ok := c.desired[key]
		if ok && old.payload == p.payload {
			continue
		}
		if _, err := c.send(sessionCommand(c.mgr.epoch, p, time.Now())); err != nil {
			return err
		}
		c.desired[key] = p
		c.everSelected[key] = true
		upserted++
	}
	if deleted > 0 || upserted > 0 {
		c.mgr.logger.Debug("device reconcile", "device_id", c.status.DeviceID, "delete", deleted, "upsert", upserted)
	}
	if err := c.syncUsage(false, time.Time{}); err != nil {
		return err
	}
	return c.syncBattery(false)
}
func (c *connection) syncUsage(force bool, deadline time.Time) error {
	commands := usageCommandsInLocation(c.mgr.epoch, c.mgr.usage.Snapshot(), c.status.MaxUsageEntries, c.mgr.hostLocation())
	encoded, _ := json.Marshal(commands)
	fingerprint := string(encoded)
	if !force && fingerprint == c.lastUsage {
		return nil
	}
	if !deadline.IsZero() && time.Now().After(deadline) {
		return errors.New("device full sync timeout")
	}
	if len(commands) == 0 {
		if _, err := c.send("AT+USAGECLEAR=" + c.mgr.epoch + ",codex"); err != nil {
			return err
		}
	} else {
		c.mgr.mu.Lock()
		if c.mgr.usageIDs == nil {
			c.mgr.usageIDs = map[string]uint64{}
		}
		id := c.mgr.usageIDs[c.status.DeviceID] + 1
		if id != 0 {
			c.mgr.usageIDs[c.status.DeviceID] = id
		}
		c.mgr.mu.Unlock()
		if id == 0 {
			return errors.New("device usage sync identifier exhausted")
		}
		batch := fmt.Sprintf("%s,codex,%d", c.mgr.epoch, id)
		if _, err := c.send("AT+USAGEBEGIN=" + batch); err != nil {
			return err
		}
		for _, command := range commands {
			if !deadline.IsZero() && time.Now().After(deadline) {
				return errors.New("device full sync timeout")
			}
			if _, err := c.send(command); err != nil {
				return err
			}
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return errors.New("device full sync timeout")
		}
		if _, err := c.send("AT+USAGEEND=" + batch); err != nil {
			return err
		}
	}
	c.lastUsage = fingerprint
	c.mgr.logger.Debug("device usage sync", "device_id", c.status.DeviceID, "commands", len(commands), "force", force)
	return nil
}
func parseList(lines []string) (string, map[string]uint64, error) {
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "+LIST:") {
		return "", nil, errors.New("missing LIST response")
	}
	f := strings.Split(strings.TrimPrefix(lines[0], "+LIST:"), ",")
	if len(f) != 3 {
		return "", nil, errors.New("invalid LIST fields")
	}
	count, err := strconv.Atoi(f[1])
	if err != nil || count < 0 || count != len(lines)-1 {
		return "", nil, errors.New("invalid LIST count")
	}
	capacity, err := strconv.Atoi(f[2])
	if err != nil || capacity < 1 || capacity > 16 || count > capacity || (f[0] != "-" && !validHex(f[0], 32)) || (f[0] == "-" && count != 0) {
		return "", nil, errors.New("invalid LIST capacity")
	}
	items := map[string]uint64{}
	for _, line := range lines[1:] {
		if !strings.HasPrefix(line, "+ITEM:") {
			return "", nil, errors.New("invalid ITEM response")
		}
		v := strings.Split(strings.TrimPrefix(line, "+ITEM:"), ",")
		if len(v) != 2 {
			return "", nil, errors.New("invalid ITEM fields")
		}
		if !validShortKey(v[0], 8) {
			return "", nil, errors.New("invalid ITEM key")
		}
		rev, e := strconv.ParseUint(v[1], 10, 64)
		if e != nil || rev == 0 {
			return "", nil, errors.New("invalid ITEM revision")
		}
		if _, duplicate := items[v[0]]; duplicate {
			return "", nil, errors.New("duplicate ITEM key")
		}
		items[v[0]] = rev
	}
	return f[0], items, nil
}
func validShortKey(s string, max int) bool {
	if len(s) == 0 || len(s) > max {
		return false
	}
	for _, b := range []byte(s) {
		if b >= 'a' && b <= 'z' || b >= '0' && b <= '9' {
			continue
		}
		return false
	}
	return true
}
func (c *connection) fullSync() error {
	if c.everSelected == nil {
		c.everSelected = map[string]bool{}
	}
	deadline := time.Now().Add(30 * time.Second)
	checkDeadline := func() error {
		if time.Now().After(deadline) {
			return errors.New("device full sync timeout")
		}
		return nil
	}
	lines, err := c.send("AT+LIST?")
	if err != nil {
		return err
	}
	epoch, items, err := parseList(lines)
	if err != nil {
		return err
	}
	next := c.desiredSessions()
	if epoch == c.mgr.epoch {
		for key, p := range next {
			if oldRev, exists := items[key]; exists && oldRev >= p.revision {
				if oldRev == ^uint64(0) {
					return errors.New("device revision exhausted")
				}
				p.revision = oldRev + 1
				next[key] = p
			}
		}
		for key := range items {
			if err := checkDeadline(); err != nil {
				return err
			}
			if _, ok := next[key]; !ok {
				if _, err := c.send("AT+DELETE=" + c.mgr.epoch + "," + key); err != nil {
					return err
				}
			}
		}
	}
	c.mgr.mu.Lock()
	c.mgr.syncIDs[c.status.DeviceID]++
	c.syncID = c.mgr.syncIDs[c.status.DeviceID]
	c.mgr.mu.Unlock()
	if err := checkDeadline(); err != nil {
		return err
	}
	if _, err := c.send(fmt.Sprintf("AT+SYNCBEGIN=%s,%d", c.mgr.epoch, c.syncID)); err != nil {
		return err
	}
	for _, key := range sortedKeys(next) {
		if err := checkDeadline(); err != nil {
			return err
		}
		p := next[key]
		if _, err := c.send(sessionCommand(c.mgr.epoch, p, time.Now())); err != nil {
			return err
		}
	}
	if err := checkDeadline(); err != nil {
		return err
	}
	if _, err := c.send(fmt.Sprintf("AT+SYNCEND=%s,%d", c.mgr.epoch, c.syncID)); err != nil {
		return err
	}
	c.desired = next
	for key := range next {
		c.everSelected[key] = true
	}
	if err := c.audit(); err != nil {
		return err
	}
	if err := checkDeadline(); err != nil {
		return err
	}
	c.mgr.logger.Debug("device full sync", "device_id", c.status.DeviceID, "sync_id", c.syncID, "sessions", len(next))
	if err := c.syncUsage(true, deadline); err != nil {
		return err
	}
	return c.syncBattery(true)
}
func (c *connection) audit() error {
	c.lastAudit = time.Now()
	lines, err := c.send("AT+LIST?")
	if err != nil {
		return err
	}
	epoch, items, err := parseList(lines)
	if err != nil {
		return err
	}
	if epoch != c.mgr.epoch {
		return errors.New("device epoch mismatch")
	}
	for key := range items {
		if _, ok := c.desired[key]; !ok {
			if _, err := c.send("AT+DELETE=" + c.mgr.epoch + "," + key); err != nil {
				return err
			}
		}
	}
	for _, key := range sortedKeys(c.desired) {
		p := c.desired[key]
		if items[key] != p.revision {
			if current, exists := items[key]; exists && current >= p.revision {
				if current == ^uint64(0) {
					return errors.New("device revision exhausted")
				}
				p.revision = current + 1
				c.desired[key] = p
			}
			if _, err := c.send(sessionCommand(c.mgr.epoch, p, time.Now())); err != nil {
				return err
			}
		}
	}
	return nil
}

func sessionIdentity(source, provider, id string) string {
	if source == "" {
		return provider + ":" + id
	}
	return source + ":" + provider + ":" + id
}

// Execute queues a guarded operation and reports the actual serial result.
// The guard runs on the device worker immediately before any serial write.
func (m *Manager) Execute(id, kind, setting string, value int, guard func() error) (<-chan error, error) {
	if kind == "settings" && !validSettingValue(setting, value) || kind == "show_info" && (value < 0 || value > 60) || kind != "settings" && kind != "show_info" {
		return nil, errors.New("invalid device operation")
	}
	done := make(chan error, 1)
	if err := m.Queue(id, job{kind: kind, setting: setting, value: value, guard: guard, done: done}); err != nil {
		return nil, err
	}
	return done, nil
}

func sessionSource(s model.Session) string {
	if s.SourceEpoch != "" {
		return s.SourceID + ":" + s.SourceEpoch
	}
	return s.SourceID
}
