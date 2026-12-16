package device

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"agentmate/internal/service"
)

var (
	ErrPairMismatch = errors.New("incorrect 6-digit verification code")
	ErrPairExpired  = errors.New("pairing verification window expired")
	ErrPairLocked   = errors.New("pairing temporarily locked after repeated failures")
	ErrBLEDisabled  = errors.New("Bluetooth device connection is disabled")
)

type PairMismatchError struct {
	AttemptsRemaining int `json:"attempts_remaining"`
}

func (e PairMismatchError) Error() string {
	return fmt.Sprintf("%s (%d attempts remaining)", ErrPairMismatch.Error(), e.AttemptsRemaining)
}

func (e PairMismatchError) Unwrap() error { return ErrPairMismatch }

type PairingSessionView struct {
	BLEIdentifier     string `json:"ble_identifier"`
	DeviceID          string `json:"device_id"`
	Model             string `json:"model,omitempty"`
	Name              string `json:"name,omitempty"`
	RemainingSeconds  int    `json:"remaining_seconds"`
	AttemptsRemaining int    `json:"attempts_remaining"`
}

type BluetoothCandidate struct {
	BLEIdentifier     string     `json:"ble_identifier"`
	Name              string     `json:"name"`
	RSSI              int        `json:"rssi"`
	DeviceID          string     `json:"device_id,omitempty"`
	DeviceIDHint      string     `json:"device_id_hint,omitempty"`
	Model             string     `json:"model,omitempty"`
	Paired            bool       `json:"paired"`
	PairedElsewhere   bool       `json:"paired_elsewhere,omitempty"`
	AutoConnect       bool       `json:"auto_connect,omitempty"`
	State             string     `json:"state"`
	SuppressedByWired bool       `json:"suppressed_by_wired,omitempty"`
	LastSeenAt        *time.Time `json:"last_seen_at,omitempty"`
	Error             string     `json:"error,omitempty"`
}

type BluetoothSnapshot struct {
	Supported     bool                 `json:"supported"`
	Enabled       bool                 `json:"enabled"`
	AdapterState  string               `json:"adapter_state"`
	Scanning      bool                 `json:"scanning"`
	ActivePairing *PairingSessionView  `json:"active_pairing,omitempty"`
	Devices       []BluetoothCandidate `json:"devices"`
}

type blePairingSession struct {
	bleID        string
	deviceID     string
	model        string
	name         string
	pairID       string
	deviceYHex   string
	expiresAt    time.Time
	attemptsLeft int
	client       *atClient
	cancel       context.CancelFunc
}

func (m *Manager) ConfigureBluetooth(serverID, storePath string, enabled bool, central BLECentral) error {
	if serverID != "" && !validHex(serverID, 64) {
		return errors.New("invalid 64-char hex server_id for Bluetooth")
	}
	store, err := NewPairedStore(storePath)
	if err != nil {
		return err
	}
	if central == nil {
		central = unsupportedBLECentral{}
	}
	m.mu.Lock()
	if err := m.loadBoots(storePath); err != nil {
		m.mu.Unlock()
		return err
	}
	m.serverID = serverID
	m.paired = store
	m.bleEnabled = enabled
	m.ble = central
	m.mu.Unlock()
	return nil
}

