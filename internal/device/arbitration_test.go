package device

import (
	"context"
	"crypto/ecdh"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/service"
)

// simulatedBLEDevice implements a complete ESP32-C3 BLE GATT peripheral peer
// supporting SPAKE2 6-digit pairing, AUTHINIT/AUTH, AES-128-GCM session framing,
// and protocol-2 AT business commands.
type simulatedBLEDevice struct {
	mu           sync.Mutex
	deviceID     string
	bleID        string
	name         string
	pin          string
	pairedServer string
	ltk          []byte
	epoch        string
	attempts     int
	locked       bool
	connects     atomic.Int32
	activeLinks  atomic.Int32
}

type simulatedBLELink struct {
	dev          *simulatedBLEDevice
	closed       atomic.Bool
	notifyCh     chan []byte
	hostReasm    bleReassembler
	devCipher    *bleCipherState
	lastNonce    string
	authed       bool
	pendingAuthH []byte
	pendingMacH  []byte
	pendingH2D   []byte
	pendingD2H   []byte
	pairID       string
	pairServerID string
	pairVerify   func(xHex, confirmHHex string) (string, []byte, bool)
}

func (l *simulatedBLELink) MaxWriteLen() int { return 23 } // Exercise multi-chunk framing even at minimum MTU!

func (l *simulatedBLELink) Close() error {
	if l.closed.CompareAndSwap(false, true) {
		l.dev.activeLinks.Add(-1)
	}
	return nil
}

func (l *simulatedBLELink) ReadNotification(deadline time.Time) ([]byte, error) {
	if l.closed.Load() {
		return nil, io.EOF
	}
	wait := time.Until(deadline)
	if wait <= 0 {
		return nil, errors.New("BLE notification timeout")
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case chunk := <-l.notifyCh:
		return chunk, nil
	case <-timer.C:
		if l.closed.Load() {
			return nil, io.EOF
		}
		return nil, errors.New("BLE notification timeout")
	}
}

func (l *simulatedBLELink) WriteChunk(chunk []byte) error {
	if l.closed.Load() {
		return io.ErrClosedPipe
	}
	enc, frame, complete, err := l.hostReasm.feed(chunk)
	if err != nil || !complete {
		return err
	}
	plain, err := l.devCipher.openFrame(enc, frame)
	if err != nil {
		return err
	}
	cmd := strings.TrimSuffix(strings.TrimSuffix(string(plain), "\n"), "\r")
	reply, activateEnc := l.handleCommand(cmd, enc)
	outChunks, err := l.devCipher.packChunks([]byte(reply), l.MaxWriteLen())
	if err != nil {
		return err
	}
	for _, out := range outChunks {
		l.notifyCh <- out
	}
	if activateEnc {
		if err := l.devCipher.enable(l.pendingD2H, l.pendingH2D); err != nil {
			return err
		}
		l.authed = true
	}
	return nil
}

