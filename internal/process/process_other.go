//go:build !linux && !darwin

package process

import "os"

func details(int) (int, string, string, error) { return 0, "", "", os.ErrNotExist }
