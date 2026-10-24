package peripheral

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"
)

// Opt in: native scans can request Bluetooth/Input Monitoring permission.
func TestHardwareBluetooth(t *testing.T) {
	if os.Getenv("AGENTMATE_TEST_BLUETOOTH") != "1" {
		t.Skip("set AGENTMATE_TEST_BLUETOOTH=1 for a local read-only scan")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	devices, err := newScanner().Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range devices {
		battery := "unknown"
		if d.BatteryPercent != nil {
			battery = fmt.Sprintf("%d%%", *d.BatteryPercent)
		}
		t.Logf("%s (%s): battery=%s source=%s note=%s", d.Name, d.Kind, battery, d.BatterySource, d.Note)
	}
}
