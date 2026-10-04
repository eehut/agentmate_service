package install

import (
	"context"
	"io"
	"os"
	"time"
)

func platformService(home, executable string) (serviceSpec, error) {
	return linuxService(home, executable, os.Getenv("XDG_CONFIG_HOME"))
}

func configureProxyPlatform(home, executable, config string, output io.Writer) error {
	spec, err := linuxServiceMode(home, executable, os.Getenv("XDG_CONFIG_HOME"), "proxy", config)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return configureService(ctx, spec, runServiceCommand, output)
}
