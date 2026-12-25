//go:build unix

package inputbox

import (
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/term"
)

func nativeTakeRaw() (func(), error) {
	fd := int(os.Stdin.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	return func() { _ = term.Restore(fd, state) }, nil
}

func nativeResizeWatcher() func() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGWINCH)
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-ch:
				Resizing()
			case <-stop:
				signal.Stop(ch)
				return
			}
		}
	}()
	return func() { close(stop) }
}
