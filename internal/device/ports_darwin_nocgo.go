//go:build darwin && !cgo

package device

import "errors"

func discoverPorts(explicit []string) ([]string, error) {
	if len(explicit) > 0 {
		return explicit, nil
	}
	return nil, errors.New("automatic macOS USB discovery requires a build with cgo; use -device-ports")
}
