//go:build darwin && !cgo

package device

import "log/slog"

func NewSystemBLECentral(*slog.Logger) BLECentral {
	return unsupportedBLECentral{}
}
