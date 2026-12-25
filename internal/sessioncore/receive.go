// Package sessioncore runs one session message from outside a session: an
// extension message first, otherwise a command whose output is captured for the
// caller, as g0lite's extensions/session.py receive does.
package sessioncore

import (
	"context"
	"fmt"
	"sync"

	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/sessionipc"
	"github.com/k1lgor/g0lite/internal/sessionstate"
	"github.com/k1lgor/g0lite/internal/ui"
)

var capMu sync.Mutex

// Handle processes one protocol message. reply may be called more than once
// and from another goroutine.
func Handle(ctx context.Context, msg sessionipc.Message, reply func(sessionipc.Message) error) {
	if ctx == nil {
		ctx = context.Background()
	}
	_, _ = hook.DoCtx(ctx, "extensions.session.receive", []any{msg, reply}, func(c *hook.Call) error {
		if _, hasType := msg["type"]; hasType {
			return nil
		}
		cmdText, _ := msg["command"].(string)
		capMu.Lock()
		defer capMu.Unlock()
		buf := sessionstate.Begin()
		code := 0
		func() {
			defer func() {
				if r := recover(); r != nil {
					buf.Append(fmt.Sprintf("Error: %v\n", r))
					code = 1
				}
			}()
			res, err := command.Run(cmdText)
			if err != nil {
				buf.Append("Error: " + err.Error() + "\n")
				code = 1
			} else {
				code = res
			}
		}()
		output := sessionstate.End(buf)
		if err := reply(sessionipc.Message{"output": output, "code": code}); err != nil {
			return err
		}
		inputbox.Refresh()
		return nil
	})
}

var _ = ui.MARK
