package httpapi

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agentmate/internal/device"
)

type infoDevices struct {
	entries []device.Status
	seconds int
	calls   int
	err     error
	setting string
	value   int
}

func (d *infoDevices) List() []device.Status { return d.entries }
func (d *infoDevices) Eject(context.Context, string) error {
	d.calls++
	return d.err
}
func (d *infoDevices) Reconnect(string) error {
	d.calls++
	return d.err
}
func (d *infoDevices) Set(_ string, setting string, value int) error {
	d.setting, d.value = setting, value
	d.calls++
	return d.err
}
func (d *infoDevices) ShowInfo(_ string, seconds int) error {
	d.seconds = seconds
	d.calls++
	return d.err
}

func TestShowInfoHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, body, remote, origin string
		err                        error
		status, seconds            int
	}{
		{name: "default", body: `{}`, status: 202, seconds: 10},
		{name: "show", body: `{"seconds":60}`, status: 202, seconds: 60},
		{name: "close", body: `{"seconds":0}`, status: 202, seconds: 0},
		{name: "negative", body: `{"seconds":-1}`, status: 400},
		{name: "too long", body: `{"seconds":61}`, status: 400},
		{name: "unknown field", body: `{"duration":10}`, status: 400},
		{name: "fraction", body: `{"seconds":1.5}`, status: 400},
		{name: "trailing JSON", body: `{} {}`, status: 400},
		{name: "offline", body: `{}`, err: device.ErrOffline, status: 503},
		{name: "busy", body: `{}`, err: device.ErrConflict, status: 409},
		{name: "remote", body: `{}`, remote: "192.0.2.1:1234", status: 403},
		{name: "cross origin", body: `{}`, origin: "http://example.com", status: 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			devices := &infoDevices{err: tc.err}
			handler := (&Server{devices: devices, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).routes()
			r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8765/v1/devices/"+strings.Repeat("a", 32)+"/show-info", strings.NewReader(tc.body))
			r.RemoteAddr = "127.0.0.1:1234"
			if tc.remote != "" {
				r.RemoteAddr = tc.remote
			}
			origin := "http://127.0.0.1:8765"
			if tc.origin != "" {
				origin = tc.origin
			}
			r.Header.Set("Origin", origin)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			if tc.status == 202 && (devices.calls != 1 || devices.seconds != tc.seconds) {
				t.Fatalf("queued %+v", devices)
			}
			if (tc.status == 400 || tc.status == 403) && devices.calls != 0 {
				t.Fatal("invalid request enqueued")
			}
		})
	}
}

func TestBrightnessPercentageHTTP(t *testing.T) {
	for _, setting := range []string{"tft_brightness", "led_brightness"} {
		for _, value := range []int{-1, 0, 1, 25, 50, 75, 100, 101, 255} {
			devices := &infoDevices{}
			handler := (&Server{devices: devices, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).routes()
			body := fmt.Sprintf(`{"%s":%d}`, setting, value)
			r := httptest.NewRequest(http.MethodPatch, "http://127.0.0.1:8765/v1/devices/"+strings.Repeat("a", 32)+"/settings", strings.NewReader(body))
			r.RemoteAddr = "127.0.0.1:1234"
			r.Header.Set("Origin", "http://127.0.0.1:8765")
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			valid := value >= 0 && value <= 100
			if valid && (w.Code != 202 || devices.calls != 1 || devices.value != value || devices.setting != setting) {
				t.Fatalf("%s=%d: status=%d queued=%+v", setting, value, w.Code, devices)
			}
			if !valid && (w.Code != 400 || devices.calls != 0) {
				t.Fatalf("invalid %s=%d accepted: %d", setting, value, w.Code)
			}
		}
	}
}
