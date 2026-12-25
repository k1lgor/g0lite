//go:build darwin

package terminal

import (
	"bytes"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// openPlatformPTY opens a macOS pseudo-terminal pair: /dev/ptmx, grant and
// unlock the slave, ask its path with TIOCPTYGNAME, set 80x25 and no echo.
func openPlatformPTY() (master int, slave *os.File, err error) {
	master, err = unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, nil, fmt.Errorf("terminal: open /dev/ptmx: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = unix.Close(master)
		}
	}()
	if err := unix.IoctlSetPointerInt(master, unix.TIOCPTYGRANT, 0); err != nil {
		return -1, nil, fmt.Errorf("terminal: grant pty: %w", err)
	}
	if err := unix.IoctlSetPointerInt(master, unix.TIOCPTYUNLK, 0); err != nil {
		return -1, nil, fmt.Errorf("terminal: unlock pty: %w", err)
	}
	var nameBuf [128]byte
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(master), uintptr(unix.TIOCPTYGNAME), uintptr(unsafe.Pointer(&nameBuf[0]))); errno != 0 {
		return -1, nil, fmt.Errorf("terminal: pty name: %w", errno)
	}
	end := bytes.IndexByte(nameBuf[:], 0)
	if end < 0 {
		end = len(nameBuf)
	}
	slavePath := string(nameBuf[:end])
	if slavePath == "" {
		return -1, nil, fmt.Errorf("terminal: pty name is empty")
	}
	slaveFd, err := unix.Open(slavePath, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, nil, fmt.Errorf("terminal: open %s: %w", slavePath, err)
	}
	slave = os.NewFile(uintptr(slaveFd), slavePath)
	slaveOK := false
	defer func() {
		if !slaveOK {
			_ = slave.Close()
		}
	}()
	if err := unix.IoctlSetWinsize(slaveFd, unix.TIOCSWINSZ, &unix.Winsize{Row: 25, Col: 80}); err != nil {
		_ = unix.IoctlSetWinsize(master, unix.TIOCSWINSZ, &unix.Winsize{Row: 25, Col: 80})
	}
	term, err := unix.IoctlGetTermios(slaveFd, unix.TIOCGETA)
	if err != nil {
		return -1, nil, fmt.Errorf("terminal: tcgetattr: %w", err)
	}
	term.Lflag &^= unix.ECHO // what is typed is not printed back
	if err := unix.IoctlSetTermios(slaveFd, unix.TIOCSETA, term); err != nil {
		return -1, nil, fmt.Errorf("terminal: tcsetattr: %w", err)
	}
	slaveOK, ok = true, true
	return master, slave, nil
}
