package device

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	bluez     = "org.bluez"
	bzAdapter = bluez + ".Adapter1"
	bzDevice  = bluez + ".Device1"
	bzService = bluez + ".GattService1"
	bzChar    = bluez + ".GattCharacteristic1"
	bzManager = "org.freedesktop.DBus.ObjectManager"
	bzChanged = "org.freedesktop.DBus.Properties.PropertiesChanged"
)

type bzProps = map[string]dbus.Variant
type bzObjects = map[dbus.ObjectPath]map[string]bzProps

// Keep discovery and each GATT subscription on private bus connections.
// Closing one only releases that caller's BlueZ sessions.
type bluezRadio struct{}

func NewSystemBLECentral(logger *slog.Logger) BLECentral {
	return newNativeBLECentral(bluezRadio{}, logger)
}

func bluezObjects(ctx context.Context, bus *dbus.Conn) (bzObjects, error) {
	var objects bzObjects
	err := bus.Object(bluez, "/").CallWithContext(ctx, bzManager+".GetManagedObjects", 0).Store(&objects)
	return objects, err
}

func bluezAdapter(objects bzObjects) (dbus.ObjectPath, string) {
	var path dbus.ObjectPath
	state := "unsupported"
	for p, ifaces := range objects {
		props := ifaces[bzAdapter]
		if props == nil {
			continue
		}
		if props["Powered"].Value() == true {
			if path == "" || p < path {
				path = p
			}
			state = "powered_on"
		} else if path == "" {
			state = "powered_off"
		}
	}
	return path, state
}

func (bluezRadio) state(ctx context.Context) string {
	bus, err := dbus.ConnectSystemBus(dbus.WithContext(ctx))
	if err != nil {
		return "unsupported"
	}
	defer bus.Close()
	objects, err := bluezObjects(ctx, bus)
	if err != nil {
		var e dbus.Error
		if errors.As(err, &e) && (e.Name == "org.freedesktop.DBus.Error.AccessDenied" || e.Name == bluez+".Error.NotAuthorized") {
			return "unauthorized"
		}
		return "unsupported"
	}
	_, state := bluezAdapter(objects)
	return state
}

func bluezAdvertisement(props bzProps) (BLEAdvertisement, bool) {
	address, _ := props["Address"].Value().(string)
	uuids, _ := props["UUIDs"].Value().([]string)
	if address == "" || !slices.ContainsFunc(uuids, func(s string) bool { return strings.EqualFold(s, AgentMateBLEServiceUUID) }) {
		return BLEAdvertisement{}, false
	}
	mfg, _ := props["ManufacturerData"].Value().(map[uint16]dbus.Variant)
	data, _ := mfg[0xffff].Value().([]byte)
	ad := manufacturerAdvertisement(data)
	ad.Identifier = strings.ToUpper(address)
	ad.Name, _ = props["Name"].Value().(string)
	rssi, _ := props["RSSI"].Value().(int16)
	ad.RSSI = int(rssi)
	return ad, true
}

func bluezSignals(ctx context.Context, bus *dbus.Conn, path dbus.ObjectPath) (<-chan *dbus.Signal, error) {
	signals := make(chan *dbus.Signal, 64)
	bus.Signal(signals)
	for _, rule := range [][]dbus.MatchOption{
		{dbus.WithMatchSender(bluez), dbus.WithMatchInterface("org.freedesktop.DBus.Properties"), dbus.WithMatchPathNamespace(path)},
		{dbus.WithMatchSender(bluez), dbus.WithMatchInterface(bzManager)},
		{dbus.WithMatchSender("org.freedesktop.DBus"), dbus.WithMatchMember("NameOwnerChanged"), dbus.WithMatchArg(0, bluez)},
	} {
		if err := bus.AddMatchSignalContext(ctx, rule...); err != nil {
			return nil, err
		}
	}
	return signals, nil
}

// Finish the caller's BlueZ session before starting a replacement. The
// private bus connection is also closed if the daemon stops responding.
func bluezStop(obj dbus.BusObject, method string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = obj.CallWithContext(ctx, method, 0).Err
}

func (bluezRadio) scan(ctx context.Context, started func(), report func(BLEAdvertisement)) error {
	bus, err := dbus.ConnectSystemBus(dbus.WithSignalHandler(dbus.NewSequentialSignalHandler()))
	if err != nil {
		return fmt.Errorf("open Bluetooth system bus: %w", err)
	}
	defer bus.Close()
	objects, err := bluezObjects(ctx, bus)
	if err != nil {
		return err
	}
	path, state := bluezAdapter(objects)
	if path == "" {
		return fmt.Errorf("BlueZ adapter unavailable: %s", state)
	}
	signals, err := bluezSignals(ctx, bus, path)
	if err != nil {
		return err
	}
	adapter := bus.Object(bluez, path)
	filter := bzProps{
		"Transport":     dbus.MakeVariant("le"),
		"UUIDs":         dbus.MakeVariant([]string{AgentMateBLEServiceUUID}),
		"DuplicateData": dbus.MakeVariant(true),
	}
	if err := adapter.CallWithContext(ctx, bzAdapter+".SetDiscoveryFilter", 0, filter).Err; err != nil {
		return err
	}
	if err := adapter.CallWithContext(ctx, bzAdapter+".StartDiscovery", 0).Err; err != nil {
		return err
	}
	defer bluezStop(adapter, bzAdapter+".StopDiscovery")
	started()
	// Other clients' filters are merged by BlueZ. Recheck the service UUID
	// locally, and only refresh a cached Device1 on actual discovery signals.
	for {
		select {
		case <-ctx.Done():
			return nil
		case sig, ok := <-signals:
			if !ok || sig.Name == "org.freedesktop.DBus.NameOwnerChanged" {
				return io.EOF
			}
			var props bzProps
			if len(sig.Body) < 2 {
				continue
			}
			switch sig.Name {
			case bzManager + ".InterfacesAdded":
				var p dbus.ObjectPath
				var added map[string]bzProps
				if dbus.Store(sig.Body, &p, &added) != nil || added[bzDevice] == nil || added[bzDevice]["Adapter"].Value() != path {
					continue
				}
				objects[p] = added
				props = added[bzDevice]
			case bzManager + ".InterfacesRemoved":
				p, _ := sig.Body[0].(dbus.ObjectPath)
				if p == path {
					return io.EOF
				}
				delete(objects, p)
				continue
			case bzChanged:
				iface := sig.Body[0]
				changed, _ := sig.Body[1].(bzProps)
				if sig.Path == path && iface == bzAdapter && (changed["Powered"].Value() == false || changed["Discovering"].Value() == false) {
					return io.EOF
				}
				props = objects[sig.Path][bzDevice]
				if iface != bzDevice || props == nil {
					continue
				}
				for k, v := range changed {
					props[k] = v
				}
				if changed["RSSI"].Value() == nil && changed["ManufacturerData"].Value() == nil && changed["UUIDs"].Value() == nil && changed["Name"].Value() == nil {
					continue
				}
			default:
				continue
			}
			if ad, ok := bluezAdvertisement(props); ok {
				report(ad)
			}
		}
	}
}

