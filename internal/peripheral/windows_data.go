package peripheral

import (
	"encoding/json"
	"fmt"
)

// Windows uses the system device identity, not a friendly name, for deduplication.
func parseWindows(data []byte) ([]Device, error) {
	var records []struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Kind      string `json:"kind"`
		Connected bool   `json:"connected"`
		Battery   *int   `json:"battery"`
		Source    string `json:"source"`
		Note      string `json:"note"`
	}
	if err := json.Unmarshal(data, &records); err != nil {
		return nil, fmt.Errorf("decode Windows Bluetooth devices: %w", err)
	}
	devices := make([]Device, 0, len(records))
	for _, r := range records {
		if !r.Connected || r.ID == "" || !validKind(r.Kind) {
			continue
		}
		d := Device{ID: deviceID("windows", r.ID), Name: r.Name, Kind: r.Kind, Connected: true, BatterySource: r.Source, Note: r.Note}
		if r.Battery != nil {
			d.BatteryPercent = percent(*r.Battery)
		}
		if d.BatteryPercent == nil {
			d.BatterySource = ""
			if d.Note == "" {
				d.Note = "系统未提供电量"
			}
		}
		devices = append(devices, d)
	}
	return devices, nil
}
