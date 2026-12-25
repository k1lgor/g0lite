//go:build linux

package terminal

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// openPlatformPTY opens a Linux pseudo-terminal pair:
// /dev/ptmx, unlock it, find its /dev/pts/N slave, set 80x25 and no echo.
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
	if err := unix.IoctlSetPointerInt(master, unix.TIOCSPTLCK, 0); err != nil {
		return -1, nil, fmt.Errorf("terminal: unlock pty: %w", err)
	}
	ptn, err := unix.IoctlGetInt(master, unix.TIOCGPTN)
	if err != nil {
		return -1, nil, fmt.Errorf("terminal: pty number: %w", err)
	}
	slavePath := fmt.Sprintf("/dev/pts/%d", ptn)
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
	term, err := unix.IoctlGetTermios(slaveFd, unix.TCGETS)
	if err != nil {
		return -1, nil, fmt.Errorf("terminal: tcgetattr: %w", err)
	}
	term.Lflag &^= unix.ECHO // what is typed is not printed back
	if err := unix.IoctlSetTermios(slaveFd, unix.TCSETS, term); err != nil {
		return -1, nil, fmt.Errorf("terminal: tcsetattr: %w", err)
	}
	slaveOK, ok = true, true
	return master, slave, nil
}
