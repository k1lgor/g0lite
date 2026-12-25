// Package pipe ports the bundled g0lite pipe plugin: one isolated, steerable
// turn over JSON lines on standard input and output.
//
// Standard output is protocol only; everything the user or a tool prints goes
// to standard error. Events written to the protocol are:
//
//	{"session":"<id>"}        once, when the pipe is ready
//	{"code":0}                after a message is accepted (or a command's reply)
//	{"output":...,"code":...} replies of session commands
//	{"delta":"..."}           streamed pieces of a reply
//	{"assistant":"..."}       a complete reply
//	{"tool":"..."}            the next tool action
//	{"done":true}             the turn ended well
//	{"error":"..."}           the turn failed or was interrupted
//
// Hooks and command:
//
//	pipe                         command; --check writes "g0lite pipe 1"
//	extensions.agent.stream      after; delta
//	extensions.agent.say         after; assistant
//	extensions.tools.start       after; tool
//	extensions.progress.begin    before; suppressed while the pipe is active
//	extensions.input.echo        before; suppressed (progress.go does not
//	                             invoke progress.begin yet)
//	core.kernel.answered         before; suppressed
//	core.ui.read                 before; suppressed
package pipe

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"sync"

	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/kernel"
	"github.com/k1lgor/g0lite/internal/sessioncore"
	"github.com/k1lgor/g0lite/internal/sessionipc"
	"github.com/k1lgor/g0lite/internal/sessionstate"
	"github.com/k1lgor/g0lite/internal/tool"
	"github.com/k1lgor/g0lite/internal/ui"
)

var (
	mu         sync.Mutex
	output     *sink
	registered bool
)

// sink serializes protocol lines to the pipe's real stdout.
type sink struct {
	mu     sync.Mutex
	w      io.Writer
	closed bool
}

func (s *sink) write(event any) {
	line := chat.Line(event)
	if line == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.w == nil {
		return
	}
	_, _ = io.WriteString(s.w, line)
}

func (s *sink) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

func currentSink() *sink {
	mu.Lock()
	defer mu.Unlock()
	return output
}

func setSink(s *sink) {
	mu.Lock()
	old := output
	output = s
	mu.Unlock()
	if old != nil && old != s {
		old.close()
	}
}

// write sends an event when the pipe is active.
func write(event any) {
	if s := currentSink(); s != nil {
		s.write(event)
	}
}

// Reset clears the active pipe output (for tests).
func Reset() {
	setSink(nil)
}

func resetForTest() {
	Reset()
	mu.Lock()
	registered = false
	mu.Unlock()
}

// Register installs the pipe command and its hooks. It is idempotent.
func Register() {
	mu.Lock()
	if registered {
		mu.Unlock()
		return
	}
	registered = true
	mu.Unlock()
	command.Register(command.Command{
		Name:        "pipe",
		Description: "One steerable turn over JSON lines: --isolated [resume <id>] pipe",
		Run:         pipeCommand,
	})
	hook.After("extensions.agent.stream", 0, streamed)
	hook.After("extensions.agent.say", 0, said)
	hook.After("extensions.tools.start", 0, started)
	hook.Before("extensions.progress.begin", 0, suppressed)
	hook.Before("extensions.input.echo", 0, suppressed)
	hook.Before("core.kernel.answered", 0, suppressed)
	hook.Before("core.ui.read", 0, suppressed)
}

func suppressed(c *hook.Call) {
	if currentSink() != nil {
		c.SetResult(nil)
	}
}

func streamed(c *hook.Call) {
	if currentSink() == nil || len(c.Args) == 0 {
		return
	}
	text, _ := c.Args[0].(string)
	write(map[string]any{"delta": text})
}

func said(c *hook.Call) {
	if currentSink() == nil || len(c.Args) == 0 {
		return
	}
	text, _ := c.Args[0].(string)
	write(map[string]any{"assistant": text})
}

func started(c *hook.Call) {
	if currentSink() == nil {
		return
	}
	step, _ := c.Result.(*tool.Step)
	if step == nil {
		return
	}
	write(map[string]any{"tool": step.Text})
}

type pipeRequest struct {
	msg sessionipc.Message
	err error
}

