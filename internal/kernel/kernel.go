// Package kernel serializes turns and dispatches input: /commands go to the
// command registry, anything else is a message to the agent. The work itself
// lives in extensions/hooks.
package kernel

import (
	"context"
	"strings"
	"sync"

	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/ui"
)

type turnState struct {
	cancel context.CancelFunc
	done   chan struct{}
	result chan error
}

var (
	mu          sync.Mutex
	answerMu    sync.Mutex
	current     *turnState
	turnRunning bool
)

// Busy reports whether a message is being answered.
func Busy() bool {
	mu.Lock()
	defer mu.Unlock()
	return turnRunning
}

// TurnDone returns a channel closed when the running turn ends, or nil.
func TurnDone() <-chan struct{} {
	mu.Lock()
	defer mu.Unlock()
	if current == nil {
		return nil
	}
	return current.done
}

// CancelTurn interrupts the answer being made, if any.
func CancelTurn() {
	mu.Lock()
	cancel := context.CancelFunc(nil)
	if current != nil {
		cancel = current.cancel
	}
	mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Handle dispatches one input: /command or a message.
func Handle(ctx context.Context, text string) error {
	if strings.HasPrefix(text, "/") {
		_, err := command.Run(text)
		return err
	}
	_, err := hook.DoCtx(ctx, "core.kernel.message", []any{text}, func(c *hook.Call) error {
		c.SetResult(nil)
		return nil
	})
	return err
}

// Attempt handles one input; what it raises is written as an error and the session goes on.
func Attempt(ctx context.Context, text string) {
	if err := Handle(ctx, text); err != nil {
		ui.Fail(err)
	}
}

// Message runs the message hook directly (strict callers handle errors).
func Message(ctx context.Context, text string) error {
	_, err := hook.DoCtx(ctx, "core.kernel.message", []any{text}, func(c *hook.Call) error {
		c.SetResult(nil)
		return nil
	})
	return err
}

// Answer serializes turns and starts one in the background. It waits for any
// previous turn before starting, as g0lite's kernel.answer does. The returned
// channel closes when the turn ends; result receives its error.
func Answer(ctx context.Context, text string, strict bool) (done <-chan struct{}, cancel context.CancelFunc, result <-chan error, err error) {
	answerMu.Lock()
	defer answerMu.Unlock()

	// Wait for any turn already answering.
	for {
		mu.Lock()
		if !turnRunning {
			mu.Unlock()
			break
		}
		prev := current.done
		mu.Unlock()
		select {
		case <-prev:
		case <-ctx.Done():
			return nil, nil, nil, ctx.Err()
		}
	}

	// Before hooks (agent.ready, compact.fit for messages, ...).
	_, herr := hook.DoCtx(ctx, "core.kernel.answer", []any{text, strict}, func(c *hook.Call) error {
		turnCtx, turnCancel := context.WithCancel(ctx)
		st := &turnState{
			cancel: turnCancel,
			done:   make(chan struct{}),
			result: make(chan error, 1),
		}
		mu.Lock()
		current = st
		turnRunning = true
		mu.Unlock()

		go func() {
			var runErr error
			if strict {
				runErr = Message(turnCtx, text)
			} else {
				Attempt(turnCtx, text)
			}
			st.result <- runErr
			close(st.result)
			mu.Lock()
			turnRunning = false
			if current == st {
				current = st
			}
			mu.Unlock()
			turnCancel()
			close(st.done)
			_, _ = hook.Do("core.kernel.answered", nil, func(c *hook.Call) error {
				c.SetResult(nil)
				return nil
			})
		}()
		return nil
	})
	if herr != nil {
		return nil, nil, nil, herr
	}
	mu.Lock()
	st := current
	mu.Unlock()
	if st == nil {
		return nil, nil, nil, nil
	}
	return st.done, st.cancel, st.result, nil
}

// AnswerWait runs a turn and waits until it ends, returning its error.
func AnswerWait(ctx context.Context, text string, strict bool) error {
	done, _, result, err := Answer(ctx, text, strict)
	if err != nil || done == nil {
		return err
	}
	select {
	case <-done:
		select {
		case rerr := <-result:
			return rerr
		default:
			return nil
		}
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Start runs the session start hook (chat, header, session serve, state).
func Start(ctx context.Context) error {
	_, err := hook.DoCtx(ctx, "core.kernel.start", nil, func(c *hook.Call) error {
		c.SetResult(nil)
		return nil
	})
	return err
}

// Session starts the interactive session and reads inputs until EOF.
func Session(ctx context.Context) error {
	if err := Start(ctx); err != nil {
		return err
	}
	interactive := ui.Reader != nil || ui.StdinIsTTY()
	for {
		text, ok, err := ui.Read(ctx)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		if strings.HasPrefix(text, "/") {
			Attempt(ctx, text)
			continue
		}
		if interactive {
			if _, _, _, err := Answer(ctx, text, false); err != nil {
				ui.Fail(err)
			}
		} else {
			Attempt(ctx, text)
		}
	}
}

// Run handles argv like kernel.run: with arguments run one command (exit code),
// without arguments run the interactive session.
func Run(ctx context.Context, argv []string) (int, error) {
	if len(argv) == 0 {
		if err := Session(ctx); err != nil {
			return 1, err
		}
		return 0, nil
	}
	code, err := command.Run(strings.Join(argv, " "))
	if err != nil {
		ui.Fail(err)
		return 1, nil
	}
	return code, nil
}
