//go:build !darwin && !linux && !windows

package update

import "fmt"

type fileLock struct{}

func acquire(string) (*fileLock, error) { return nil, fmt.Errorf("unsupported update platform") }
func (*fileLock) Close() error          { return nil }
func replace(string, string) error      { return fmt.Errorf("unsupported update platform") }
