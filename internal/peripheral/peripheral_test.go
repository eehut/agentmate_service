package peripheral

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

type fakeScanner struct {
	devices []Device
	err     error
}

func (s *fakeScanner) Scan(context.Context) ([]Device, error) { return s.devices, s.err }

func TestCollectorSnapshotLifecycle(t *testing.T) {
	s := &fakeScanner{devices: []Device{
		{ID: "mouse", Name: "Mouse", Kind: "mouse", Connected: true, BatteryPercent: percent(0)},
		{ID: "keyboard", Name: "Keyboard", Kind: "keyboard", Connected: true, BatteryPercent: percent(100)},
		{ID: "unknown", Name: "Unknown", Kind: "keyboard", Connected: true},
		{ID: "gone", Kind: "keyboard", Connected: false, BatteryPercent: percent(88)},
		{ID: "headphones", Kind: "audio", Connected: true, BatteryPercent: percent(40)},
		{ID: "mouse", Kind: "mouse", Connected: true, BatteryPercent: percent(90)},
	}}
	c := newCollector(s, nil)
	if c.Snapshot().Devices == nil {
		t.Fatal("initial devices must encode as []")
	}
	c.poll(context.Background())
	first := c.Snapshot()
	if first.Stale || first.Error != "" || first.UpdatedAt == nil || len(first.Devices) != 3 {
		t.Fatalf("snapshot: %+v", first)
	}
	if first.Devices[0].ID != "keyboard" || first.Devices[2].ID != "mouse" || *first.Devices[2].BatteryPercent != 0 {
		t.Fatalf("sorting/zero: %+v", first.Devices)
	}
	if first.Devices[1].BatteryPercent != nil || first.Devices[1].ObservedAt != nil {
		t.Fatal("unknown battery must stay unknown")
	}
	*first.Devices[0].BatteryPercent = 1
	*first.Devices[0].ObservedAt = time.Time{}
	*first.UpdatedAt = time.Time{}
	if *c.Snapshot().Devices[0].BatteryPercent != 100 || c.Snapshot().UpdatedAt.IsZero() || c.Snapshot().Devices[0].ObservedAt.IsZero() {
		t.Fatal("snapshot aliases internal memory")
	}
	lastGood := c.Snapshot()
	s.err = errors.New("permission denied")
	c.poll(context.Background())
	stale := c.Snapshot()
	if !stale.Stale || stale.Error == "" || !stale.UpdatedAt.Equal(*lastGood.UpdatedAt) || len(stale.Devices) != 3 {
		t.Fatalf("stale: %+v", stale)
	}
	s.err, s.devices = nil, nil
	c.poll(context.Background())
	fresh := c.Snapshot()
	if fresh.Stale || fresh.Error != "" || len(fresh.Devices) != 0 || fresh.Devices == nil {
		t.Fatalf("disconnected devices retained: %+v", fresh)
	}
}

func TestCollectorConcurrentReadsAndCancellation(t *testing.T) {
	c := newCollector(&fakeScanner{devices: []Device{{ID: "m", Kind: "mouse", Connected: true, BatteryPercent: percent(3)}}}, nil)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				c.Snapshot()
			}
		}()
	}
	for i := 0; i < 20; i++ {
		c.poll(context.Background())
	}
	wg.Wait()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("collector did not stop")
	}
}

func TestInputClassification(t *testing.T) {
	for _, tc := range []struct {
		icon              string
		appearance, class uint32
		want              string
	}{
		{"input-keyboard", 0, 0, "keyboard"}, {"input-mouse", 0, 0, "mouse"},
		{"", 961, 0, "keyboard"}, {"", 962, 0, "mouse"},
		{"", 0, 0x540, "keyboard"}, {"", 0, 0x580, "mouse"}, {"", 0, 0x5c0, "keyboard_mouse"},
		{"input-gaming", 964, 0x508, ""}, {"audio-headset", 0, 0x404, ""},
	} {
		if got := inputKind(tc.icon, tc.appearance, tc.class); got != tc.want {
			t.Errorf("%+v got %s", tc, got)
		}
	}
}

