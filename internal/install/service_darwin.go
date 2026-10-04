package install

import (
	"os"
)

func platformService(home, executable string) (serviceSpec, error) {
	return darwinService(home, executable, os.Getuid()), nil
}
