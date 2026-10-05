package httpapi

import (
	"context"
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
	"go.bug.st/serial"
)

// Opt-in: the daemon must not be holding AGENTMATE_TEST_PORT. Opens an external
// descriptor after eject to verify the port is available; never flashes firmware.
func TestHardwareDeviceReleaseHTTP(t *testing.T) {
	port := os.Getenv("AGENTMATE_TEST_PORT")
	if port == "" {
		t.Skip("set AGENTMATE_TEST_PORT for serial release integration")
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sessions, usage := service.NewManager(time.Minute, logger), codexusage.New()
	devices, err := device.New(sessions, usage, logger, []string{port})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); devices.Run(ctx) }()
	defer func() { cancel(); <-done }()
	handler := NewWithDevices(sessions, logger, usage, devices)
	awaitOnline := func() string {
		until := time.Now().Add(15 * time.Second)
		for time.Now().Before(until) {
			for _, s := range devices.List() {
				if s.State == "online" {
					return s.DeviceID
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("device did not become online: %+v", devices.List())
		return ""
	}
	id := awaitOnline()
	action := func(name string, want int) {
		r := httptest.NewRequest("POST", "http://127.0.0.1:8765/v1/devices/"+id+"/"+name, strings.NewReader("{}"))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://127.0.0.1:8765")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: HTTP %d %s", name, w.Code, w.Body.String())
		}
	}
	action("eject", 200)
	action("eject", 200)
	external, err := serial.Open(port, &serial.Mode{BaudRate: 115200, InitialStatusBits: &serial.ModemOutputBits{DTR: false, RTS: false}})
	if err != nil {
		t.Fatalf("external tool cannot open released port: %v", err)
	}
	t.Cleanup(func() { _ = external.Close() })
	// Keep it occupied across multiple normal discovery scans.
	until := time.Now().Add(6500 * time.Millisecond)
	for time.Now().Before(until) {
		list := devices.List()
		if len(list) != 1 || list[0].State != "released" {
			t.Fatalf("released port was reclaimed: %+v", list)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := external.Close(); err != nil {
		t.Fatal(err)
	}
	action("reconnect", 202)
	if got := awaitOnline(); got != id {
		t.Fatalf("reconnected as another device: %s", got)
	}
	t.Log("serial descriptor released, stayed available across scans, and reconnected")
}
