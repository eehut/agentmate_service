//go:build darwin && cgo

package device

import (
	"strings"

	"go.bug.st/serial/enumerator"
)

func discoverPorts(explicit []string) ([]string, error) {
	if len(explicit) > 0 {
		return explicit, nil
	}
	details, err := enumerator.GetDetailedPortsList()
	if err != nil {
		return nil, err
	}
	var ports []string
	for _, p := range details {
		if p.IsUSB && strings.EqualFold(p.VID, "1A86") && strings.HasPrefix(p.Name, "/dev/cu.") {
			ports = append(ports, p.Name)
		}
	}
	return ports, nil
}