func (m *Manager) SetBluetoothEnabled(ctx context.Context, enabled bool) error {
	m.mu.Lock()
	if !enabled {
		for id := range m.upgrades {
			if m.bleUpgradeActive(id) {
				m.mu.Unlock()
				return ErrConflict
			}
		}
	}
	m.bleEnabled = enabled
	var stopping []*connection
	var pairClient *atClient
	if !enabled {
		m.bleScanUntil = time.Time{}
		if m.activePair != nil {
			pairClient = m.activePair.client
			if m.activePair.cancel != nil {
				m.activePair.cancel()
			}
			m.activePair = nil
		}
		for _, c := range m.byBLE {
			c.cancel()
			go c.interrupt()
			stopping = append(stopping, c)
		}
	}
	central := m.ble
	m.mu.Unlock()

	if !enabled {
		if pairClient != nil {
			_ = pairClient.close()
		}
		if central != nil && central.Supported() {
			m.bleScanMu.Lock()
			_ = central.SetScan(false)
			m.bleScanMu.Unlock()
		}
		for _, c := range stopping {
			select {
			case <-c.done:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	} else {
		m.wakeScan()
	}
	m.logger.Info("Bluetooth setting changed", "enabled", enabled)
	return nil
}

func (m *Manager) SetBluetoothScan(active bool, duration time.Duration) error {
	m.bleScanMu.Lock()
	defer m.bleScanMu.Unlock()
	m.mu.Lock()
	central := m.ble
	enabled := m.bleEnabled
	if central == nil || !central.Supported() {
		m.mu.Unlock()
		return ErrUnsupported
	}
	if !enabled {
		m.mu.Unlock()
		return ErrBLEDisabled
	}
	m.mu.Unlock()
	if err := central.SetScan(active); err != nil {
		return err
	}
	m.mu.Lock()
	if active && m.bleEnabled {
		if duration <= 0 || duration > 2*time.Minute {
			duration = 30 * time.Second
		}
		m.bleScanUntil = time.Now().Add(duration)
	} else {
		m.bleScanUntil = time.Time{}
	}
	m.mu.Unlock()
	if active {
		m.wakeScan()
	}
	return nil
}

func (m *Manager) Bluetooth() BluetoothSnapshot {
	m.mu.Lock()
	central := m.ble
	enabled := m.bleEnabled
	scanUntil := m.bleScanUntil
	var pairView *PairingSessionView
	if m.activePair != nil {
		rem := int(time.Until(m.activePair.expiresAt).Seconds())
		if rem > 0 {
			pairView = &PairingSessionView{
				BLEIdentifier:     m.activePair.bleID,
				DeviceID:          m.activePair.deviceID,
				Model:             m.activePair.model,
				Name:              m.activePair.name,
				RemainingSeconds:  rem,
				AttemptsRemaining: m.activePair.attemptsLeft,
			}
		}
	}
	store := m.paired
	m.mu.Unlock()

	snap := BluetoothSnapshot{
		Supported:     central != nil && central.Supported(),
		Enabled:       enabled,
		AdapterState:  "unsupported",
		Scanning:      enabled && time.Now().Before(scanUntil),
		ActivePairing: pairView,
		Devices:       []BluetoothCandidate{},
	}
	if central != nil {
		snap.AdapterState = central.AdapterState()
	}
	var ads []BLEAdvertisement
	if central != nil && central.Supported() {
		ads = central.Discoveries()
	}
	var pairedList []PairedDevice
	if store != nil {
		pairedList = store.List()
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	byBLEID := make(map[string]*BluetoothCandidate)
	for _, rec := range pairedList {
		if rec.LTKHex == "" {
			continue
		}
		bleKey := strings.ToLower(rec.BLEIdentifier)
		state := "offline"
		suppressed := false
		errText := ""
		if active := m.byID[rec.DeviceID]; active != nil {
			if active.transportKind() == TransportSerial {
				state = "standby_wired"
				suppressed = true
			} else {
				state = active.status.State
				errText = active.status.Error
			}
		} else if m.blePaused[rec.DeviceID] {
			state = "released"
		} else if bleKey != "" {
			if worker := m.byBLE[rec.BLEIdentifier]; worker != nil {
				state = worker.status.State
				errText = worker.status.Error
			}
		}
		var seen *time.Time
		if !rec.LastSeenAt.IsZero() {
			ts := rec.LastSeenAt
			seen = &ts
		}
		cand := &BluetoothCandidate{
			BLEIdentifier:     rec.BLEIdentifier,
			Name:              rec.Name,
			DeviceID:          rec.DeviceID,
			DeviceIDHint:      rec.DeviceID[20:],
			Model:             rec.Model,
			Paired:            true,
			AutoConnect:       rec.AutoConnect,
			State:             state,
			SuppressedByWired: suppressed,
			LastSeenAt:        seen,
			Error:             errText,
		}
		if cand.Name == "" {
			cand.Name = "AGM-C3-" + rec.DeviceID[28:]
		}
		if bleKey != "" {
			byBLEID[bleKey] = cand
		} else {
			byBLEID["dev:"+rec.DeviceID] = cand
		}
	}

	for _, ad := range ads {
		if ad.Identifier == "" {
			continue
		}
		key := strings.ToLower(ad.Identifier)
		ts := ad.LastSeenAt
		if cand, exists := byBLEID[key]; exists {
			cand.BLEIdentifier = ad.Identifier
			if ad.Name != "" {
				cand.Name = ad.Name
			}
			cand.RSSI = ad.RSSI
			if !ts.IsZero() {
				cand.LastSeenAt = &ts
			}
			continue
		}
		// Match against a paired record without BLEIdentifier if hint matches uniquely.
		var matchedByHint *BluetoothCandidate
		if len(ad.DeviceIDHint) == 12 {
			for k, c := range byBLEID {
				if strings.HasPrefix(k, "dev:") && strings.HasSuffix(c.DeviceID, ad.DeviceIDHint) {
					matchedByHint = c
					delete(byBLEID, k)
					break
				}
			}
		}
		if matchedByHint != nil {
			matchedByHint.BLEIdentifier = ad.Identifier
			if ad.Name != "" {
				matchedByHint.Name = ad.Name
			}
			matchedByHint.RSSI = ad.RSSI
			if !ts.IsZero() {
				matchedByHint.LastSeenAt = &ts
			}
			byBLEID[key] = matchedByHint
			continue
		}

		state := "discovered"
		suppressed := false
		if ad.FactoryMode {
			state = "factory"
		} else if pairView != nil && strings.EqualFold(pairView.BLEIdentifier, ad.Identifier) {
			state = "pairing"
		} else if len(ad.DeviceIDHint) == 12 && m.wiredHintOnlineLocked(ad.DeviceIDHint) != "" {
			suppressed = true
		}
		name := ad.Name
		if name == "" {
			name = ad.Identifier
		}
		var seen *time.Time
		if !ts.IsZero() {
			seen = &ts
		}
		byBLEID[key] = &BluetoothCandidate{
			BLEIdentifier:     ad.Identifier,
			Name:              name,
			RSSI:              ad.RSSI,
			DeviceIDHint:      ad.DeviceIDHint,
			Paired:            false,
			PairedElsewhere:   ad.PairedFlag,
			State:             state,
			SuppressedByWired: suppressed,
			LastSeenAt:        seen,
		}
	}

	for _, c := range byBLEID {
		snap.Devices = append(snap.Devices, *c)
	}
	sort.Slice(snap.Devices, func(i, j int) bool {
		if snap.Devices[i].Paired != snap.Devices[j].Paired {
			return snap.Devices[i].Paired
		}
		return snap.Devices[i].Name < snap.Devices[j].Name
	})
	return snap
}

func (m *Manager) wiredHintOnlineLocked(hint12 string) string {
	for id, c := range m.byID {
		if c != nil && c.transportKind() == TransportSerial && strings.HasSuffix(id, hint12) {
			return id
		}
	}
	return ""
}

func parsePairBegin(lines []string) (pairID string, remaining int, yHex string, err error) {
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "+PAIR:") {
		return "", 0, "", errors.New("missing PAIR response")
	}
	f := strings.Split(strings.TrimPrefix(lines[0], "+PAIR:"), ",")
	if len(f) != 3 || !validHex(f[0], 32) || !validHex(f[2], 66) {
		return "", 0, "", errors.New("invalid PAIR response fields")
	}
	rem, err := strconv.Atoi(f[1])
	if err != nil || rem <= 0 || rem > 600 {
		return "", 0, "", errors.New("invalid PAIR remaining seconds")
	}
	return f[0], rem, f[2], nil
}

func parsePairCommit(lines []string) (confirmDHex string, err error) {
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "+PAIRCOMMIT:") {
		return "", errors.New("missing PAIRCOMMIT response")
	}
	confirm := strings.TrimPrefix(lines[0], "+PAIRCOMMIT:")
	if !validHex(confirm, 64) {
		return "", errors.New("invalid PAIRCOMMIT confirmation")
	}
	return confirm, nil
}

func parseAuthInit(lines []string) (ephDHex, macDHex string, err error) {
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "+AUTHINIT:") {
		return "", "", errors.New("missing AUTHINIT response")
	}
	f := strings.Split(strings.TrimPrefix(lines[0], "+AUTHINIT:"), ",")
	if len(f) != 2 || !validHex(f[0], 66) || !validHex(f[1], 64) {
		return "", "", errors.New("invalid AUTHINIT response fields")
	}
	return f[0], f[1], nil
}

