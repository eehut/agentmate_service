package httpapi

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"agentmate/internal/device"
)

type upgradeDevices struct {
	infoDevices
	image []byte
	rgb   device.ClockRGB
}

func (d *upgradeDevices) SetClockRGB(_ string, rgb device.ClockRGB) error {
	d.calls++
	d.rgb = rgb
	return d.err
}

func (d *upgradeDevices) SetClockTheme(_ string, theme string) error {
	d.calls++
	d.setting = theme
	return d.err
}
func (d *upgradeDevices) Upgrade(_ string, image []byte) (*device.UpgradeOperation, error) {
	d.calls++
	d.image = image
	return &device.UpgradeOperation{Phase: "queued", TargetVersion: "v2.2"}, d.err
}
func (d *upgradeDevices) CancelUpgrade(string) error { d.calls++; return d.err }

func uploadImage() []byte {
	b := make([]byte, 1300)
	b[0] = 0xe9
	binary.LittleEndian.PutUint16(b[12:14], 5)
	binary.LittleEndian.PutUint32(b[32:36], 0xabcd5432)
	copy(b[48:80], "2.2")
	copy(b[80:112], "agentmate_esp32")
	return b
}

func TestClockThemeHTTP(t *testing.T) {
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"clock_theme":"AMBER"}`, 202}, {`{"clock_theme":"WHITE"}`, 202}, {`{"clock_theme":"MINT"}`, 202}, {`{"clock_theme":"CODEX"}`, 202}, {`{"clock_theme":"CUSTOM"}`, 202},
		{`{"clock_theme":"mint"}`, 400}, {`{"clock_theme":""}`, 400}, {`{"clock_theme":1}`, 400}, {`{"clock_theme":null}`, 400},
		{`{"clock_theme":"MINT","rotation":90}`, 400}, {`{"clock_theme":"MINT"} {}`, 400}, {`{"tft_brightness":null}`, 400},
	} {
		t.Run(tc.body, func(t *testing.T) {
			d := &upgradeDevices{}
			h := (&Server{devices: d, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).routes()
			r := httptest.NewRequest("PATCH", "http://127.0.0.1:8765/v1/devices/"+strings.Repeat("a", 32)+"/settings", strings.NewReader(tc.body))
			r.RemoteAddr = "127.0.0.1:1234"
			r.Header.Set("Origin", "http://127.0.0.1:8765")
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("%d: %s", w.Code, w.Body.String())
			}
			if tc.status == 400 && d.calls != 0 {
				t.Fatal("invalid input executed")
			}
			if tc.status == 202 && d.calls != 1 {
				t.Fatal("theme not queued")
			}
		})
	}
}

func TestClockRGBHTTP(t *testing.T) {
	for _, tc := range []struct {
		body   string
		err    error
		status int
	}{
		{`{"clock_rgb":{"r":18,"g":171,"b":239}}`, nil, 202},
		{`{"clock_rgb":{"r":0,"g":0,"b":0}}`, nil, 202},
		{`{"clock_rgb":{"r":255,"g":255,"b":255}}`, nil, 202},
		{`{"clock_rgb":null}`, nil, 400}, {`{"clock_rgb":{}}`, nil, 400},
		{`{"clock_rgb":{"r":0,"g":0}}`, nil, 400},
		{`{"clock_rgb":{"r":null,"g":0,"b":0}}`, nil, 400},
		{`{"clock_rgb":{"r":-1,"g":0,"b":0}}`, nil, 400},
		{`{"clock_rgb":{"r":0,"g":256,"b":0}}`, nil, 400},
		{`{"clock_rgb":{"r":0,"g":0,"b":1.5}}`, nil, 400},
		{`{"clock_rgb":{"r":"18","g":0,"b":0}}`, nil, 400},
		{`{"clock_rgb":{"r":0,"g":0,"b":0,"x":0}}`, nil, 400},
		{`{"clock_rgb":[18,171,239]}`, nil, 400},
		{`{"clock_rgb":{"r":0,"g":0,"b":0},"clock_theme":"CUSTOM"}`, nil, 400},
		{`{"clock_rgb":{"r":0,"g":0,"b":0}} {}`, nil, 400},
		{`{"clock_rgb":{"r":0,"g":0,"b":0}}`, device.ErrUnsupported, 422},
		{`{"clock_rgb":{"r":0,"g":0,"b":0}}`, device.ErrOffline, 503},
		{`{"clock_rgb":{"r":0,"g":0,"b":0}}`, device.ErrConflict, 409},
	} {
		t.Run(tc.body+fmt.Sprint(tc.status), func(t *testing.T) {
			d := &upgradeDevices{infoDevices: infoDevices{err: tc.err}}
			h := (&Server{devices: d, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).routes()
			r := httptest.NewRequest("PATCH", "http://127.0.0.1:8765/v1/devices/"+strings.Repeat("a", 32)+"/settings", strings.NewReader(tc.body))
			r.RemoteAddr = "127.0.0.1:1234"
			r.Header.Set("Origin", "http://127.0.0.1:8765")
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status || (tc.status == 400 && d.calls != 0) {
				t.Fatalf("HTTP %d: %s, calls=%d", w.Code, w.Body.String(), d.calls)
			}
			if tc.status == 202 {
				var want struct {
					RGB device.ClockRGB `json:"clock_rgb"`
				}
				if err := json.Unmarshal([]byte(tc.body), &want); err != nil || d.calls != 1 || d.rgb != want.RGB {
					t.Fatalf("wrong queued RGB: %+v", d)
				}
			}
		})
	}
}

func TestFirmwareUpgradeHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, action, method, body, origin, remote, contentType string
		err                                                     error
		status                                                  int
	}{
		{name: "upgrade", status: 202}, {name: "cancel", action: "cancel-upgrade", body: "{}", contentType: "application/json", status: 202},
		{name: "invalid", body: "not firmware", status: 400}, {name: "empty", body: "empty", status: 400},
		{name: "large", body: "large", status: 413}, {name: "json upload", contentType: "application/json", status: 400},
		{name: "method", method: "GET", status: 405}, {name: "cross origin", origin: "http://evil.example", status: 403},
		{name: "remote", remote: "192.0.2.1:4567", status: 403}, {name: "rebinding", origin: "http://evil.example", status: 403},
		{name: "unsupported", err: device.ErrUnsupported, status: 422}, {name: "offline", err: device.ErrOffline, status: 503},
		{name: "busy", err: device.ErrConflict, status: 409}, {name: "capacity", err: errors.New("firmware exceeds device capacity"), status: 400},
		{name: "cancel null", action: "cancel-upgrade", body: "null", contentType: "application/json", status: 400},
		{name: "cancel unknown", action: "cancel-upgrade", body: `{"force":true}`, contentType: "application/json", status: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &upgradeDevices{infoDevices: infoDevices{err: tc.err}}
			h := (&Server{devices: d, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).routes()
			body := string(uploadImage())
			if tc.body != "" {
				body = tc.body
			}
			if tc.body == "large" {
				body = strings.Repeat("a", device.MaxFirmwareBytes+1)
			}
			if tc.body == "empty" {
				body = ""
			}
			action, method, origin, remote, content := tc.action, tc.method, tc.origin, tc.remote, tc.contentType
			if action == "" {
				action = "upgrade"
			}
			if method == "" {
				method = "POST"
			}
			if origin == "" {
				origin = "http://127.0.0.1:8765"
			}
			if remote == "" {
				remote = "127.0.0.1:1234"
			}
			if content == "" {
				content = "application/octet-stream"
			}
			r := httptest.NewRequest(method, "http://127.0.0.1:8765/v1/devices/"+strings.Repeat("a", 32)+"/"+action, strings.NewReader(body))
			r.RemoteAddr = remote
			r.Header.Set("Origin", origin)
			r.Header.Set("Content-Type", content)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("%d: %s", w.Code, w.Body.String())
			}
			if tc.err == nil && tc.status != 202 && d.calls != 0 {
				t.Fatal("invalid request executed")
			}
		})
	}
}
