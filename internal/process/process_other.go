//go:build !linux && !darwin && !windows

package process

import "os"

func discoverByCWD(string, string) (Identity, bool) { return Identity{}, false }

func details(int) (int, string, string, error) { return 0, "", "", os.ErrNotExist }
