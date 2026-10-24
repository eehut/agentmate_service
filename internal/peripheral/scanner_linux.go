package peripheral

import (
	"context"
	"fmt"

	"github.com/godbus/dbus/v5"
)

type linuxScanner struct{}

func newScanner() scanner { return linuxScanner{} }

func (linuxScanner) Scan(ctx context.Context) ([]Device, error) {
	conn, err := dbus.ConnectSystemBus(dbus.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("connect to system Bluetooth bus: %w", err)
	}
	defer conn.Close()
	var objects map[dbus.ObjectPath]map[string]map[string]dbus.Variant
	err = conn.Object("org.bluez", "/").CallWithContext(ctx, "org.freedesktop.DBus.ObjectManager.GetManagedObjects", 0).Store(&objects)
	if err != nil {
		return nil, fmt.Errorf("read BlueZ Bluetooth devices: %w", err)
	}
	return bluezDevices(objects), nil
}
