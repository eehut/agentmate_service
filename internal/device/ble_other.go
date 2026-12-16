//go:build !darwin

package device

import "log/slog"

func NewSystemBLECentral(*slog.Logger) BLECentral {
	return unsupportedBLECentral{}
}
