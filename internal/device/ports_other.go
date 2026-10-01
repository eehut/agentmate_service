//go:build !darwin && !linux

package device

func discoverPorts(explicit []string) ([]string, error) { return explicit, nil }
