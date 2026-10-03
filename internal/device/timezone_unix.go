//go:build darwin || linux

package device

import "os"

func readSystemTimezone() ([]byte, error) { return os.ReadFile("/etc/localtime") }
