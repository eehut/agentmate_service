//go:build !darwin && !linux && !windows

package device

func discoverPorts(explicit []string) ([]string, error) { return explicit, nil }
