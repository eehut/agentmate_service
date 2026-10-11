//go:build !darwin && !linux && !windows

package update

import (
	"context"
	"fmt"
)

type platform struct{}

func newPlatform(string, string) Service { return &platform{} }
func (*platform) Managed(context.Context, int) error {
	return fmt.Errorf("unsupported update platform")
}
func (*platform) Stop(context.Context) error  { return fmt.Errorf("unsupported update platform") }
func (*platform) Start(context.Context) error { return fmt.Errorf("unsupported update platform") }
func (*platform) Running(context.Context) (int, error) {
	return 0, fmt.Errorf("unsupported update platform")
}
func (*platform) Launch(context.Context, string, string) error {
	return fmt.Errorf("unsupported update platform")
}
func (*platform) Cleanup(context.Context, string) error { return nil }
