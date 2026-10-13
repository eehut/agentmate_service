package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"agentmate/internal/device"
	"agentmate/internal/firmware"
)

type onlineDevices struct {
	infoDevices
	target string
}

func (d *onlineDevices) FirmwareUpdate(string) (device.FirmwareUpdateView, error) {
	d.calls++
	return device.FirmwareUpdateView{CanCheck: true, CurrentVersion: "v2.1"}, d.err
}
func (d *onlineDevices) CheckFirmware(context.Context, string) (device.FirmwareUpdateView, error) {
	d.calls++
	return device.FirmwareUpdateView{CurrentVersion: "v2.1", Latest: &firmware.Release{Model: "AGM-C3", Version: "v2.2"}, CanUpgrade: true, CheckError: "upstream unavailable"}, d.err
}
func (d *onlineDevices) UpgradeLatest(_ string, target string) (*device.UpgradeOperation, error) {
	d.calls++
	d.target = target
	return &device.UpgradeOperation{TargetVersion: target, Phase: "checking_release"}, d.err
}

func TestOnlineFirmwareHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, path, method, body, origin, remote string
		err                                      error
		status                                   int
		call                                     bool
	}{
		{name: "snapshot", method: "GET", path: "update", status: 200, call: true},
		{name: "check", path: "update/check", body: "{}", status: 200, call: true},
		{name: "upgrade", path: "update/upgrade", body: `{"target_version":"v2.2"}`, status: 202, call: true},
		{name: "null", path: "update/check", body: "null", status: 400},
		{name: "check unknown", path: "update/check", body: `{"force":true}`, status: 400},
		{name: "target missing", path: "update/upgrade", body: "{}", status: 400},
		{name: "target null", path: "update/upgrade", body: "null", status: 400},
		{name: "unknown field", path: "update/upgrade", body: `{"target_version":"v2.2","url":"https://evil.test"}`, status: 400},
		{name: "multiple values", path: "update/upgrade", body: `{"target_version":"v2.2"} {}`, status: 400},
		{name: "wrong method", method: "GET", path: "update/check", body: "{}", status: 405},
		{name: "snapshot write", path: "update", body: "{}", status: 405},
		{name: "unknown device", method: "GET", path: "update", err: device.ErrNotFound, status: 404, call: true},
		{name: "offline", path: "update/upgrade", body: `{"target_version":"v2.2"}`, err: device.ErrOffline, status: 503, call: true},
		{name: "busy", path: "update/check", body: "{}", err: device.ErrConflict, status: 409, call: true},
		{name: "legacy", path: "update/upgrade", body: `{"target_version":"v2.2"}`, err: device.ErrUnsupported, status: 422, call: true},
		{name: "network failure", path: "update/check", body: "{}", err: errors.New("network unavailable"), status: 502, call: true},
		{name: "cross origin", path: "update/check", body: "{}", origin: "http://evil.test", status: 403},
		{name: "remote", path: "update/upgrade", body: `{"target_version":"v2.2"}`, remote: "192.0.2.1:4000", status: 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &onlineDevices{infoDevices: infoDevices{err: tc.err}}
			h := (&Server{devices: d, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).routes()
			method := tc.method
			if method == "" {
				method = "POST"
			}
			r := httptest.NewRequest(method, "http://127.0.0.1:8765/v1/devices/"+strings.Repeat("a", 32)+"/"+tc.path, strings.NewReader(tc.body))
			r.RemoteAddr = "127.0.0.1:1234"
			if tc.remote != "" {
				r.RemoteAddr = tc.remote
			}
			origin := tc.origin
			if origin == "" {
				origin = "http://127.0.0.1:8765"
			}
			r.Header.Set("Origin", origin)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
			}
			if (d.calls != 0) != tc.call {
				t.Fatal("unexpected controller invocation", d.calls)
			}
			if tc.status == 202 && d.target != "v2.2" {
				t.Fatal("wrong upgrade target")
			}
		})
	}
}

func TestOnlineFirmwarePanelRequiresLogin(t *testing.T) {
	s, _ := panelFixture(t)
	s.devices = &onlineDevices{}
	for _, request := range []struct{ method, path, body string }{{"GET", "update", ""}, {"POST", "update/check", "{}"}, {"POST", "update/upgrade", `{"target_version":"v2.2"}`}} {
		path := "/v1/devices/" + strings.Repeat("a", 32) + "/" + request.path
		w := panelRequest(s, request.method, path, request.body, "http://127.0.0.1:8765", "127.0.0.1:4000", nil)
		if w.Code != 401 {
			t.Fatalf("anonymous access to %s: %d", path, w.Code)
		}
	}
	cookie := setupPanel(t, s)
	w := panelRequest(s, "POST", "/v1/devices/"+strings.Repeat("a", 32)+"/update/check", "{}", "http://127.0.0.1:8765", "127.0.0.1:4000", cookie)
	if w.Code != 200 {
		t.Fatalf("authenticated check: %d %s", w.Code, w.Body.String())
	}
}
