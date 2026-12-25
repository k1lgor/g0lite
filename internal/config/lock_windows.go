//go:build windows

package config

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

type fileLock struct{ f *os.File }

func lockHome() (*fileLock, error) {
	if err := os.MkdirAll(Home, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(Home, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	ol := new(windows.Overlapped)
	if err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, ol); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &fileLock{f: f}, nil
}

func (l *fileLock) unlock() {
	ol := new(windows.Overlapped)
	_ = windows.UnlockFileEx(windows.Handle(l.f.Fd()), 0, 1, 0, ol)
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