func TestMacProfilerConnectedOnlyAndMerge(t *testing.T) {
	data := []byte(`{"SPBluetoothDataType":[{"device_connected":[{"Keyboard":{"device_address":"AA-BB-CC-DD-EE-01","device_minorType":"Keyboard","device_batteryLevelMain":"0%"}},{"Mouse":{"device_address":"AA-BB-CC-DD-EE-02","device_minorType":"Mouse"}},{"Headset":{"device_address":"AA-BB-CC-DD-EE-03","device_minorType":"Headphones","device_batteryLevelMain":"90%"}}],"device_not_connected":[{"Old Keyboard":{"device_address":"AA-BB-CC-DD-EE-04","device_minorType":"Keyboard","device_batteryLevelMain":"88%"}}]}]}`)
	rows, err := parseMacProfiler(data)
	if err != nil || len(rows) != 2 {
		t.Fatalf("parse: %v %+v", err, rows)
	}
	merged := mergeMac(rows, []macObservation{{Address: "aa:bb:cc:dd:ee:02", Name: "Mouse", Kind: "mouse", Battery: percent(84), Source: "logitech-hidpp"}})
	if len(merged) != 2 {
		t.Fatalf("duplicate device: %+v", merged)
	}
	for _, d := range merged {
		if d.Kind == "keyboard" && (d.BatteryPercent == nil || *d.BatteryPercent != 0) {
			t.Fatal("zero lost")
		}
		if d.Kind == "mouse" && (d.BatteryPercent == nil || *d.BatteryPercent != 84 || d.BatterySource != "logitech-hidpp") {
			t.Fatalf("native battery lost: %+v", d)
		}
		encoded, _ := json.Marshal(d)
		if strings.Contains(string(encoded), "aa:bb") {
			t.Fatal("raw address exposed")
		}
	}
	for _, data := range []string{`{}`, `broken`, `{"SPBluetoothDataType":null}`} {
		if _, err := parseMacProfiler([]byte(data)); err == nil {
			t.Fatalf("accepted %s", data)
		}
	}
}

func TestMacSameNamesRemainSeparateAndInvalidBattery(t *testing.T) {
	rows := []macObservation{
		{Address: "00:01", Name: "Same", Kind: "keyboard"},
		{Address: "00:02", Name: "Same", Kind: "keyboard"},
	}
	got := mergeMac(rows, []macObservation{{Address: "00:01", Name: "Same", Kind: "keyboard", Battery: percent(55)}})
	if len(got) != 2 || got[0].ID == got[1].ID {
		t.Fatal("same-name devices collapsed")
	}
	known := 0
	for _, d := range got {
		if d.BatteryPercent != nil {
			known++
		}
	}
	if known != 1 {
		t.Fatal("battery assigned to a different identity")
	}
	if percent(-1) != nil || percent(101) != nil || percent(0) == nil {
		t.Fatal("invalid percent validation")
	}
}

func TestWindowsRecords(t *testing.T) {
	data := []byte(`[{"id":"a","name":"<script>mouse</script>","kind":"mouse","connected":true,"battery":0,"source":"windows-system"},{"id":"b","name":"Keyboard","kind":"keyboard","connected":true,"battery":null},{"id":"c","kind":"keyboard","connected":false,"battery":95},{"id":"d","kind":"audio","connected":true,"battery":50},{"id":"e","kind":"mouse","connected":true,"battery":255}]`)
	got, err := parseWindows(data)
	if err != nil || len(got) != 3 {
		t.Fatalf("parse: %v %+v", err, got)
	}
	if got[0].BatteryPercent == nil || *got[0].BatteryPercent != 0 || got[1].BatteryPercent != nil || got[2].BatteryPercent != nil {
		t.Fatal("invalid/unknown/zero battery semantics")
	}
	if empty, err := parseWindows([]byte(`[]`)); err != nil || empty == nil || len(empty) != 0 {
		t.Fatal("empty Windows list")
	}
	if _, err := parseWindows([]byte(`not json`)); err == nil {
		t.Fatal("invalid JSON accepted")
	}
}

func TestBlueZRecords(t *testing.T) {
	v := dbus.MakeVariant
	objects := map[dbus.ObjectPath]map[string]map[string]dbus.Variant{
		"/org/bluez/hci0/dev_A": {"org.bluez.Device1": {"Connected": v(true), "Alias": v("Keyboard"), "Icon": v("input-keyboard")}, "org.bluez.Battery1": {"Percentage": v(byte(0))}},
		"/org/bluez/hci0/dev_B": {"org.bluez.Device1": {"Connected": v(true), "Name": v("Mouse"), "Appearance": v(uint16(962))}, "org.bluez.Battery1": {"Percentage": v(byte(101))}},
		"/org/bluez/hci0/dev_C": {"org.bluez.Device1": {"Connected": v(false), "Icon": v("input-keyboard")}, "org.bluez.Battery1": {"Percentage": v(byte(80))}},
		"/org/bluez/hci0/dev_D": {"org.bluez.Device1": {"Connected": v(true), "Class": v(uint32(0x404))}},
		"/org/bluez/hci0":       {"org.bluez.Adapter1": {"Powered": v(true)}},
	}
	got := bluezDevices(objects)
	if len(got) != 2 {
		t.Fatalf("devices: %+v", got)
	}
	for _, d := range got {
		if d.Kind == "keyboard" && (d.Name != "Keyboard" || d.BatteryPercent == nil || *d.BatteryPercent != 0) {
			t.Fatalf("keyboard: %+v", d)
		}
		if d.Kind == "mouse" && (d.Name != "Mouse" || d.BatteryPercent != nil) {
			t.Fatalf("mouse: %+v", d)
		}
	}
	if got := bluezDevices(nil); !reflect.DeepEqual(got, []Device{}) {
		t.Fatal("empty BlueZ devices")
	}
}
