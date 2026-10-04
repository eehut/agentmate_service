//go:build !darwin && !linux && !windows

package install

import (
	"fmt"
	"io"
	"runtime"
)

func platformService(home, executable string) (serviceSpec, error) {
	return serviceSpec{}, fmt.Errorf("user service autostart is unsupported on %s", runtime.GOOS)
}

func configureProxyPlatform(home, executable, config string, output io.Writer) error {
	return fmt.Errorf("proxy autostart unsupported on %s", runtime.GOOS)
}