func (l *simulatedBLELink) handleCommand(command string, encrypted bool) (reply string, activateEncryption bool) {
	l.dev.mu.Lock()
	defer l.dev.mu.Unlock()

	switch {
	case strings.HasPrefix(command, "AT+HELLO=2,"):
		nonce := strings.TrimPrefix(command, "AT+HELLO=2,")
		l.lastNonce = nonce
		return "+HELLO:2,agentmate," + nonce + "," + l.dev.deviceID + ",AGM-C3,v3.1,8,4,NORMAL\r\nOK\r\n", false

	case strings.HasPrefix(command, "AT+PAIRBEGIN="):
		if l.dev.locked {
			return "+ERR:PAIR_LOCKED\r\nERROR\r\n", false
		}
		serverID := strings.TrimPrefix(command, "AT+PAIRBEGIN=")
		pairID, _ := randomHex(16)
		yScalar, _ := randomP256Scalar(rand.Reader)
		_ = initSPAKE2Points()
		curve := elliptic.P256()
		w, err := deriveSPAKE2Scalar(l.dev.pin, serverID, l.dev.deviceID, pairID)
		if err != nil {
			return "+ERR:INVALID_ARG\r\nERROR\r\n", false
		}
		yGx, yGy := curve.ScalarBaseMult(yScalar.Bytes())
		wNx, wNy := curve.ScalarMult(spake2Nx, spake2Ny, w.Bytes())
		Yx, Yy := curve.Add(yGx, yGy, wNx, wNy)
		yBytes := elliptic.MarshalCompressed(curve, Yx, Yy)
		yHex := hex.EncodeToString(yBytes)

		l.pairID = pairID
		l.pairServerID = serverID
		l.pairVerify = func(xHex, confirmHHex string) (string, []byte, bool) {
			xBytes, e1 := hex.DecodeString(xHex)
			cGot, e2 := hex.DecodeString(confirmHHex)
			if e1 != nil || e2 != nil {
				return "", nil, false
			}
			Xx, Xy := elliptic.UnmarshalCompressed(curve, xBytes)
			if Xx == nil {
				return "", nil, false
			}
			negW := new(big.Int).Sub(curve.Params().N, w)
			nwMx, nwMy := curve.ScalarMult(spake2Mx, spake2My, negW.Bytes())
			bx, by := curve.Add(Xx, Xy, nwMx, nwMy)
			Zx, Zy := curve.ScalarMult(bx, by, yScalar.Bytes())
			zBytes := elliptic.MarshalCompressed(curve, Zx, Zy)
			ltk, expH, confD, err := deriveSPAKE2Keys(serverID, l.dev.deviceID, pairID, xBytes, yBytes, zBytes, w)
			if err != nil || subtle.ConstantTimeCompare(cGot, expH) != 1 {
				return "", nil, false
			}
			return hex.EncodeToString(confD), ltk, true
		}
		return "+PAIR:" + pairID + ",120," + yHex + "\r\nOK\r\n", false

	case strings.HasPrefix(command, "AT+PAIRCOMMIT="):
		if l.dev.locked {
			return "+ERR:PAIR_LOCKED\r\nERROR\r\n", false
		}
		f := strings.Split(strings.TrimPrefix(command, "AT+PAIRCOMMIT="), ",")
		if len(f) != 3 || f[0] != l.pairID || l.pairVerify == nil {
			return "+ERR:PAIR_EXPIRED\r\nERROR\r\n", false
		}
		confD, ltk, ok := l.pairVerify(f[1], f[2])
		if !ok {
			l.dev.attempts++
			if l.dev.attempts >= 3 {
				l.dev.locked = true
				l.pairVerify = nil
				return "+ERR:PAIR_LOCKED\r\nERROR\r\n", false
			}
			return "+ERR:PAIR_MISMATCH\r\nERROR\r\n", false
		}
		l.dev.pairedServer = l.pairServerID
		l.dev.ltk = ltk
		l.dev.attempts = 0
		l.pairVerify = nil
		return "+PAIRCOMMIT:" + confD + "\r\nOK\r\n", false

	case strings.HasPrefix(command, "AT+AUTHINIT="):
		f := strings.Split(strings.TrimPrefix(command, "AT+AUTHINIT="), ",")
		if len(f) != 2 || l.lastNonce == "" {
			return "+ERR:BAD_STATE\r\nERROR\r\n", false
		}
		if len(l.dev.ltk) != 32 || l.dev.pairedServer != f[0] {
			return "+ERR:UNPAIRED\r\nERROR\r\n", false
		}
		ephHComp, err := hex.DecodeString(f[1])
		if err != nil {
			return "+ERR:INVALID_ARG\r\nERROR\r\n", false
		}
		curve := elliptic.P256()
		hx, hy := elliptic.UnmarshalCompressed(curve, ephHComp)
		if hx == nil {
			return "+ERR:INVALID_ARG\r\nERROR\r\n", false
		}
		hostPub, err := ecdh.P256().NewPublicKey(elliptic.Marshal(curve, hx, hy))
		if err != nil {
			return "+ERR:INVALID_ARG\r\nERROR\r\n", false
		}
		devPriv, _ := ecdh.P256().GenerateKey(rand.Reader)
		sharedX, err := devPriv.ECDH(hostPub)
		if err != nil {
			return "+ERR:AUTH_FAILED\r\nERROR\r\n", false
		}
		uncomp := devPriv.PublicKey().Bytes()
		ephDComp := elliptic.MarshalCompressed(curve, new(big.Int).SetBytes(uncomp[1:33]), new(big.Int).SetBytes(uncomp[33:65]))

		h := sha256.New()
		h.Write([]byte("agentmate-v2-auth-tt\x00"))
		h.Write([]byte(l.lastNonce))
		h.Write([]byte{0})
		h.Write([]byte(f[0]))
		h.Write([]byte{0})
		h.Write([]byte(l.dev.deviceID))
		h.Write(ephHComp)
		h.Write(ephDComp)
		ath := h.Sum(nil)

		ikm := append(append([]byte(nil), l.dev.ltk...), sharedX...)
		okm, _ := hkdf.Key(sha256.New, ikm, ath, "agentmate-v2-session", 96)
		macD := hmac.New(sha256.New, okm[0:32])
		macD.Write([]byte("device-auth:"))
		macD.Write(ath)
		macH := hmac.New(sha256.New, okm[32:64])
		macH.Write([]byte("host-auth:"))
		macH.Write(ath)

		l.pendingMacH = macH.Sum(nil)
		l.pendingH2D = append([]byte(nil), okm[64:80]...)
		l.pendingD2H = append([]byte(nil), okm[80:96]...)
		return "+AUTHINIT:" + hex.EncodeToString(ephDComp) + "," + hex.EncodeToString(macD.Sum(nil)) + "\r\nOK\r\n", false

	case strings.HasPrefix(command, "AT+AUTH="):
		got, err := hex.DecodeString(strings.TrimPrefix(command, "AT+AUTH="))
		if err != nil || len(l.pendingMacH) != 32 || subtle.ConstantTimeCompare(got, l.pendingMacH) != 1 {
			l.pendingMacH = nil
			return "+ERR:AUTH_FAILED\r\nERROR\r\n", false
		}
		l.pendingMacH = nil
		return "OK\r\n", true
	}

	// Strict BLE Security Gate: reject any unencrypted business command!
	if !l.authed || !encrypted {
		return "+ERR:AUTH_REQUIRED\r\nERROR\r\n", false
	}
	if strings.HasPrefix(command, "AT+OTA") {
		return "+ERR:UNSUPPORTED_FEATURE\r\nERROR\r\n", false
	}
	switch {
	case strings.HasPrefix(command, "AT+TIME="):
		fields := strings.Split(strings.TrimPrefix(command, "AT+TIME="), ",")
		return "+TIME:" + fields[0] + ",0," + fields[1] + "\r\nOK\r\n", false
	case strings.HasPrefix(command, "AT+SYNCBEGIN="):
		fields := strings.Split(strings.TrimPrefix(command, "AT+SYNCBEGIN="), ",")
		if len(fields) > 0 {
			l.dev.epoch = fields[0]
		}
		return "OK\r\n", false
	case command == "AT+LIST?":
		ep := l.dev.epoch
		if ep == "" {
			ep = "-"
		}
		return "+LIST:" + ep + ",0,8\r\nOK\r\n", false
	case command == "AT+TFTBRIGHT?":
		return "+TFTBRIGHT:60\r\nOK\r\n", false
	case command == "AT+LEDBRIGHT?":
		return "+LEDBRIGHT:40\r\nOK\r\n", false
	case command == "AT+TFTROTATE?":
		return "+TFTROTATE:0\r\nOK\r\n", false
	case strings.HasPrefix(command, "AT+PING="):
		return "+PONG:" + strings.TrimPrefix(command, "AT+PING=") + ",0\r\nOK\r\n", false
	default:
		return "OK\r\n", false
	}
}

