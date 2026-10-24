package peripheral

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type macObservation struct {
	Address  string `json:"address"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Battery  *int   `json:"battery_percent"`
	Source   string `json:"source"`
	Charging *bool  `json:"charging,omitempty"`
	Note     string `json:"note,omitempty"`
}

func macAddress(s string) string {
	s = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), "-", ":"))
	return s
}

func parseMacProfiler(data []byte) ([]macObservation, error) {
	var report struct {
		Bluetooth []struct {
			Connected []map[string]struct {
				Address string `json:"device_address"`
				Kind    string `json:"device_minorType"`
				Battery string `json:"device_batteryLevelMain"`
			} `json:"device_connected"`
		} `json:"SPBluetoothDataType"`
	}
	if err := json.Unmarshal(data, &report); err != nil {
		return nil, fmt.Errorf("decode macOS Bluetooth devices: %w", err)
	}
	if report.Bluetooth == nil {
		return nil, fmt.Errorf("macOS Bluetooth report is unavailable")
	}
	result := []macObservation{}
	for _, controller := range report.Bluetooth {
		for _, entry := range controller.Connected {
			for name, r := range entry {
				kind := inputKind(r.Kind, 0, 0)
				if kind == "" || r.Address == "" {
					continue
				}
				d := macObservation{Address: macAddress(r.Address), Name: name, Kind: kind}
				if r.Battery != "" {
					if n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(r.Battery), "%")); err == nil {
						d.Battery = percent(n)
						if d.Battery != nil {
							d.Source = "macos-system"
						}
					}
				}
				result = append(result, d)
			}
		}
	}
	return result, nil
}

func mergeMac(profiler, native []macObservation) []Device {
	// Physical identity takes precedence. Names alone are not stable identities.
	byAddress := map[string]macObservation{}
	for _, rows := range [][]macObservation{profiler, native} {
		for _, r := range rows {
			if !validKind(r.Kind) || r.Address == "" {
				continue
			}
			r.Address = macAddress(r.Address)
			old, exists := byAddress[r.Address]
			if exists {
				if r.Name != "" {
					old.Name = r.Name
				}
				if r.Battery != nil && percent(*r.Battery) != nil {
					old.Battery, old.Source, old.Charging = r.Battery, r.Source, r.Charging
					old.Note = ""
				}
				if r.Note != "" && old.Battery == nil {
					old.Note = r.Note
				}
				byAddress[r.Address] = old
			} else {
				byAddress[r.Address] = r
			}
		}
	}
	devices := make([]Device, 0, len(byAddress))
	for address, r := range byAddress {
		d := Device{ID: deviceID("darwin", address), Name: r.Name, Kind: r.Kind, Connected: true, BatteryPercent: r.Battery, BatterySource: r.Source, Charging: r.Charging, Note: r.Note}
		if d.BatteryPercent == nil && d.Note == "" {
			d.Note = "系统和设备未提供电量"
		}
		devices = append(devices, d)
	}
	return devices
}