// StartBLEPairing opens a BLE connection to bleIdentifier and triggers the 6-digit screen PIN window.
func (m *Manager) StartBLEPairing(ctx context.Context, bleIdentifier string) (*PairingSessionView, error) {
	bleIdentifier = strings.TrimSpace(bleIdentifier)
	if bleIdentifier == "" {
		return nil, errors.New("ble_identifier is required")
	}
	m.mu.Lock()
	central := m.ble
	enabled := m.bleEnabled
	serverID := m.serverID
	if central == nil || !central.Supported() {
		m.mu.Unlock()
		return nil, ErrUnsupported
	}
	if !enabled {
		m.mu.Unlock()
		return nil, ErrBLEDisabled
	}
	if !validHex(serverID, 64) {
		m.mu.Unlock()
		return nil, errors.New("server identity unavailable for pairing")
	}
	if rec, ok := m.paired.FindByBLEIdentifier(bleIdentifier); ok && (m.bleUpgradeActive(rec.DeviceID) || m.pendingBoot(rec.DeviceID) != nil) {
		m.mu.Unlock()
		return nil, ErrConflict
	}
	// Cancel any existing background BLE worker or prior pairing attempt on this peripheral.
	var oldPair *blePairingSession
	if m.activePair != nil {
		oldPair = m.activePair
		m.activePair = nil
	}
	var existingBLE *connection
	for k, c := range m.byBLE {
		if strings.EqualFold(k, bleIdentifier) {
			existingBLE = c
			c.cancel()
			go c.interrupt()
		}
	}
	m.mu.Unlock()

	if oldPair != nil {
		if oldPair.cancel != nil {
			oldPair.cancel()
		}
		if oldPair.client != nil {
			_ = oldPair.client.close()
		}
	}
	if existingBLE != nil {
		select {
		case <-existingBLE.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	var advName string
	for _, ad := range central.Discoveries() {
		if strings.EqualFold(ad.Identifier, bleIdentifier) {
			advName = ad.Name
			break
		}
	}

	linkCtx, linkCancel := context.WithCancel(context.Background())
	connectDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			linkCancel()
		case <-connectDone:
		}
	}()
	link, err := central.Connect(linkCtx, bleIdentifier)
	close(connectDone)
	if err != nil {
		linkCancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("connect Bluetooth device: %w", err)
	}
	client := newBLEATClient(link, m.logger)
	h, _, err := client.handshakeWithNonce()
	if err != nil {
		_ = client.close()
		linkCancel()
		return nil, fmt.Errorf("Bluetooth device handshake: %w", err)
	}
	if h.Mode == "FACTORY" {
		_ = client.close()
		linkCancel()
		return nil, errors.New("switch device to NORMAL mode via USB before Bluetooth pairing")
	}

	lines, err := client.command("AT+PAIRBEGIN="+serverID, 5*time.Second)
	if err != nil {
		_ = client.close()
		linkCancel()
		var at atError
		if errors.As(err, &at) && at.Code == "PAIR_LOCKED" {
			return nil, ErrPairLocked
		}
		return nil, err
	}
	pairID, remaining, yHex, err := parsePairBegin(lines)
	if err != nil {
		_ = client.close()
		linkCancel()
		return nil, err
	}

	if advName == "" {
		advName = "AGM-C3-" + h.ID[28:]
	}
	expiresAt := time.Now().Add(time.Duration(remaining) * time.Second)
	sess := &blePairingSession{
		bleID:        bleIdentifier,
		deviceID:     h.ID,
		model:        h.Model,
		name:         advName,
		pairID:       pairID,
		deviceYHex:   yHex,
		expiresAt:    expiresAt,
		attemptsLeft: 3,
		client:       client,
		cancel:       linkCancel,
	}

	m.mu.Lock()
	if m.closing || !m.bleEnabled {
		m.mu.Unlock()
		_ = client.close()
		linkCancel()
		return nil, ErrBLEDisabled
	}
	if m.activePair != nil {
		prev := m.activePair
		if prev.cancel != nil {
			prev.cancel()
		}
		if prev.client != nil {
			go prev.client.close()
		}
	}
	m.activePair = sess
	m.mu.Unlock()

	// Automatically close the pairing GATT link once the 120s window expires.
	go func() {
		timer := time.NewTimer(time.Until(expiresAt) + time.Second)
		defer timer.Stop()
		select {
		case <-linkCtx.Done():
			return
		case <-timer.C:
			m.mu.Lock()
			if m.activePair == sess {
				m.activePair = nil
				m.mu.Unlock()
				_ = client.close()
				linkCancel()
				m.logger.Info("Bluetooth pairing window expired", "device_id", sess.deviceID)
				return
			}
			m.mu.Unlock()
		}
	}()

	m.logger.Info("Bluetooth pairing started", "device_id", h.ID, "model", h.Model, "expires_sec", remaining)
	return &PairingSessionView{
		BLEIdentifier:     bleIdentifier,
		DeviceID:          h.ID,
		Model:             h.Model,
		Name:              advName,
		RemainingSeconds:  remaining,
		AttemptsRemaining: 3,
	}, nil
}

