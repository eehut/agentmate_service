package install

import (
	"os"
)

func platformService(home, executable string) (serviceSpec, error) {
	return linuxService(home, executable, os.Getenv("XDG_CONFIG_HOME"))
}
