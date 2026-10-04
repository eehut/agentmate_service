//go:build !darwin && !linux && !windows

package install

import (
	"fmt"
	"runtime"
)

func platformService(home, executable string) (serviceSpec, error) {
	return serviceSpec{}, fmt.Errorf("user service autostart is unsupported on %s", runtime.GOOS)
}
