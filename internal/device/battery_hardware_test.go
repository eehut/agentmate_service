package device

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/peripheral"
	"agentmate/internal/service"
)

type hardwareBatterySource struct {
	mu    sync.Mutex
	items []peripheral.Device
}

func (s *hardwareBatterySource) DisplaySnapshot() []peripheral.Device {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]peripheral.Device{}, s.items...)
}
func (s *hardwareBatterySource) set(items []peripheral.Device) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items = items
}

// Opt in on an idle device; uses transient fixtures and preserves host selections.
func TestHardwareBatteryProjection(t *testing.T) {
	port := os.Getenv("AGENTMATE_TEST_PORT")
	if port == "" {
		t.Skip("set AGENTMATE_TEST_PORT for battery integration")
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m, err := New(service.NewManager(time.Minute, logger), codexusage.New(), logger, []string{port})
	if err != nil {
		t.Fatal(err)
	}
	source := &hardwareBatterySource{}
	values := []int{0, 30, 60, 100}
	var items []peripheral.Device
	for i := range values {
		items = append(items, peripheral.Device{ID: fmt.Sprint(i), Name: fmt.Sprintf("Fixture %d", i), Kind: "mouse", Connected: true, BatteryPercent: &values[i]})
	}
	source.set(items)
	m.SetPeripherals(source)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	defer func() { cancel(); <-done }()
	var id string
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, s := range m.List() {
			if s.State == "online" && s.Firmware == "v3.0" {
				id = s.DeviceID
			}
		}
		if id != "" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if id == "" {
		t.Fatalf("v3.0 did not initialize: %+v", m.List())
	}
	awaitCount := func(count int) {
		t.Helper()
		until := time.Now().Add(5 * time.Second)
		for time.Now().Before(until) {
			m.mu.Lock()
			c := m.byID[id]
			m.mu.Unlock()
			matched := false
			jobDone, err := m.Execute(id, "show_info", "", 0, func() error {
				lines, err := c.send("AT+BATTERY?")
				matched = err == nil && len(lines) == 1 && lines[0] == fmt.Sprintf("+BATTERY:4,%d", count)
				return err
			})
			if err == nil {
				if err = <-jobDone; err == nil && matched {
					return
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("battery count did not become %d", count)
	}
	awaitCount(4)
	source.set(items[:2])
	awaitCount(2)
	source.set(nil)
	awaitCount(0)
	t.Log("host selections forwarded and cleared on real firmware")
}
