package update

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

type runner func(context.Context, string, ...string) (string, error)

const commandTimeout = 15 * time.Second

func run(ctx context.Context, name string, args ...string) (string, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	out, err := backgroundCommand(ctx, name, args...).CombinedOutput()
	if err != nil {
		// CommandContext can return an ExitError when the deadline killed
		// the child. Preserve both causes and the effective parent budget.
		if cause := ctx.Err(); cause != nil {
			deadline, _ := ctx.Deadline()
			budget := max(0, min(commandTimeout, deadline.Sub(start))).Round(time.Millisecond)
			if !errors.Is(err, cause) {
				err = fmt.Errorf("%w: %w", cause, err)
			}
			err = fmt.Errorf("%w (timeout %s, elapsed %s)", err, budget, time.Since(start).Round(time.Millisecond))
		}
		if diagnostic := strings.TrimSpace(string(out)); diagnostic != "" {
			err = fmt.Errorf("%w: %s", err, diagnostic)
		}
		return "", fmt.Errorf("%s failed: %w", name, err)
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