// ConfirmBLEPairing completes SPAKE2 numeric verification with the user-supplied 6-digit PIN.
func (m *Manager) ConfirmBLEPairing(ctx context.Context, bleIdentifier, code string) (string, error) {
	_ = ctx
	bleIdentifier = strings.TrimSpace(bleIdentifier)
	code = strings.TrimSpace(code)
	if !ValidPinCode(code) {
		return "", errors.New("verification code must be 6 digits")
	}

	m.mu.Lock()
	sess := m.activePair
	serverID := m.serverID
	store := m.paired
	if sess == nil || (bleIdentifier != "" && !strings.EqualFold(sess.bleID, bleIdentifier)) {
		m.mu.Unlock()
		return "", ErrPairExpired
	}
	if time.Now().After(sess.expiresAt) {
		m.activePair = nil
		m.mu.Unlock()
		_ = sess.client.close()
		sess.cancel()
		return "", ErrPairExpired
	}
	m.mu.Unlock()

	spakeOut, err := ComputeSPAKE2Host(code, serverID, sess.deviceID, sess.pairID, sess.deviceYHex)
	if err != nil {
		return "", err
	}
	if store != nil {
		if err := store.StagePendingLTK(sess.deviceID, sess.bleID, sess.name, sess.model, spakeOut.LTKHex); err != nil {
			return "", fmt.Errorf("persist pending pairing record: %w", err)
		}
	}

	cmd := fmt.Sprintf("AT+PAIRCOMMIT=%s,%s,%s", sess.pairID, spakeOut.XHex, spakeOut.ConfirmH)
	lines, err := sess.client.command(cmd, 5*time.Second)
	if err != nil {
		var at atError
		if errors.As(err, &at) {
			if store != nil {
				_ = store.ClearPendingLTK(sess.deviceID)
			}
			switch at.Code {
			case "PAIR_MISMATCH":
				m.mu.Lock()
				remaining := 0
				if m.activePair == sess {
					sess.attemptsLeft--
					remaining = sess.attemptsLeft
					if sess.attemptsLeft <= 0 {
						m.activePair = nil
					}
				}
				m.mu.Unlock()
				if remaining <= 0 {
					_ = sess.client.close()
					sess.cancel()
					return "", ErrPairLocked
				}
				return "", PairMismatchError{AttemptsRemaining: remaining}
			case "PAIR_LOCKED":
				m.closePairSession(sess)
				return "", ErrPairLocked
			case "PAIR_EXPIRED", "BAD_STATE":
				m.closePairSession(sess)
				return "", ErrPairExpired
			}
		}
		// Transport drop after PAIRCOMMIT: keep PendingLTK staged for crash/drop recovery!
		m.closePairSession(sess)
		return "", fmt.Errorf("pairing commit failed: %w", err)
	}

	confirmD, err := parsePairCommit(lines)
	if err != nil || !spakeOut.VerifyDeviceConfirm(confirmD) {
		if store != nil {
			_ = store.ClearPendingLTK(sess.deviceID)
		}
		m.closePairSession(sess)
		return "", ErrAuthFailed
	}

	if store != nil {
		if err := store.CommitPairing(sess.deviceID, sess.bleID, sess.name, sess.model, spakeOut.LTKHex, time.Now()); err != nil {
			m.closePairSession(sess)
			return "", fmt.Errorf("save paired device: %w", err)
		}
	}
	m.mu.Lock()
	delete(m.blePaused, sess.deviceID)
	delete(m.bleAttempts, sess.bleID)
	delete(m.bleNextAttempt, sess.bleID)
	if _, exists := m.history[sess.deviceID]; !exists {
		m.history[sess.deviceID] = deviceRecord{
			DeviceID: sess.deviceID,
			Model:    sess.model,
			State:    "offline",
		}
	}
	m.mu.Unlock()

	m.closePairSession(sess)
	m.logger.Info("Bluetooth device paired", "device_id", sess.deviceID, "model", sess.model)
	m.wakeScan()
	return sess.deviceID, nil
}

