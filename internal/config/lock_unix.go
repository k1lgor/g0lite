//go:build !windows

package config

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// fileLock serializes cross-process edits on the instance home.
type fileLock struct{ f *os.File }

func lockHome() (*fileLock, error) {
	if err := os.MkdirAll(Home, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(Home, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &fileLock{f: f}, nil
}

func (l *fileLock) unlock() {
	_ = unix.Flock(int(l.f.Fd()), unix.LOCK_UN)
	_ = l.f.Close()
}

// WithLock runs fn holding the instance home's exclusive lock.
func WithLock(fn func() error) error {
	l, err := lockHome()
	if err != nil {
		return err
	}
	defer l.unlock()
	return fn()
}
