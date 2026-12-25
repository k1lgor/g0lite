//go:build linux || darwin

package terminal

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	scriptExt = ".sh"
	eol       = "\n"
)

// defaultSpawn returns the bash command and environment whose prompt is
// `marker`, the exit code and `]`.
func defaultSpawn(marker string) SpawnSpec {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	env["PS1"] = marker + "$?]"
	env["PS2"] = ""
	env["HISTFILE"] = "/dev/null"
	env["PAGER"] = "cat"
	env["GIT_PAGER"] = "cat"
	return SpawnSpec{
		Argv: []string{"bash", "--noprofile", "--norc", "--noediting"},
		Env:  env,
	}
}

func scriptBytes(command string) []byte {
	return []byte(command + "\n")
}

func dotSourceCommand(path string) string {
	return ". " + shlexQuote(path)
}

// echoExpectation is empty on Unix: the pseudo-terminal has ECHO off.
func echoExpectation(text string) string { return "" }

func envList(env map[string]string) []string {
	if env == nil {
		return os.Environ()
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

type platformShell struct {
	pid    int
	master int

	exitCh chan int
	exitMu sync.Mutex
	code   *int

	writeMu sync.Mutex
	closed  atomic.Bool
	done    chan struct{}
}

func startPlatformShell(spec SpawnSpec, marker string, isDefault bool, onData func([]byte)) (*platformShell, error) {
	if len(spec.Argv) == 0 || spec.Argv[0] == "" {
		return nil, fmt.Errorf("terminal: spawn has no command")
	}
	master, slaveFile, err := openPlatformPTY()
	if err != nil {
		return nil, err
	}
	cleanupMaster := true
	defer func() {
		if cleanupMaster {
			_ = unix.Close(master)
		}
	}()
	cleanupSlave := true
	defer func() {
		if cleanupSlave {
			_ = slaveFile.Close()
		}
	}()

	cmd := exec.Command(spec.Argv[0], spec.Argv[1:]...)
	cmd.Env = envList(spec.Env)
	// All three standard streams are the pseudo-terminal slave; the child
	// becomes a session leader with the slave as its controlling terminal.
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slaveFile, slaveFile, slaveFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("terminal: start %s: %w", spec.Argv[0], err)
	}
	// The child holds its own copy of the slave now.
	_ = slaveFile.Close()
	cleanupSlave = false
	if err := unix.SetNonblock(master, true); err != nil {
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("terminal: nonblocking pty: %w", err)
	}

	p := &platformShell{
		pid:    cmd.Process.Pid,
		master: master,
		exitCh: make(chan int, 1),
		done:   make(chan struct{}),
	}
	cleanupMaster = false
	go func() {
		err := cmd.Wait()
		p.exitCh <- waitCode(cmd, err)
	}()
	go p.readLoop(onData)
	return p, nil
}

func waitCode(cmd *exec.Cmd, err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok {
			if ws.Exited() {
				return ws.ExitStatus()
			}
			if ws.Signaled() {
				return -int(ws.Signal())
			}
		}
		return ee.ExitCode()
	}
	return -1
}

func (p *platformShell) readLoop(onData func([]byte)) {
	defer close(p.done)
	buf := make([]byte, 65536)
	fds := []unix.PollFd{{Fd: int32(p.master), Events: unix.POLLIN}}
	for {
		if p.closed.Load() {
			return
		}
		fds[0].Revents = 0
		n, err := unix.Poll(fds, 50)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return
		}
		if n == 0 {
			continue
		}
		rev := fds[0].Revents
		if rev&(unix.POLLIN|unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) == 0 {
			continue
		}
		nr, rerr := unix.Read(p.master, buf)
		if nr > 0 {
			onData(buf[:nr])
			continue
		}
		if nr == 0 && rerr == nil {
			return
		}
		if rerr != nil {
			if errors.Is(rerr, unix.EINTR) {
				continue
			}
			if errors.Is(rerr, unix.EAGAIN) {
				if rev&(unix.POLLHUP|unix.POLLERR) != 0 {
					time.Sleep(time.Millisecond)
				}
				continue
			}
			return // EIO: the slave side is gone (the shell and all it started)
		}
	}
}

// runScript runs a script file in the shell by typing a dot-source line;
// whatever the script changes in the shell stays.
func (p *platformShell) runScript(path string) error {
	return p.write([]byte(dotSourceCommand(path) + eol))
}

func (p *platformShell) write(data []byte) error {
	if p.closed.Load() {
		return fmt.Errorf("write: bad file descriptor")
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	for len(data) > 0 {
		if p.closed.Load() {
			return fmt.Errorf("write: bad file descriptor")
		}
		n, err := unix.Write(p.master, data)
		if n > 0 {
			data = data[n:]
		}
		if err == nil {
			if n == 0 {
				fds := []unix.PollFd{{Fd: int32(p.master), Events: unix.POLLOUT}}
				_, _ = unix.Poll(fds, 50)
			}
			continue
		}
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EWOULDBLOCK) {
			fds := []unix.PollFd{{Fd: int32(p.master), Events: unix.POLLOUT}}
			if _, perr := unix.Poll(fds, 50); perr != nil && !errors.Is(perr, unix.EINTR) {
				return perr
			}
			continue
		}
		return err
	}
	return nil
}

func (p *platformShell) exited() (int, bool) {
	p.exitMu.Lock()
	defer p.exitMu.Unlock()
	if p.code != nil {
		return *p.code, true
	}
	select {
	case c := <-p.exitCh:
		p.code = &c
		return c, true
	default:
		return 0, false
	}
}

func (p *platformShell) close() {
	if p.closed.Swap(true) {
		return
	}
	// The foreground job (often bash's own group) is told to hang up after
	// the shell is gone, since a shell waiting on a command may not pass it on.
	job, _ := unix.IoctlGetInt(p.master, unix.TIOCGPGRP)
	for _, sig := range []unix.Signal{unix.SIGHUP, unix.SIGKILL} {
		for i := 0; i < 20; i++ {
			if _, ok := p.exited(); ok {
				break
			}
			_ = unix.Kill(p.pid, sig)
			time.Sleep(50 * time.Millisecond)
		}
	}
	if job > 0 {
		_ = unix.Kill(-job, unix.SIGHUP)
	}
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
	}
	p.writeMu.Lock()
	_ = unix.Close(p.master)
	p.writeMu.Unlock()
}
