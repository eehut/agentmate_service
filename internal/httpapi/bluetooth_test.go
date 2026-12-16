package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentmate/internal/device"
	"agentmate/internal/nodeconfig"
	"agentmate/internal/service"
	"agentmate/internal/sources"
)

type fakeBluetoothDevices struct {
	infoDevices
	enabled      bool
	scanning     bool
	unpairedID   string
	attemptsLeft int
	pairedID     string
}

func (f *fakeBluetoothDevices) Bluetooth() device.BluetoothSnapshot {
	return device.BluetoothSnapshot{
		Supported:    true,
		Enabled:      f.enabled,
		AdapterState: "powered_on",
		Scanning:     f.scanning,
		Devices: []device.BluetoothCandidate{
			{
				BLEIdentifier: "UUID-AGM-1",
				Name:          "AGM-C3-4FA2",
				RSSI:          -49,
				Paired:        f.pairedID != "",
				DeviceID:      f.pairedID,
				State:         "discovered",
			},
		},
	}
}

func (f *fakeBluetoothDevices) SetBluetoothEnabled(_ context.Context, enabled bool) error {
	f.enabled = enabled
	if !enabled {
		f.scanning = false
	}
	return nil
}

func (f *fakeBluetoothDevices) SetBluetoothScan(active bool, _ time.Duration) error {
	if !f.enabled {
		return device.ErrBLEDisabled
	}
	f.scanning = active
	return nil
}

func (f *fakeBluetoothDevices) StartBLEPairing(_ context.Context, bleID string) (*device.PairingSessionView, error) {
	if !f.enabled {
		return nil, device.ErrBLEDisabled
	}
	if f.attemptsLeft < 0 {
		return nil, device.ErrPairLocked
	}
	f.attemptsLeft = 3
	return &device.PairingSessionView{
		BLEIdentifier:     bleID,
		DeviceID:          strings.Repeat("4", 32),
		Model:             "AGM-C3",
		Name:              "AGM-C3-4444",
		RemainingSeconds:  120,
		AttemptsRemaining: 3,
	}, nil
}

func (f *fakeBluetoothDevices) ConfirmBLEPairing(_ context.Context, _, code string) (string, error) {
	if f.attemptsLeft <= 0 {
		return "", device.ErrPairLocked
	}
	if code != "048219" {
		f.attemptsLeft--
		if f.attemptsLeft <= 0 {
			f.attemptsLeft = -1
			return "", device.ErrPairLocked
		}
		return "", device.PairMismatchError{AttemptsRemaining: f.attemptsLeft}
	}
	f.pairedID = strings.Repeat("4", 32)
	return f.pairedID, nil
}

func (f *fakeBluetoothDevices) CancelBLEPairing() {}

func (f *fakeBluetoothDevices) Unpair(_ context.Context, id string) error {
	if id != f.pairedID {
		return device.ErrNotFound
	}
	f.unpairedID = id
	f.pairedID = ""
	return nil
}

func bluetoothFixture(t *testing.T) (http.Handler, *fakeBluetoothDevices, string) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	local := service.NewManager(time.Minute, logger)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	src, err := sources.New(cfgPath, local, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	devs := &fakeBluetoothDevices{enabled: true, attemptsLeft: 3}
	srv := &Server{manager: local, statusSource: local, sources: src, devices: devs, logger: logger}
	return srv.routes(), devs, cfgPath
}

func localJSONReq(method, path, body string) *http.Request {
	req := httptest.NewRequest(method, "http://127.0.0.1:8765"+path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("Origin", "http://127.0.0.1:8765")
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestBluetoothEndpointsLoopbackSecurityAndNumericPairing(t *testing.T) {
	handler, devs, cfgPath := bluetoothFixture(t)

	// 1. GET /v1/bluetooth reports can_pair=true on loopback and can_pair=false from remote LAN IP.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8765/v1/bluetooth", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/bluetooth status=%d", rec.Code)
	}
	var view bluetoothView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || !view.CanPair || !view.Configurable {
		t.Fatalf("unexpected loopback bluetooth view: %+v err=%v", view, err)
	}

	remoteGet := httptest.NewRequest(http.MethodGet, "http://192.168.1.10:8765/v1/bluetooth", nil)
	remoteGet.RemoteAddr = "192.168.1.25:50000"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, remoteGet)
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || view.CanPair {
		t.Fatalf("remote client must not report can_pair=true: %+v", view)
	}

	// 2. Remote client attempting POST /v1/bluetooth/pair/start must be blocked with 403!
	remotePair := httptest.NewRequest(http.MethodPost, "http://192.168.1.10:8765/v1/bluetooth/pair/start", strings.NewReader(`{"ble_identifier":"UUID-AGM-1"}`))
	remotePair.RemoteAddr = "192.168.1.25:50000"
	remotePair.Header.Set("Origin", "http://192.168.1.10:8765")
	remotePair.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, remotePair)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for remote Bluetooth pairing attempt, got %d", rec.Code)
	}

	// 3. Scan toggle and persistent Bluetooth enable/disable in config.json.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, localJSONReq(http.MethodPost, "/v1/bluetooth/scan", `{"active":true}`))
	if rec.Code != http.StatusOK || !devs.scanning {
		t.Fatalf("scan start failed: code=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, localJSONReq(http.MethodPatch, "/v1/bluetooth", `{"enabled":false}`))
	if rec.Code != http.StatusOK || devs.enabled {
		t.Fatalf("disable Bluetooth failed: code=%d", rec.Code)
	}
	savedCfg, err := nodeconfig.Load(cfgPath)
	if err != nil || savedCfg.BluetoothActive() {
		t.Fatalf("expected BluetoothEnabled=false persisted in config.json: %+v err=%v", savedCfg, err)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, localJSONReq(http.MethodPatch, "/v1/bluetooth", `{"enabled":true}`))
	if rec.Code != http.StatusOK || !devs.enabled {
		t.Fatalf("re-enable Bluetooth failed: code=%d", rec.Code)
	}

	// 4. Pairing flow: invalid format -> 400; wrong PIN -> 422 with remaining count; valid 6-digit PIN -> 200; unpair -> 200.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, localJSONReq(http.MethodPost, "/v1/bluetooth/pair/start", `{"ble_identifier":"UUID-AGM-1"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("pair start failed: %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, localJSONReq(http.MethodPost, "/v1/bluetooth/pair/confirm", `{"ble_identifier":"UUID-AGM-1","code":"4821"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for 4-digit PIN, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, localJSONReq(http.MethodPost, "/v1/bluetooth/pair/confirm", `{"ble_identifier":"UUID-AGM-1","code":"999999"}`))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"attempts_remaining":2`) {
		t.Fatalf("expected 422 with attempts_remaining=2, got %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, localJSONReq(http.MethodPost, "/v1/bluetooth/pair/confirm", `{"ble_identifier":"UUID-AGM-1","code":"048219"}`))
	if rec.Code != http.StatusOK || devs.pairedID == "" {
		t.Fatalf("expected 200 for valid leading-zero 6-digit PIN, got %d %s", rec.Code, rec.Body.String())
	}

	unpairReq := httptest.NewRequest(http.MethodDelete, "http://127.0.0.1:8765/v1/devices/"+devs.pairedID+"/pair", nil)
	unpairReq.RemoteAddr = "127.0.0.1:54321"
	unpairReq.Header.Set("Origin", "http://127.0.0.1:8765")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, unpairReq)
	if rec.Code != http.StatusOK || devs.unpairedID == "" {
		t.Fatalf("expected 200 on DELETE /v1/devices/{id}/pair, got %d", rec.Code)
	}
}
