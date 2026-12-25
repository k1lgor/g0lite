//go:build !windows

package sessionipc

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

const (
	probeTimeout = 500 * time.Millisecond
	dialTimeout  = 5 * time.Second
	// maxUnixPath is the sun_path limit including the terminating NUL.
	maxUnixPath = 107
)

func folderPath() string {
	return filepath.Join("/tmp", fmt.Sprintf("g0lite-%d-%s", os.Geteuid(), instanceHash()))
}

func ensureFolder() (string, error) {
	path := folderPath()
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if err := RejectSymlinkAndOwnership(path); err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("Unsafe session directory: %s", path)
	}
	return path, nil
}

// RejectSymlinkAndOwnership rejects a symlink, a path owned by another user,
// and non-private modes: a directory must be exactly 0700, any other endpoint
// must have no group or other permissions (sockets are 0600).
func RejectSymlinkAndOwnership(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("Unsafe session path (symlink): %s", path)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("Unsafe session path: %s", path)
	}
	if info.IsDir() {
		if int(st.Uid) != os.Geteuid() || info.Mode().Perm() != 0o700 ||
			info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			return fmt.Errorf("Unsafe session directory: %s", path)
		}
		return nil
	}
	if int(st.Uid) != os.Geteuid() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("Unsafe session path: %s", path)
	}
	return nil
}

type unixListener struct {
	ln   *net.UnixListener
	path string
	once sync.Once
	err  error
}

func bindPath(id, path string) (Listener, error) {
	if len(path) > maxUnixPath {
		return nil, fmt.Errorf("Session socket path too long: %s", path)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	ln.SetUnlinkOnClose(true)
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(path)
		return nil, err
	}
	if err := RejectSymlinkAndOwnership(path); err != nil {
		_ = ln.Close()
		_ = os.Remove(path)
		return nil, err
	}
	return &unixListener{ln: ln, path: path}, nil
}

func (l *unixListener) Accept() (Conn, error) {
	conn, err := l.ln.AcceptUnix()
	if err != nil {
		return nil, err
	}
	return conn, nil
}

func (l *unixListener) Close() error {
	l.once.Do(func() {
		l.err = l.ln.Close()
		if err := os.Remove(l.path); err != nil && !errors.Is(err, os.ErrNotExist) && l.err == nil {
			l.err = err
		}
	})
	return l.err
}

func (l *unixListener) Addr() string {
	return l.path
}

func removeStalePath(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("Unsafe session path (symlink): %s", path)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("Unsafe session path: %s", path)
	}
	if info.IsDir() {
		return fmt.Errorf("Unsafe session path: %s", path)
	}
	err = os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func probePath(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	if info.IsDir() {
		return false
	}
	if err := RejectSymlinkAndOwnership(path); err != nil {
		return false
	}
	conn, err := net.DialTimeout("unix", path, probeTimeout)
	if err == nil {
		_ = conn.Close()
		return true
	}
	if errors.Is(err, syscall.ENOENT) {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		_ = os.Remove(path)
		return false
	}
	// A full queue is still a live session, as the original's BlockingIOError.
	if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK) ||
		errors.Is(err, syscall.EINPROGRESS) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	return false
}

func connectPath(path string) (Conn, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("Unsafe session path: %s", path)
	}
	if err := RejectSymlinkAndOwnership(path); err != nil {
		return nil, err
	}
	conn, err := net.DialTimeout("unix", path, dialTimeout)
	if err != nil {
		return nil, err
	}
	return conn, nil
}
