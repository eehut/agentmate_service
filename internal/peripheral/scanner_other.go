//go:build !darwin && !linux && !windows

package peripheral

import (
	"context"
	"errors"
)

type unsupportedScanner struct{}

func newScanner() scanner { return unsupportedScanner{} }
func (unsupportedScanner) Scan(context.Context) ([]Device, error) {
	return nil, errors.New("Bluetooth peripheral collection is unsupported on this platform")
}
