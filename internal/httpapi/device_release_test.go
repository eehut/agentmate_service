package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentmate/internal/device"
)

type releaseDevices struct {
	infoDevices
	timeout time.Duration
}

func (d *releaseDevices) Eject(ctx context.Context, id string) error {
	if until, ok := ctx.Deadline(); ok {
		d.timeout = time.Until(until)
	}
	return d.infoDevices.Eject(ctx, id)
}

func TestDeviceReleaseHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, action, body, method, origin, remote string
		err                                        error
		status                                     int
	}{
		{name: "release", action: "eject", status: 200},
		{name: "reconnect", action: "reconnect", status: 202},
		{name: "unknown", action: "eject", err: device.ErrNotFound, status: 404},
		{name: "offline", action: "eject", err: device.ErrOffline, status: 409},
		{name: "busy", action: "reconnect", err: device.ErrConflict, status: 409},
		{name: "still closing", action: "eject", err: context.DeadlineExceeded, status: 504},
		{name: "close failure", action: "eject", err: errors.New("serial close failed"), status: 500},
		{name: "wrong method", action: "eject", method: "GET", status: 405},
		{name: "cross origin", action: "eject", origin: "http://example.com", status: 403},
		{name: "remote", action: "reconnect", remote: "192.0.2.1:1234", status: 403},
		{name: "bad body", action: "eject", body: `{"force":true}`, status: 400},
		{name: "trailing JSON", action: "reconnect", body: `{} {}`, status: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &releaseDevices{infoDevices: infoDevices{err: tc.err}}
			h := (&Server{devices: d, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).routes()
			body, method, origin, remote := tc.body, tc.method, tc.origin, tc.remote
			if body == "" {
				body = "{}"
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
			r := httptest.NewRequest(method, "http://127.0.0.1:8765/v1/devices/"+strings.Repeat("a", 32)+"/"+tc.action, strings.NewReader(body))
			r.RemoteAddr = remote
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", origin)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
			}
			if (tc.status == 400 || tc.status == 403 || tc.status == 405) && d.calls != 0 {
				t.Fatal("invalid request executed")
			}
			if tc.action == "eject" && d.calls > 0 && (d.timeout < 4*time.Second || d.timeout > 5*time.Second) {
				t.Fatal("incorrect release timeout", d.timeout)
			}
		})
	}
}

func TestDeviceReleaseCapabilities(t *testing.T) {
	d := &infoDevices{entries: []device.Status{
		{DeviceID: strings.Repeat("a", 32), Port: "port-a", State: "online"},
		{DeviceID: strings.Repeat("b", 32), Port: "port-b", State: "released"},
		{DeviceID: strings.Repeat("c", 32), Port: "port-c", State: "ejecting"},
		{DeviceID: strings.Repeat("d", 32), State: "offline"},
		{DeviceID: strings.Repeat("e", 32), Port: "stale-port", State: "offline"},
	}}
	h := (&Server{devices: d, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).routes()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/devices", nil))
	var views []DeviceView
	if err := json.Unmarshal(w.Body.Bytes(), &views); err != nil {
		t.Fatal(err)
	}
	if len(views) != 5 || !views[0].CanEject || !views[0].CanConfigure || views[0].CanReconnect || !views[1].CanReconnect || views[1].CanEject || views[1].CanConfigure || !views[2].CanEject || views[2].CanReconnect || views[2].CanConfigure {
		t.Fatalf("incorrect capabilities: %+v", views)
	}
	for _, view := range views[3:] {
		if view.CanEject || view.CanReconnect || view.CanConfigure {
			t.Fatalf("offline history exposes device actions: %+v", view)
		}
	}
}
