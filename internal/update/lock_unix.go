//go:build darwin || linux

package update

import (
	"fmt"
	"golang.org/x/sys/unix"
	"os"
)

type fileLock struct{ f *os.File }

func acquire(p string) (*fileLock, error) {
	fd, e := unix.Open(p, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if e != nil {
		return nil, e
	}
	f := os.NewFile(uintptr(fd), p)
	s, e := f.Stat()
	if e != nil || !s.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("invalid update lock")
	}
	if e = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); e != nil {
		f.Close()
		if e == unix.EWOULDBLOCK {
			return nil, ErrConflict
		}
		return nil, e
	}
	return &fileLock{f}, nil
}
func (l *fileLock) Close() error { _ = unix.Flock(int(l.f.Fd()), unix.LOCK_UN); return l.f.Close() }
func replace(a, b string) error  { return os.Rename(a, b) }
