package update

import (
	"agentmate/internal/securestore"
	"errors"
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"time"
)

type fileLock struct {
	f  *os.File
	ov windows.Overlapped
}

func acquire(p string) (*fileLock, error) {
	if s, e := os.Lstat(p); e == nil && !s.Mode().IsRegular() {
		return nil, fmt.Errorf("invalid update lock")
	}
	f, e := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if e = securestore.Protect(p, false); e != nil {
		f.Close()
		return nil, e
	}
	l := &fileLock{f: f}
	e = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &l.ov)
	if e != nil {
		f.Close()
		if errors.Is(e, windows.ERROR_LOCK_VIOLATION) {
			return nil, ErrConflict
		}
		return nil, e
	}
	return l, nil
}
func (l *fileLock) Close() error {
	_ = windows.UnlockFileEx(windows.Handle(l.f.Fd()), 0, 1, 0, &l.ov)
	return l.f.Close()
}
func replace(a, b string) error {
	x, e := windows.UTF16PtrFromString(a)
	if e != nil {
		return e
	}
	y, e := windows.UTF16PtrFromString(b)
	if e != nil {
		return e
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		err := windows.MoveFileEx(x, y, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
		if err == nil {
			return nil
		}
		if (!errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED)) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
}