// readRequests reads JSON request objects from r and sends them to out until
// EOF, an error, or stop.
func readRequests(r io.Reader, out chan<- pipeRequest, stop <-chan struct{}) {
	defer close(out)
	reader := bufio.NewReaderSize(r, 64*1024)
	for {
		msg, err := sessionipc.ReadMessage(reader)
		var item pipeRequest
		if err != nil {
			if errors.Is(err, io.EOF) {
				return
			}
			item.err = err
		} else {
			item.msg = msg
		}
		select {
		case out <- item:
		case <-stop:
			return
		}
		if err != nil {
			return
		}
	}
}

func typeName(err error) string {
	t := reflect.TypeOf(err)
	if t == nil {
		return "Exception"
	}
	if t.Name() != "" {
		return t.Name()
	}
	return t.String()
}

func pipeCommand(args string) (int, error) {
	args = strings.TrimSpace(args)
	if args == "--check" {
		ui.Write("g0lite pipe 1", false, "\n", "")
		return 0, nil
	}
	if !chat.Isolated() || ui.StdinIsTTY() || sessionstate.Captured() || currentSink() != nil {
		return 1, errors.New("Use --isolated [resume <id>] pipe with piped input")
	}
	ctx := context.Background()
	proto := os.Stdout
	os.Stdout = os.Stderr
	ui.Terminal = os.Stderr // ui.Terminal captured os.Stdout at init
	s := &sink{w: proto}
	setSink(s)
	defer func() {
		setSink(nil)
		os.Stdout = proto
	}()
	if !sessionstate.ServerActive() {
		if err := kernel.Start(ctx); err != nil {
			return 1, err
		}
	}
	s.write(map[string]any{"session": chat.ID()})
	return runPipe(ctx, s)
}

func runPipe(ctx context.Context, s *sink) (int, error) {
	lines := make(chan pipeRequest)
	stop := make(chan struct{})
	defer close(stop)
	go readRequests(os.Stdin, lines, stop)

	var (
		active     bool
		turnDone   <-chan struct{}
		turnResult <-chan error
		turnCancel context.CancelFunc
	)
	defer func() {
		if active && turnCancel != nil {
			turnCancel()
		}
	}()

	finishTurn := func() int {
		var rerr error
		if turnDone != nil {
			select {
			case <-turnDone:
			case <-ctx.Done():
				s.write(map[string]any{"error": "Interrupted"})
				active = false
				return 0
			}
		}
		if turnResult != nil {
			select {
			case rerr = <-turnResult:
			default:
			}
		}
		active = false
		if rerr != nil {
			message := rerr.Error()
			if errors.Is(rerr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
				message = "Interrupted"
			} else if message == "" {
				message = typeName(rerr)
			}
			s.write(map[string]any{"error": message})
			return 0
		}
		s.write(map[string]any{"done": true})
		return 0
	}

	for {
		if active {
			// A finished turn wins over a line that arrived meanwhile.
			select {
			case <-turnDone:
				return finishTurn(), nil
			default:
			}
			select {
			case <-ctx.Done():
				s.write(map[string]any{"error": "Interrupted"})
				return 0, nil
			case <-turnDone:
				return finishTurn(), nil
			case item, ok := <-lines:
				if !ok {
					return finishTurn(), nil
				}
				if item.err != nil {
					s.write(map[string]any{"error": item.err.Error()})
					return 0, nil
				}
				sessioncore.Handle(ctx, item.msg, func(m sessionipc.Message) error {
					s.write(m)
					return nil
				})
			}
			continue
		}

		select {
		case <-ctx.Done():
			s.write(map[string]any{"error": "Interrupted"})
			return 0, nil
		case item, ok := <-lines:
			if !ok {
				return 0, nil
			}
			if item.err != nil {
				s.write(map[string]any{"error": item.err.Error()})
				return 0, nil
			}
			request := item.msg
			if raw, has := request["message"]; has {
				text, ok := raw.(string)
				if !ok {
					s.write(map[string]any{"error": "The message must be a string"})
					return 0, nil
				}
				done, cancel, result, err := kernel.Answer(ctx, text, true)
				if err != nil {
					message := err.Error()
					if errors.Is(err, context.Canceled) {
						message = "Interrupted"
					} else if message == "" {
						message = typeName(err)
					}
					s.write(map[string]any{"error": message})
					return 0, nil
				}
				s.write(map[string]any{"code": 0})
				if done == nil {
					s.write(map[string]any{"done": true})
					return 0, nil
				}
				active = true
				turnDone = done
				turnResult = result
				turnCancel = cancel
				continue
			}
			sessioncore.Handle(ctx, request, func(m sessionipc.Message) error {
				s.write(m)
				return nil
			})
		}
	}
}
