package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/k1lgor/g0lite/internal/agent"
	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/sessioncore"
	"github.com/k1lgor/g0lite/internal/sessionipc"
	"github.com/k1lgor/g0lite/internal/sessionstate"
	"github.com/k1lgor/g0lite/internal/steer"
	"github.com/k1lgor/g0lite/internal/ui"
)

var (
	sessionMu    sync.Mutex
	srvListener  sessionipc.Listener
	srvListening string
	serverOn     bool
)

// Local reports whether what runs now was asked for in the session itself.
func Local() bool {
	if sessionstate.Captured() {
		return false
	}
	return sessionstate.SessionActive() && inputbox.OnTerminal()
}

// ServerActive reports whether this process is listening as a session.
func ServerActive() bool {
	return sessionstate.ServerActive()
}

func captureWrite(c *hook.Call) {
	buf := sessionstate.Active()
	if buf == nil {
		return
	}
	text, _ := c.Args[0].(string)
	end, _ := c.Args[2].(string)
	if end == "" {
		end = "\n"
	}
	buf.Append(ui.MARK.ReplaceAllString(text+end, ""))
	c.SetResult(nil)
}

func noAsking(c *hook.Call) {
	if sessionstate.Captured() {
		c.SetResult(false)
	}
}

func noDialog(c *hook.Call) {
	if sessionstate.Captured() {
		c.SetError(errors.New("This command asks something, which it cannot do from outside the session. Give it arguments."))
	}
}

func handleMessage(msg sessionipc.Message, reply func(sessionipc.Message) error) {
	sessioncore.Handle(context.Background(), msg, reply)
}

func serveHook(c *hook.Call) {
	sessionMu.Lock()
	if serverOn {
		sessionMu.Unlock()
		return
	}
	id := chat.ID()
	if id == "" {
		id = chat.Identifier()
	}
	l := srvListener
	sessionMu.Unlock()
	if l == nil {
		claimed, err := sessionipc.Claim(id)
		if err != nil {
			c.SetError(err)
			return
		}
		sessionMu.Lock()
		if srvListener == nil {
			srvListener = claimed
			srvListening = claimed.Addr()
			l = claimed
		} else {
			l = srvListener
		}
		sessionMu.Unlock()
	}
	sessionMu.Lock()
	if serverOn {
		sessionMu.Unlock()
		return
	}
	serverOn = true
	sessionstate.SetServerActive(true)
	listener := l
	sessionMu.Unlock()

	_ = os.Setenv("G0LITE_SESSION", id)
	_ = os.Setenv("G0LITE", config.Command)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				sessionMu.Lock()
				on := serverOn
				sessionMu.Unlock()
				if !on {
					return
				}
				continue
			}
			go func(conn sessionipc.Conn) {
				_ = sessionipc.ServeConn(conn, handleMessage)
				_ = conn.Close()
			}(conn)
		}
	}()
}

func leaveHook(c *hook.Call) {
	sessionMu.Lock()
	if srvListener != nil {
		_ = srvListener.Close()
	}
	srvListener = nil
	srvListening = ""
	serverOn = false
	sessionstate.SetServerActive(false)
	sessionstate.SetSessionActive(false)
	sessionMu.Unlock()
	_ = os.Unsetenv("G0LITE_SESSION")
}

func inUse(id string, check bool) error {
	cur := chat.ID()
	if id == "" || id == cur {
		return nil
	}
	if check {
		if sessionipc.Probe(id) {
			return fmt.Errorf("The chat %s is open in another session", id)
		}
		return nil
	}
	l, err := sessionipc.Claim(id)
	if err != nil {
		return err
	}
	sessionMu.Lock()
	srvListener = l
	srvListening = l.Addr()
	sessionMu.Unlock()
	return nil
}

func sessionsCommand(args string) (int, error) {
	ids := sessionipc.Running()
	if len(ids) == 0 {
		ui.Write("No running sessions", false, "\n", "")
	} else {
		ui.Write(strings.Join(ids, "\n"), false, "\n", "")
	}
	return 0, nil
}

func registerSession() {
	hook.Before("core.ui.write", -1000, captureWrite)
	hook.Before("extensions.input.asking", 0, noAsking)
	hook.Before("extensions.input.run", 0, noDialog)
	hook.After("core.kernel.start", 10, serveHook)
	hook.After("extensions.chat.end", 0, leaveHook)
	command.Register(command.Command{
		Name:        "sessions",
		Description: "List the running sessions",
		Run:         sessionsCommand,
	})
	chat.InUse = inUse
	agent.IsLocal = Local
	steer.ServerActive = ServerActive
	// The input box installs its reader on ui.Read; set it up for interactive starts.
	_ = context.Background
}

// Listening returns the session endpoint path/address, if any.
func Listening() string {
	sessionMu.Lock()
	defer sessionMu.Unlock()
	return srvListening
}
