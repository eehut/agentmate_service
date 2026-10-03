package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/device"
	"agentmate/internal/service"
)

// Runs the actual manager loop and HTTP queue against a connected device.
// Unit tests use fake transports; this opt-in check never installs hooks.
func TestHardwareDeviceHTTP(t *testing.T) {
	port := os.Getenv("AGENTMATE_TEST_PORT")
	if port == "" {
		t.Skip("set AGENTMATE_TEST_PORT for device HTTP integration")
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sessions := service.NewManager(time.Minute, logger)
	usage := codexusage.New()
	devices, err := device.New(sessions, usage, logger, []string{port})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); devices.Run(ctx) }()
	defer func() { cancel(); <-done; time.Sleep(300 * time.Millisecond) }()
	handler := NewWithDevices(sessions, logger, usage, devices)
	read := func() []device.Status {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/devices", nil))
		var statuses []device.Status
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &statuses) != nil {
			t.Fatalf("device list %d %s", w.Code, w.Body.String())
		}
		return statuses
	}
	var id string
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, status := range read() {
			if status.State == "online" {
				id = status.DeviceID
			}
		}
		if id != "" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if id == "" {
		t.Fatalf("device did not become online: %+v", read())
	}
	for _, seconds := range []string{"10", "0"} {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8765/v1/devices/"+id+"/show-info", strings.NewReader(`{"seconds":`+seconds+`}`))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Origin", "http://127.0.0.1:8765")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 202 {
			t.Fatalf("information queue: %d %s", w.Code, w.Body.String())
		}
		time.Sleep(300 * time.Millisecond)
		statuses := read()
		if len(statuses) != 1 || statuses[0].State != "online" || statuses[0].Error != "" {
			t.Fatalf("information apply failed: %+v", statuses)
		}
	}
	deadline = time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		statuses := read()
		if len(statuses) == 1 && statuses[0].LastHeartbeatAt != nil && statuses[0].State == "online" {
			t.Logf("device HTTP and heartbeat passed: firmware=%s", statuses[0].Firmware)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("heartbeat missing: %+v", read())
}