type fakeBLECentral struct {
	mu       sync.Mutex
	scanning bool
	devices  map[string]*simulatedBLEDevice
}

func newFakeBLECentral() *fakeBLECentral {
	return &fakeBLECentral{devices: make(map[string]*simulatedBLEDevice)}
}

func (f *fakeBLECentral) addDevice(d *simulatedBLEDevice) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.devices[strings.ToLower(d.bleID)] = d
}

func (f *fakeBLECentral) Supported() bool      { return true }
func (f *fakeBLECentral) AdapterState() string { return "powered_on" }
func (f *fakeBLECentral) Close() error         { return nil }
func (f *fakeBLECentral) SetScan(active bool) error {
	f.mu.Lock()
	f.scanning = active
	f.mu.Unlock()
	return nil
}
func (f *fakeBLECentral) Discoveries() []BLEAdvertisement {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]BLEAdvertisement, 0, len(f.devices))
	now := time.Now()
	for _, d := range f.devices {
		d.mu.Lock()
		paired := len(d.ltk) == 32
		d.mu.Unlock()
		out = append(out, BLEAdvertisement{
			Identifier:   d.bleID,
			Name:         d.name,
			RSSI:         -52,
			DeviceIDHint: d.deviceID[20:],
			PairedFlag:   paired,
			LastSeenAt:   now,
		})
	}
	return out
}
func (f *fakeBLECentral) Connect(ctx context.Context, identifier string) (BLELink, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	dev := f.devices[strings.ToLower(identifier)]
	f.mu.Unlock()
	if dev == nil {
		return nil, errors.New("peripheral not found")
	}
	dev.connects.Add(1)
	dev.activeLinks.Add(1)
	return &simulatedBLELink{
		dev:       dev,
		notifyCh:  make(chan []byte, 64),
		devCipher: newBLECipherState(false),
	}, nil
}

