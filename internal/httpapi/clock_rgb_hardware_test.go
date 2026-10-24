package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/device"
	"agentmate/internal/service"
)

// Opt-in: stop the daemon first. Restores the saved RGB and active theme.
func TestHardwareClockRGBHTTP(t *testing.T) {
	port := os.Getenv("AGENTMATE_TEST_PORT")
	if port == "" {
		t.Skip("set AGENTMATE_TEST_PORT for custom clock color integration")
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	devices, err := device.New(service.NewManager(time.Minute, logger), codexusage.New(), logger, []string{port})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); devices.Run(ctx) }()
	defer func() { cancel(); <-done }()
	handler := NewWithDevices(nil, logger, nil, devices)
	await := func(match func(device.Status) bool) device.Status {
		t.Helper()
		until := time.Now().Add(15 * time.Second)
		for time.Now().Before(until) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest("GET", "/v1/devices", nil))
			var statuses []device.Status
			if err := json.Unmarshal(w.Body.Bytes(), &statuses); err != nil {
				t.Fatal(err)
			}
			for _, s := range statuses {
				if s.State == "online" && s.Error == "" && match(s) {
					// The worker publishes observations just before releasing the queue.
					time.Sleep(100 * time.Millisecond)
					return s
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("clock observation timed out: %+v", devices.List())
		return device.Status{}
	}
	original := await(func(s device.Status) bool { return s.ClockRGB != nil && s.ClockTheme != "" })
	patch := func(setting string, value any) {
		t.Helper()
		body, err := json.Marshal(map[string]any{setting: value})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("PATCH", "http://127.0.0.1:8765/v1/devices/"+original.DeviceID+"/settings", strings.NewReader(string(body)))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Origin", "http://127.0.0.1:8765")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 202 {
			t.Fatalf("clock setting rejected: HTTP %d %s", w.Code, w.Body.String())
		}
	}
	defer func() {
		patch("clock_rgb", original.ClockRGB)
		await(func(s device.Status) bool {
			return s.ClockRGB != nil && *s.ClockRGB == *original.ClockRGB && s.ClockTheme == "CUSTOM"
		})
		patch("clock_theme", original.ClockTheme)
		await(func(s device.Status) bool { return s.ClockTheme == original.ClockTheme })
	}()
	rgb := device.ClockRGB{R: 18, G: 171, B: 239}
	patch("clock_rgb", rgb)
	await(func(s device.Status) bool { return s.ClockRGB != nil && *s.ClockRGB == rgb && s.ClockTheme == "CUSTOM" })
	patch("clock_theme", "MINT")
	await(func(s device.Status) bool { return s.ClockRGB != nil && *s.ClockRGB == rgb && s.ClockTheme == "MINT" })
	patch("clock_theme", "CUSTOM")
	await(func(s device.Status) bool { return s.ClockRGB != nil && *s.ClockRGB == rgb && s.ClockTheme == "CUSTOM" })
	t.Log("custom RGB applied, preserved across presets, restored through CUSTOM; restoring original style")
}
