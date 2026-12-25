//go:build !windows

package sessionipc

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func uidString() string {
	return strconv.Itoa(os.Geteuid())
}

// makeStale leaves a dead Unix socket behind, like a crashed session.
func makeStale(t *testing.T, id string) string {
	t.Helper()
	path, err := File(id)
	if err != nil {
		t.Fatalf("File: %v", err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatalf("ListenUnix: %v", err)
	}
	ln.SetUnlinkOnClose(false)
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		t.Fatalf("Chmod: %v", err)
	}
	if err := ln.Close(); err != nil {
		t.Fatalf("Close stale listener: %v", err)
	}
	return path
}

func TestUnixFolderAndSocketPrivacy(t *testing.T) {
	setupHome(t)
	folder, err := Folder()
	if err != nil {
		t.Fatalf("Folder: %v", err)
	}
	if folder != filepath.Join("/tmp", "g0lite-"+uidString()+"-"+instanceHash()) {
		t.Fatalf("Folder = %q", folder)
	}
	info, err := os.Lstat(folder)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("folder mode = %o, want 700", info.Mode().Perm())
	}

	l, err := Bind("sock")
	if err != nil {
		t.Fatalf("Bind: %v", err)
	}
	path := l.Addr()
	st, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("Lstat socket: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %o, want 600", st.Mode().Perm())
	}
	if err := RejectSymlinkAndOwnership(path); err != nil {
		t.Fatalf("RejectSymlinkAndOwnership(socket): %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("socket still exists after Close: %v", err)
	}

	// A socket with group permissions is rejected.
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatalf("ListenUnix: %v", err)
	}
	ln.SetUnlinkOnClose(true)
	_ = os.Chmod(path, 0o640)
	if err := RejectSymlinkAndOwnership(path); err == nil {
		t.Fatal("RejectSymlinkAndOwnership accepted a group-readable socket")
	}
	_ = ln.Close()
}

func TestUnixUnsafeFolderRejected(t *testing.T) {
	setupHome(t)
	folder, err := Folder()
	if err != nil {
		t.Fatalf("Folder: %v", err)
	}

	// Wrong mode.
	if err := os.Chmod(folder, 0o755); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	if _, err := Folder(); err == nil {
		t.Fatal("Folder accepted mode 0755")
	}
	if err := os.Chmod(folder, 0o700); err != nil {
		t.Fatalf("Chmod back: %v", err)
	}
	if _, err := Folder(); err != nil {
		t.Fatalf("Folder after restore: %v", err)
	}

	// Symlink in place of the folder.
	if err := os.Remove(folder); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	target := t.TempDir()
	if err := os.Symlink(target, folder); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	defer os.Remove(folder)
	if _, err := Folder(); err == nil {
		t.Fatal("Folder accepted a symlink")
	}
	if err := RejectSymlinkAndOwnership(folder); err == nil {
		t.Fatal("RejectSymlinkAndOwnership accepted a symlink")
	}

	// A non-private regular file is rejected too.
	plain := filepath.Join(target, "plain")
	if err := os.WriteFile(plain, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := RejectSymlinkAndOwnership(plain); err != nil {
		t.Fatalf("RejectSymlinkAndOwnership(0600 file): %v", err)
	}
	if err := os.Chmod(plain, 0o644); err != nil {
		t.Fatalf("Chmod plain: %v", err)
	}
	if err := RejectSymlinkAndOwnership(plain); err == nil {
		t.Fatal("RejectSymlinkAndOwnership accepted a 0644 file")
	}
}
