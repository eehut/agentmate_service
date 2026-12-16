//go:build !darwin && !linux && !windows

package device

import "log/slog"

func NewSystemBLECentral(*slog.Logger) BLECentral {
	return unsupportedBLECentral{}
}
