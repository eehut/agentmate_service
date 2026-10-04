package install

import (
	"context"
	"io"
	"os"
	"time"
)

func platformService(home, executable string) (serviceSpec, error) {
	return darwinService(home, executable, os.Getuid()), nil
}

func configureProxyPlatform(home, executable, config string, output io.Writer) error {
	spec := darwinServiceMode(home, executable, os.Getuid(), "proxy", config)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return configureService(ctx, spec, runServiceCommand, output)
}
