package update

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

type runner func(context.Context, string, ...string) (string, error)

func run(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s failed: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}
func waitStopped(ctx context.Context, query func(context.Context) (int, error)) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		pid, err := query(ctx)
		if err != nil {
			return err
		}
		if pid == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("service did not stop")
		case <-time.After(100 * time.Millisecond):
		}
	}
}
