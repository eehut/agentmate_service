package device

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func privateBlueZ(t *testing.T) *dbus.Conn {
	t.Helper()
	if _, err := exec.LookPath("dbus-daemon"); err != nil {
		t.Skip("dbus-daemon unavailable")
	}
	cmd := exec.Command("dbus-daemon", "--session", "--nofork", "--print-address=1", "--address=unix:tmpdir=/tmp")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	address := strings.TrimSpace(line)
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", address)
	bus, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bus.Close() })
	if reply, err := bus.RequestName(bluez, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("request BlueZ name: %v %v", reply, err)
	}
	return bus
}

func TestBlueZDiscoveryAndGATT(t *testing.T) {
	bus := privateBlueZ(t)
	const (
		hci     dbus.ObjectPath = "/org/bluez/hci0"
		dev     dbus.ObjectPath = hci + "/dev_AA_BB_CC_DD_EE_FF"
		service dbus.ObjectPath = dev + "/service0001"
		rx      dbus.ObjectPath = service + "/char0002"
		tx      dbus.ObjectPath = service + "/char0003"
		address                 = "AA:BB:CC:DD:EE:FF"
	)
	v := dbus.MakeVariant
	var scanning, connected, subscribed atomic.Bool
	export := func(path dbus.ObjectPath, iface string, methods map[string]any) {
		t.Helper()
		if err := bus.ExportMethodTable(methods, path, iface); err != nil {
			t.Fatal(err)
		}
	}
	deviceProps := func() bzProps {
		return bzProps{
			"Adapter": v(hci), "Address": v(address), "Name": v("AGM-C3-eeff"),
			"UUIDs": v([]string{AgentMateBLEServiceUUID}), "RSSI": v(int16(-48)),
			"Connected": v(connected.Load()), "ServicesResolved": v(connected.Load()),
		}
	}
	export("/", bzManager, map[string]any{"GetManagedObjects": func() (bzObjects, *dbus.Error) {
		return bzObjects{
			hci:     {bzAdapter: {"Powered": v(true)}},
			dev:     {bzDevice: deviceProps()},
			service: {bzService: {"Device": v(dev), "UUID": v(AgentMateBLEServiceUUID)}},
			rx:      {bzChar: {"Service": v(service), "UUID": v(AgentMateBLERXCharUUID), "MTU": v(uint16(247))}},
			tx:      {bzChar: {"Service": v(service), "UUID": v(AgentMateBLETXCharUUID)}},
		}, nil
	}})
	export(hci, bzAdapter, map[string]any{
		"SetDiscoveryFilter": func(filter bzProps) *dbus.Error {
			uuids, _ := filter["UUIDs"].Value().([]string)
			if filter["Transport"].Value() != "le" || len(uuids) != 1 || uuids[0] != AgentMateBLEServiceUUID {
				return dbus.MakeFailedError(errors.New("unexpected discovery filter"))
			}
			return nil
		},
		"StartDiscovery": func() *dbus.Error { scanning.Store(true); return nil },
		"StopDiscovery":  func() *dbus.Error { scanning.Store(false); return nil },
	})
	export(dev, bzDevice, map[string]any{
		"Connect":    func() *dbus.Error { connected.Store(true); return nil },
		"Disconnect": func() *dbus.Error { connected.Store(false); return nil },
	})
	export(tx, bzChar, map[string]any{
		"StartNotify": func() *dbus.Error { subscribed.Store(true); return nil },
		"StopNotify":  func() *dbus.Error { subscribed.Store(false); return nil },
	})
	export(rx, bzChar, map[string]any{"WriteValue": func(chunk []byte, options bzProps) *dbus.Error {
		if !subscribed.Load() || options["type"].Value() != "request" {
			return dbus.MakeFailedError(errors.New("expected subscription and write with response"))
		}
		for i := byte(0); i < 3; i++ {
			if err := bus.Emit(tx, bzChanged, bzChar, bzProps{"Value": v(append(chunk, i))}, []string{}); err != nil {
				return dbus.MakeFailedError(err)
			}
		}
		return nil
	}})
	c := NewSystemBLECentral(nil)
	defer c.Close()
	if state := c.AdapterState(); state != "powered_on" {
		t.Fatalf("adapter state %q", state)
	}
	if err := c.SetScan(true); err != nil {
		t.Fatal(err)
	}
	if len(c.Discoveries()) != 0 {
		t.Fatal("reported a stale cached device")
	}
	if err := bus.Emit("/", bzManager+".InterfacesAdded", dev, map[string]bzProps{bzDevice: deviceProps()}); err != nil {
		t.Fatal(err)
	}
	mfg := map[uint16]dbus.Variant{0xffff: v([]byte{'A', 'M', 2, 7, 1, 2, 3, 4, 5, 6})}
	if err := bus.Emit(dev, bzChanged, bzDevice, bzProps{"ManufacturerData": v(mfg)}, []string{}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		ads := c.Discoveries()
		if len(ads) == 1 && ads[0].DeviceIDHint == "010203040506" && ads[0].FactoryMode && ads[0].Identifier == address && ads[0].RSSI == -48 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing discovery: %+v", ads)
		}
		time.Sleep(time.Millisecond)
	}
	if err := c.SetScan(false); err != nil || scanning.Load() {
		t.Fatalf("discovery not released: %v", err)
	}
	link, err := c.Connect(context.Background(), address)
	if err != nil {
		t.Fatal(err)
	}
	if link.MaxWriteLen() != 244 {
		t.Fatalf("max write %d", link.MaxWriteLen())
	}
	if err := link.WriteChunk([]byte{1, 2}); err != nil {
		t.Fatal(err)
	}
	for i := byte(0); i < 3; i++ {
		chunk, err := link.ReadNotification(time.Now().Add(time.Second))
		if err != nil || !bytes.Equal(chunk, []byte{1, 2, i}) {
			t.Fatalf("notification %d: %v, %v", i, chunk, err)
		}
	}
	if err := bus.Emit(dev, bzChanged, bzDevice, bzProps{"Connected": v(false)}, []string{}); err != nil {
		t.Fatal(err)
	}
	if _, err := link.ReadNotification(time.Now().Add(time.Second)); !errors.Is(err, io.EOF) {
		t.Fatalf("disconnect: %v", err)
	}
	if err := link.Close(); err != nil || connected.Load() || subscribed.Load() {
		t.Fatalf("link not released: %v", err)
	}
	connected.Store(true)
	shared, err := c.Connect(t.Context(), address)
	if err != nil {
		t.Fatal(err)
	}
	if err := shared.Close(); err != nil || !connected.Load() || subscribed.Load() {
		t.Fatalf("existing connection should remain, without our subscription: %v", err)
	}
}