func (m *Manager) CancelBLEPairing() {
	m.mu.Lock()
	sess := m.activePair
	m.activePair = nil
	m.mu.Unlock()
	if sess != nil {
		if sess.cancel != nil {
			sess.cancel()
		}
		if sess.client != nil {
			_ = sess.client.close()
		}
	}
}

func (m *Manager) closePairSession(sess *blePairingSession) {
	m.mu.Lock()
	if m.activePair == sess {
		m.activePair = nil
	}
	m.mu.Unlock()
	if sess != nil {
		if sess.cancel != nil {
			sess.cancel()
		}
		if sess.client != nil {
			_ = sess.client.close()
		}
	}
}

func (m *Manager) Unpair(ctx context.Context, deviceID string) error {
	if !validHex(deviceID, 32) {
		return ErrNotFound
	}
	m.mu.Lock()
	if m.bleUpgradeActive(deviceID) || m.pendingBoot(deviceID) != nil {
		m.mu.Unlock()
		return ErrConflict
	}
	store := m.paired
	delete(m.blePaused, deviceID)
	var bleConn *connection
	if c := m.byID[deviceID]; c != nil && c.transportKind() == TransportBLE {
		bleConn = c
		c.cancel()
		go c.interrupt()
	}
	for _, c := range m.byBLE {
		if c.status.DeviceID == deviceID && c != bleConn {
			c.cancel()
			go c.interrupt()
		}
	}
	m.mu.Unlock()

	removed := false
	if store != nil {
		var err error
		removed, err = store.Remove(deviceID)
		if err != nil {
			return err
		}
	}
	if bleConn != nil {
		select {
		case <-bleConn.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if !removed && bleConn == nil {
		return ErrNotFound
	}
	m.logger.Info("Bluetooth device unpaired", "device_id", deviceID)
	return nil
}

func (m *Manager) wakeScan() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Manager) scanBLE(ctx context.Context) {
	m.mu.Lock()
	central := m.ble
	enabled := m.bleEnabled
	store := m.paired
	pairingBLEID := ""
	if m.activePair != nil {
		pairingBLEID = m.activePair.bleID
	}
	m.mu.Unlock()

	if !enabled || central == nil || !central.Supported() || store == nil {
		return
	}

	pairedDevices := store.List()
	ads := central.Discoveries()

	// Determine which paired devices need wireless reconnection right now.
	type candidateTarget struct {
		rec   PairedDevice
		bleID string
		name  string
		rssi  int
	}
	var targets []candidateTarget
	needPassiveDiscovery := false

	m.mu.Lock()
	for _, rec := range pairedDevices {
		if rec.LTKHex == "" && rec.PendingLTKHex == "" {
			continue
		}
		if !rec.AutoConnect && rec.PendingLTKHex == "" {
			continue
		}
		if m.blePaused[rec.DeviceID] {
			continue
		}
		// Wired-First Pre-Connection Suppression: never initiate BLE when Serial is active!
		if active := m.byID[rec.DeviceID]; active != nil {
			continue
		}
		bleID := rec.BLEIdentifier
		advName := rec.Name
		rssi := 0
		foundAd := false
		for _, ad := range ads {
			if (bleID != "" && strings.EqualFold(ad.Identifier, bleID)) ||
				(bleID == "" && len(ad.DeviceIDHint) == 12 && strings.HasSuffix(rec.DeviceID, ad.DeviceIDHint)) {
				bleID = ad.Identifier
				if ad.Name != "" {
					advName = ad.Name
				}
				rssi = ad.RSSI
				foundAd = true
				break
			}
		}
		if bleID == "" {
			needPassiveDiscovery = true
			continue
		}
		if !foundAd {
			// Keep discovery active while trying the saved endpoint directly.
			needPassiveDiscovery = true
		}
		if pairingBLEID != "" && strings.EqualFold(pairingBLEID, bleID) {
			continue
		}
		if m.byBLE[bleID] != nil {
			continue
		}
		if len(m.byBLE) >= 8 {
			break
		}
		if time.Now().Before(m.bleNextAttempt[bleID]) {
			continue
		}
		targets = append(targets, candidateTarget{rec: rec, bleID: bleID, name: advName, rssi: rssi})
	}
	m.mu.Unlock()

	// A manual scan or disable request may have arrived during discovery.
	m.bleScanMu.Lock()
	m.mu.Lock()
	scan := m.bleEnabled && (time.Now().Before(m.bleScanUntil) || needPassiveDiscovery)
	m.mu.Unlock()
	_ = central.SetScan(scan)
	m.bleScanMu.Unlock()

	for _, t := range targets {
		m.mu.Lock()
		if ctx.Err() != nil || !m.bleEnabled {
			m.mu.Unlock()
			return
		}
		if m.byID[t.rec.DeviceID] != nil || m.byBLE[t.bleID] != nil || m.blePaused[t.rec.DeviceID] {
			m.mu.Unlock()
			continue
		}
		if m.activePair != nil && strings.EqualFold(m.activePair.bleID, t.bleID) {
			m.mu.Unlock()
			continue
		}
		var rssiPtr *int
		if t.rssi != 0 {
			v := t.rssi
			rssiPtr = &v
		}
		c := &connection{
			mgr:          m,
			transport:    TransportBLE,
			bleID:        t.bleID,
			bleName:      t.name,
			jobs:         make(chan job, 8),
			changes:      make(chan service.Change, 128),
			desired:      map[string]projected{},
			everSelected: map[string]bool{},
			status: Status{
				DeviceID:      t.rec.DeviceID,
				Transport:     string(TransportBLE),
				BLEIdentifier: t.bleID,
				RSSI:          rssiPtr,
				Paired:        true,
				State:         "probing",
			},
		}
		c.ctx, c.cancel = context.WithCancel(ctx)
		c.done = make(chan struct{})
		m.byBLE[t.bleID] = c
		m.logger.Debug("Bluetooth device probe started", "device_id", t.rec.DeviceID, "ble_id", t.bleID)
		go c.runBLE(c.ctx)
		m.mu.Unlock()
	}
}

func (c *connection) authenticateBLE(serverNonce, deviceID string, ltk []byte) error {
	c.mgr.mu.Lock()
	serverID := c.mgr.serverID
	c.mgr.mu.Unlock()
	if !validHex(serverID, 64) {
		return errors.New("missing server identity")
	}
	auth, err := NewAuthSession(serverNonce, serverID, deviceID, ltk)
	if err != nil {
		return err
	}
	lines, err := c.client.command("AT+AUTHINIT="+serverID+","+auth.EphHHex, 4*time.Second)
	if err != nil {
		return err
	}
	ephDHex, macDHex, err := parseAuthInit(lines)
	if err != nil {
		return err
	}
	keys, err := auth.Complete(ephDHex, macDHex)
	if err != nil {
		return err
	}
	if _, err := c.client.command("AT+AUTH="+keys.HostMAC, 4*time.Second); err != nil {
		return err
	}
	return c.client.enableEncryption(keys.H2DKey, keys.D2HKey)
}

func (c *connection) runBLE(ctx context.Context) {
	defer c.finish()
	if ctx.Err() != nil {
		return
	}
	c.mgr.mu.Lock()
	central := c.mgr.ble
	store := c.mgr.paired
	c.mgr.mu.Unlock()
	if central == nil || store == nil {
		return
	}
	link, err := central.Connect(ctx, c.bleID)
	if err != nil {
		c.mgr.logger.Debug("Bluetooth connect failed", "ble_id", c.bleID, "error", err)
		return
	}
	client := newBLEATClient(link, c.mgr.logger)
	c.clientMu.Lock()
	c.client = client
	stopping := c.stopping || ctx.Err() != nil
	c.clientMu.Unlock()
	if stopping {
		return
	}

	h, serverNonce, err := client.handshakeWithNonce()
	if err != nil {
		c.mgr.logger.Debug("Bluetooth handshake failed", "ble_id", c.bleID, "error", err)
		return
	}
	if h.Mode == "FACTORY" {
		c.setState("factory", "switch device to NORMAL mode via USB after factory testing")
		return
	}

	rec, ok := store.Get(h.ID)
	if !ok {
		c.mgr.logger.Warn("unpaired Bluetooth device rejected", "device_id", h.ID)
		return
	}

	authenticated := false
	if ltk, hasActive := rec.LTKBytes(); hasActive {
		if err := c.authenticateBLE(serverNonce, h.ID, ltk); err == nil {
			authenticated = true
		} else {
			c.mgr.logger.Debug("Bluetooth active key auth failed", "device_id", h.ID, "error", err)
		}
	}
	if !authenticated {
		if pending, hasPending := rec.PendingLTKBytes(); hasPending {
			if err := c.authenticateBLE(serverNonce, h.ID, pending); err == nil {
				_ = store.CommitPairing(h.ID, c.bleID, c.bleName, h.Model, rec.PendingLTKHex, time.Now())
				authenticated = true
			}
		}
	}
	if !authenticated {
		c.mgr.logger.Warn("Bluetooth authentication failed", "device_id", h.ID)
		return
	}
	store.UpdateBLEEndpoint(h.ID, c.bleID, c.bleName, time.Now())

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
	c.status.Transport = string(TransportBLE)
	c.status.BLEIdentifier = c.bleID
	c.status.Paired = true

	// Authoritative Wired-First Arbitration: if Serial is already active for h.ID, suppress BLE cleanly!
	if other := c.mgr.byID[h.ID]; other != nil && other != c {
		if other.transportKind() == TransportSerial {
			c.preempted = true
			wiredPort := other.port
			c.mgr.mu.Unlock()
			c.mgr.logger.Info("Bluetooth connection suppressed by active wired connection", "device_id", h.ID, "port", wiredPort)
			return
		}
		c.mgr.mu.Unlock()
		c.mgr.logger.Warn("duplicate Bluetooth device ID", "device_id", h.ID)
		c.setState("conflict", "duplicate device ID")
		return
	}
	if len(c.mgr.byID) >= 4 {
		c.mgr.mu.Unlock()
		c.setState("capacity_reached", "online device limit reached")
		return
	}
	c.mgr.byID[h.ID] = c
	c.remember()
	c.mgr.mu.Unlock()

	c.mgr.logger.Info("Bluetooth device discovered", "device_id", h.ID, "model", h.Model, "firmware", h.Firmware, "sessions", h.Sessions)

	if err := c.initialize(); err != nil {
		c.setState("degraded", err.Error())
		return
	}
	c.onlineSince = time.Now()
	c.mgr.mu.Lock()
	c.mgr.bleAttempts[c.bleID] = 0
	c.mgr.mu.Unlock()
	c.setState("online", "")
	c.serveLoop(ctx)
}
