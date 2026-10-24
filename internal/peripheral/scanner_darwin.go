package peripheral

import (
	"context"
	"fmt"
	"os/exec"
)

type macScanner struct{}

func newScanner() scanner { return macScanner{} }

func (macScanner) Scan(ctx context.Context) ([]Device, error) {
	data, err := exec.CommandContext(ctx, "/usr/sbin/system_profiler", "SPBluetoothDataType", "-json").Output()
	if err != nil {
		return nil, fmt.Errorf("read macOS Bluetooth devices: %w", err)
	}
	rows, err := parseMacProfiler(data)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	native, err := scanMacNative(rows)
	if err != nil {
		// Enumeration still succeeds when native access is denied or not compiled in.
		for i := range rows {
			if rows[i].Battery == nil {
				rows[i].Note = err.Error()
			}
		}
	}
	return mergeMac(rows, native), nil
}