func waitTransportOnline(t *testing.T, m *Manager, ctx context.Context, id string, want TransportKind) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		m.scan(ctx)
		for _, s := range m.List() {
			if s.DeviceID == id && s.State == "online" && s.Transport == string(want) {
				return
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("device %s did not reach online over %s: %+v", id, want, m.List())
}

func TestBLEPairingWrongPinLockoutAndEncryptedSync(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m, err := New(service.NewManager(time.Minute, logger), codexusage.New(), logger, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.cancelChanges)

	serverID := strings.Repeat("aa", 32)
	deviceID := strings.Repeat("bb", 16)
	storePath := filepath.Join(t.TempDir(), "devices.json")
	central := newFakeBLECentral()
	simDev := &simulatedBLEDevice{
		deviceID: deviceID,
		bleID:    "E621E1F8-C36C-495A-93FC-0C247A3E6E5F",
		name:     "AGM-C3-bbbb",
		pin:      "004219",
	}
	central.addDevice(simDev)

	if err := m.ConfigureBluetooth(serverID, storePath, true, central); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		_ = m.SetBluetoothEnabled(context.Background(), false)
	}()

	// 1. Trigger pairing window and test wrong PIN attempts -> 3-strike lockout.
	view, err := m.StartBLEPairing(ctx, simDev.bleID)
	if err != nil || view.DeviceID != deviceID || view.AttemptsRemaining != 3 {
		t.Fatalf("StartBLEPairing: %+v %v", view, err)
	}
	_, err = m.ConfirmBLEPairing(ctx, simDev.bleID, "111111")
	var mismatch PairMismatchError
	if !errors.As(err, &mismatch) || mismatch.AttemptsRemaining != 2 {
		t.Fatalf("expected 2 remaining attempts, got: %v", err)
	}
	_, err = m.ConfirmBLEPairing(ctx, simDev.bleID, "222222")
	if !errors.As(err, &mismatch) || mismatch.AttemptsRemaining != 1 {
		t.Fatalf("expected 1 remaining attempt, got: %v", err)
	}
	_, err = m.ConfirmBLEPairing(ctx, simDev.bleID, "333333")
	if !errors.Is(err, ErrPairLocked) {
		t.Fatalf("expected ErrPairLocked after 3 failures, got: %v", err)
	}
	if _, err := m.StartBLEPairing(ctx, simDev.bleID); !errors.Is(err, ErrPairLocked) {
		t.Fatalf("expected PAIR_LOCKED cooldown enforcement, got: %v", err)
	}

	// 2. Clear simulated device cooldown, pair with leading-zero 6-digit PIN "004219", and auto-connect encrypted!
	simDev.mu.Lock()
	simDev.locked = false
	simDev.attempts = 0
	simDev.mu.Unlock()

	if _, err := m.StartBLEPairing(ctx, simDev.bleID); err != nil {
		t.Fatal(err)
	}
	pairedID, err := m.ConfirmBLEPairing(ctx, simDev.bleID, "004219")
	if err != nil || pairedID != deviceID {
		t.Fatalf("ConfirmBLEPairing failed: id=%s err=%v", pairedID, err)
	}

	waitTransportOnline(t, m, ctx, deviceID, TransportBLE)

	// OTA upgrade over BLE must be rejected with ErrUnsupported (#3).
	if _, err := m.Upgrade(deviceID, make([]byte, 300)); err == nil {
		t.Fatal("expected firmware upgrade over BLE to fail")
	}
	items := m.List()
	if len(items) != 1 || !items[0].Paired || items[0].Transport != "ble" || items[0].FirmwareUpdate == nil || items[0].FirmwareUpdate.CanUpgrade {
		t.Fatalf("unexpected BLE device status: %+v", items)
	}
}

