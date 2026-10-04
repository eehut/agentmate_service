//go:build !windows

package install

import (
	"fmt"
	"io"
)

func configureWindowsPlatform(string, string, io.Writer) error {
	return fmt.Errorf("Windows autostart is unavailable")
}
