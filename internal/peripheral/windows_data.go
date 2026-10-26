package peripheral

import (
	"encoding/json"
	"fmt"
	"strings"
)

type windowsWinRTRecord struct {
	Address   string `json:"address"`
	Name      string `json:"name"`
	Connected bool   `json:"connected"`
	Battery   *int   `json:"battery"`
	Source    string `json:"source"`
	Note      string `json:"note"`
}

type windowsPnpRecord struct {
	Address string `json:"address"`
	Kind    string `json:"kind"`
	Battery *int   `json:"battery"`
}

// Windows uses the Bluetooth device address, not a friendly name or OS device path,
// for deduplication and for joining the WinRT and PnP result sets.
func mergeWindows(winrtData, pnpData []byte) ([]Device, error) {
	var winrtRecords []windowsWinRTRecord
	if err := json.Unmarshal(winrtData, &winrtRecords); err != nil {
		return nil, fmt.Errorf("decode Windows Bluetooth devices: %w", err)
	}
	pnpByAddress := map[string]windowsPnpRecord{}
	if len(pnpData) > 0 {
		var pnpRecords []windowsPnpRecord
		// A malformed PnP payload is not fatal: kind and cached battery are best-effort
		// enrichment over the WinRT scan, matching how scanner_windows.go treats a
		// failed PnP process.
		if err := json.Unmarshal(pnpData, &pnpRecords); err == nil {
			for _, r := range pnpRecords {
				pnpByAddress[strings.ToLower(r.Address)] = r
			}
		}
	}

	devices := make([]Device, 0, len(winrtRecords))
	seen := map[string]bool{}
	for _, r := range winrtRecords {
		if !r.Connected || r.Address == "" {
			continue
		}
		address := strings.ToLower(r.Address)
		if seen[address] {
			continue
		}
		seen[address] = true
		battery := r.Battery
		source := r.Source
		kind := ""
		if pnp, ok := pnpByAddress[address]; ok {
			kind = pnp.Kind
			if battery == nil && pnp.Battery != nil {
				battery = pnp.Battery
				source = "windows-system"
			}
		}
		if !validKind(kind) {
			kind = windowsKindFromName(r.Name)
		}
		if !validKind(kind) {
			continue
		}
		d := Device{ID: deviceID("windows", address), Name: r.Name, Kind: kind, Connected: true, BatterySource: source, Note: r.Note}
		if battery != nil {
			d.BatteryPercent = percent(*battery)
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

func windowsKindFromName(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "keyboard"):
		return "keyboard"
	case strings.Contains(lower, "mouse"):
		return "mouse"
	}
	return ""
}