func TestWiredFirstArbitrationPreemptionAndBLEFailover(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m, err := New(service.NewManager(time.Minute, logger), codexusage.New(), logger, []string{"usb-port"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.cancelChanges)

	serverID := strings.Repeat("11", 32)
	deviceID := strings.Repeat("22", 16)
	storePath := filepath.Join(t.TempDir(), "devices.json")
	central := newFakeBLECentral()
	simDev := &simulatedBLEDevice{
		deviceID: deviceID,
		bleID:    "BLE-DEV-22",
		name:     "AGM-C3-2222",
		pin:      "654321",
	}
	central.addDevice(simDev)

	// Initially USB cable is unplugged; only BLE is available.
	var usbPresent atomic.Bool
	var activeSerialPort *discoveryPort
	m.discover = func([]string) ([]string, error) {
		if usbPresent.Load() {
			return []string{"usb-port"}, nil
		}
		return nil, nil
	}
	m.present = m.discover
	m.open = func(string, *slog.Logger) (*atClient, error) {
		p := discoveryPeer(m, deviceID)
		activeSerialPort = p
		return &atClient{port: p}, nil
	}

	if err := m.ConfigureBluetooth(serverID, storePath, true, central); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		_ = m.SetBluetoothEnabled(context.Background(), false)
		if activeSerialPort != nil {
			_ = activeSerialPort.Close()
		}
	}()

	// Pair and connect over BLE first.
	if _, err := m.StartBLEPairing(ctx, simDev.bleID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ConfirmBLEPairing(ctx, simDev.bleID, "654321"); err != nil {
		t.Fatal(err)
	}
	waitTransportOnline(t, m, ctx, deviceID, TransportBLE)

	// Plug in whitelisted USB cable -> Wired connects without PIN (#2) and seamlessly preempts BLE!
	usbPresent.Store(true)
	waitTransportOnline(t, m, ctx, deviceID, TransportSerial)

	// Wait briefly for the preempted BLE link to close and verify no duplicate BLE reconnect attempts occur while wired!
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && simDev.activeLinks.Load() != 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if simDev.activeLinks.Load() != 0 {
		t.Fatalf("BLE GATT link remained open while wired connection was active: %d", simDev.activeLinks.Load())
	}
	connectsWhileWired := simDev.connects.Load()
	m.scan(ctx)
	m.scan(ctx)
	if simDev.connects.Load() != connectsWhileWired {
		t.Fatalf("BLE attempted connection while wired connection was active: %d -> %d", connectsWhileWired, simDev.connects.Load())
	}

	list := m.List()
	if len(list) != 1 || list[0].Transport != "serial" || list[0].Port != "usb-port" || len(list[0].AlternateTransports) != 1 || list[0].AlternateTransports[0] != "ble_standby" {
		t.Fatalf("unexpected wired-active status: %+v", list)
	}
	btSnap := m.Bluetooth()
	if len(btSnap.Devices) != 1 || !btSnap.Devices[0].SuppressedByWired || btSnap.Devices[0].State != "standby_wired" {
		t.Fatalf("unexpected Bluetooth snapshot while wired: %+v", btSnap.Devices)
	}

	// Spoofed rogue BLE device claiming the same device_id without LTK cannot disrupt active wired connection!
	rogue := &simulatedBLEDevice{
		deviceID: deviceID,
		bleID:    "ROGUE-BLE-ID",
		name:     "AGM-C3-2222",
	}
	central.addDevice(rogue)
	m.scan(ctx)
	list = m.List()
	if len(list) != 1 || list[0].State != "online" || list[0].Transport != "serial" {
		t.Fatalf("rogue BLE advertisement disturbed wired connection: %+v", list)
	}

	// Unplug USB cable -> Serial closes and BLE automatically fails over to keep device online!
	usbPresent.Store(false)
	m.refreshPortPresence()
	waitTransportOnline(t, m, ctx, deviceID, TransportBLE)
}
