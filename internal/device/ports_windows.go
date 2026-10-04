package device

import (
	"go.bug.st/serial/enumerator"
	"strings"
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
		if p.IsUSB && strings.EqualFold(p.VID, "1A86") && strings.HasPrefix(strings.ToUpper(p.Name), "COM") {
			ports = append(ports, p.Name)
		}
	}
	return ports, nil
}