// Match service and characteristic parent paths as well as UUIDs. The object
// tree can contain several connected AgentMate devices at once.
func bluezCharacteristics(objects bzObjects, device dbus.ObjectPath) (rx, tx dbus.ObjectPath, mtu uint16) {
	for path, ifaces := range objects {
		ch := ifaces[bzChar]
		if ch == nil {
			continue
		}
		parent, _ := ch["Service"].Value().(dbus.ObjectPath)
		svc := objects[parent][bzService]
		if svc["Device"].Value() != device || svc["UUID"].Value() != AgentMateBLEServiceUUID {
			continue
		}
		switch ch["UUID"].Value() {
		case AgentMateBLERXCharUUID:
			rx = path
			mtu, _ = ch["MTU"].Value().(uint16)
		case AgentMateBLETXCharUUID:
			tx = path
		}
	}
	return
}

func (bluezRadio) connect(link *nativeBLELink, address string) error {
	ctx := link.ctx
	bus, err := dbus.ConnectSystemBus(dbus.WithSignalHandler(dbus.NewSequentialSignalHandler()))
	if err != nil {
		return fmt.Errorf("open Bluetooth system bus: %w", err)
	}
	defer bus.Close()
	objects, err := bluezObjects(ctx, bus)
	if err != nil {
		return err
	}
	adapter, _ := bluezAdapter(objects)
	var path dbus.ObjectPath
	for p, ifaces := range objects {
		props := ifaces[bzDevice]
		if props["Adapter"].Value() == adapter && props["Address"].Value() == address {
			path = p
			break
		}
	}
	if path == "" {
		return errors.New("Bluetooth device not discovered by BlueZ")
	}
	device := bus.Object(bluez, path)
	if objects[path][bzDevice]["Connected"].Value() != true {
		err = device.CallWithContext(ctx, bzDevice+".Connect", 0).Err
		if err == nil || ctx.Err() != nil {
			// Cancel our own pending connection on timeout, but leave an
			// already connected device owned by another client alone.
			defer bluezStop(device, bzDevice+".Disconnect")
		}
		if err != nil {
			return fmt.Errorf("connect BlueZ device: %w", err)
		}
	}
	signals, err := bluezSignals(ctx, bus, path)
	if err != nil {
		return err
	}
	for {
		objects, err = bluezObjects(ctx, bus)
		if err != nil {
			return err
		}
		props := objects[path][bzDevice]
		if props["Connected"].Value() != true {
			return io.EOF
		}
		if props["ServicesResolved"].Value() == true {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	rx, tx, mtu := bluezCharacteristics(objects, path)
	if rx == "" || tx == "" {
		return errors.New("AgentMate GATT characteristics missing")
	}
	if err := bus.Object(bluez, tx).CallWithContext(ctx, bzChar+".StartNotify", 0).Err; err != nil {
		return fmt.Errorf("subscribe to BlueZ notifications: %w", err)
	}
	defer bluezStop(bus.Object(bluez, tx), bzChar+".StopNotify")
	go func() {
		defer link.cancel()
		for sig := range signals {
			if len(sig.Body) < 2 {
				continue
			}
			switch sig.Name {
			case "org.freedesktop.DBus.NameOwnerChanged":
				return
			case bzManager + ".InterfacesRemoved":
				if p := sig.Body[0]; p == path || p == tx || p == rx {
					return
				}
			case bzChanged:
				iface := sig.Body[0]
				changed, _ := sig.Body[1].(bzProps)
				if sig.Path == path && iface == bzDevice && changed["Connected"].Value() == false {
					return
				}
				if sig.Path == tx && iface == bzChar {
					if changed["Notifying"].Value() == false {
						return
					}
					data, _ := changed["Value"].Value().([]byte)
					link.notify(data)
				}
			}
		}
	}()
	writeOpts := bzProps{"type": dbus.MakeVariant("request")}
	return link.serve(mtu, func(ctx context.Context, chunk []byte) error {
		return bus.Object(bluez, rx).CallWithContext(ctx, bzChar+".WriteValue", 0, chunk, writeOpts).Err
	})
}
