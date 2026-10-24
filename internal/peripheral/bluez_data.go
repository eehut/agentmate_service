package peripheral

import "github.com/godbus/dbus/v5"

func bluezDevices(objects map[dbus.ObjectPath]map[string]map[string]dbus.Variant) []Device {
	devices := []Device{}
	for path, interfaces := range objects {
		p, ok := interfaces["org.bluez.Device1"]
		if !ok {
			continue
		}
		connected, _ := p["Connected"].Value().(bool)
		if !connected {
			continue
		}
		icon, _ := p["Icon"].Value().(string)
		appearance, _ := p["Appearance"].Value().(uint16)
		class, _ := p["Class"].Value().(uint32)
		kind := inputKind(icon, uint32(appearance), class)
		if kind == "" {
			continue
		}
		name, _ := p["Alias"].Value().(string)
		if name == "" {
			name, _ = p["Name"].Value().(string)
		}
		d := Device{ID: deviceID("linux", string(path)), Name: name, Kind: kind, Connected: true, Note: "系统未提供电量"}
		if battery, ok := interfaces["org.bluez.Battery1"]; ok {
			if n, ok := battery["Percentage"].Value().(byte); ok {
				d.BatteryPercent = percent(int(n))
				if d.BatteryPercent != nil {
					d.BatterySource, d.Note = "bluez", ""
				}
			}
			if v, ok := battery["Charging"].Value().(bool); ok {
				d.Charging = &v
			}
		}
		devices = append(devices, d)
	}
	return devices
}
