//go:build windows

package inputbox

import (
	"os"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/term"
)

func enableVT(f *os.File) func() {
	if f == nil {
		return func() {}
	}
	h := windows.Handle(f.Fd())
	var mode uint32
	if err := windows.GetConsoleMode(h, &mode); err != nil {
		return func() {}
	}
	if err := windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING); err != nil {
		return func() {}
	}
	return func() { _ = windows.SetConsoleMode(h, mode) }
}

func nativeTakeRaw() (func(), error) {
	fd := int(os.Stdin.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	restoreOut := enableVT(os.Stdout)
	restoreErr := enableVT(os.Stderr)
	return func() {
		_ = term.Restore(fd, state)
		restoreOut()
		restoreErr()
	}, nil
}

// nativeResizeWatcher polls the console size, since Windows has no SIGWINCH.
func nativeResizeWatcher() func() {
	stop := make(chan struct{})
	go func() {
		w, h := terminalSize()
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				nw, nh := terminalSize()
				if nw != w || nh != h {
					w, h = nw, nh
					Resizing()
				}
			}
		}
	}()
	return func() { close(stop) }
}
