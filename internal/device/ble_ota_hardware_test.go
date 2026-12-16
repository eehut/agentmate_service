package device

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agentmate/internal/codexusage"
	"agentmate/internal/nodeconfig"
	"agentmate/internal/service"
)

// Opt-in only. Stop the normal daemon first. Uses the specified paired device
// and a temporary store so no port selection or pairing is changed.
// AGENTMATE_TEST_BLE_OTA_CANCEL=1 also cancels a partial transfer before retrying.
func TestHardwareBLEOTA(t *testing.T) {
	id, path := os.Getenv("AGENTMATE_TEST_BLE_OTA_ID"), os.Getenv("AGENTMATE_TEST_BLE_OTA_IMAGE")
	if id == "" || path == "" {
		t.Skip("set both BLE OTA device ID and application image to flash hardware")
	}
	image, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := ParseFirmware(image)
	if err != nil || !bleTarget(f.Version) {
		t.Fatalf("invalid BLE target: %v", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := nodeconfig.Load(nodeconfig.DefaultPath(home))
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewPairedStore(filepath.Join(home, ".agentmate", "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := store.Get(id)
	if !ok || !rec.AutoConnect || rec.LTKHex == "" {
		t.Fatal("expected an active pairing")
	}
	logger := slog.Default()
	m, err := New(service.NewManager(time.Minute, logger), codexusage.New(), logger, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.ConfigureBluetooth(cfg.NodeID, filepath.Join(t.TempDir(), "devices.json"), true, NewSystemBLECentral(logger)); err != nil {
		t.Fatal(err)
	}
	if err = m.paired.CommitPairing(id, rec.BLEIdentifier, rec.Name, rec.Model, rec.LTKHex, time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 16*time.Minute)
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	defer func() { cancel(); <-done }()
	started := time.Now()
	cancelFirst := os.Getenv("AGENTMATE_TEST_BLE_OTA_CANCEL") == "1"
	var sent, cancelling bool
	last := -1
	for ctx.Err() == nil {
		for _, s := range m.List() {
			if s.DeviceID != id || s.Transport == "serial" {
				continue
			}
			if !sent && s.State == "online" {
				if s.OTA == nil || s.OTA.BLEBlock != 512 {
					t.Fatal("missing BLE OTA capability")
				}
				m.mu.Lock()
				var fast bleOTAWriter
				if c := m.byID[id]; c != nil && c.client.ble != nil {
					fast, _ = c.client.ble.link.(bleOTAWriter)
				}
				m.mu.Unlock()
				if fast != nil {
					t.Logf("BLE OTA local write limit %d", fast.maxOTAWriteLen())
				}
				t.Logf("BLE peer write limit %d", s.OTA.writeLimit)
				if _, err := m.Upgrade(id, image); err != nil {
					t.Fatal(err)
				}
				sent = true
				started = time.Now()
				last = -1
				continue
			}
			if op := s.Upgrade; op != nil {
				if op.Received/65536 != last {
					last = op.Received / 65536
					t.Logf("%s: %d / %d at %s", op.Phase, op.Received, op.Size, time.Since(started).Round(time.Second))
				}
				if cancelFirst && !cancelling && op.Phase == "transferring" && op.Received >= 65536 {
					if err := m.CancelUpgrade(id); err != nil {
						t.Fatal(err)
					}
					cancelling = true
				}
				switch op.Phase {
				case "cancelled":
					if !cancelling {
						t.Fatal("unexpected cancellation")
					}
					if s.State == "online" && s.OTA != nil && s.OTA.State == "IDLE" {
						t.Log("device online and IDLE after cancellation, retrying")
						cancelFirst, cancelling, sent = false, false, false
						started = time.Now()
					}
				case "failed", "unconfirmed":
					t.Fatalf("%s: %s", op.Phase, op.Error)
				case "succeeded":
					if cancelFirst || s.Firmware != f.Version || s.Transport != "ble" {
						t.Fatal("unexpected running image or transport")
					}
					t.Logf("verified %s over BLE in %s", s.Firmware, time.Since(started).Round(time.Second))
					return
				}
			}
		}
		if !sent && time.Since(started) > 75*time.Second {
			t.Fatalf("device did not connect: %s", m.Bluetooth().AdapterState)
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatal(ctx.Err())
}
