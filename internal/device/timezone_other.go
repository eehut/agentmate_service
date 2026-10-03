//go:build !darwin && !linux

package device

func readSystemTimezone() ([]byte, error) { return nil, nil }
