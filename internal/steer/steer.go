// Package steer handles messages entered while a message is being answered:
// waiting messages join the turn behind its next tool results, queued ones
// run when the turn is done. Also pause/stop/continue and /message.
package steer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/k1lgor/g0lite/internal/agent"
	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/kernel"
	"github.com/k1lgor/g0lite/internal/ui"
)

const Outside = "[Sent to this session from outside, not typed by the user]\n"

var (
	mu      sync.Mutex
	waiting []string
	queued  []string
	paused  chan struct{} // non-nil while a pause is requested; closed when resuming
	askOpen bool          // an Escape stop/pause dialog is opening or open
)

// ServerActive reports whether this process listens as a session (set by app/session).
var ServerActive func() bool

// Waiting returns a copy of messages that join the turn behind its next tool calls.
func Waiting() []string {
	mu.Lock()
	defer mu.Unlock()
	return append([]string{}, waiting...)
}

// Queued returns a copy of messages sent when the turn is done.
func Queued() []string {
	mu.Lock()
	defer mu.Unlock()
	return append([]string{}, queued...)
}

// Paused reports whether a pause is requested.
func Paused() bool {
	mu.Lock()
	defer mu.Unlock()
	return paused != nil
}

func take(list *[]string) []string {
	taken := append([]string{}, (*list)...)
	*list = nil
	return taken
}

// Add sends messages into this turn, not the queue behind it.
func Add(texts ...string) {
	_, _ = hook.Do("extensions.steer.add", []any{texts}, func(c *hook.Call) error {
		mu.Lock()
		waiting = append(waiting, texts...)
		mu.Unlock()
		return nil
	})
}

func hold(c *hook.Call) {
	mu.Lock()
	p := paused
	w := len(waiting) > 0
	mu.Unlock()
	calls, _ := c.Args[0].(bool)
	if p == nil || !(calls || w) {
		return
	}
	agent.State("Paused")
	select {
	case <-p:
	case <-c.Ctx.Done():
		c.SetError(c.Ctx.Err())
	}
}

func join(c *hook.Call) {
	mu.Lock()
	texts := take(&waiting)
	mu.Unlock()
	if len(texts) == 0 {
		return
	}
	for _, text := range texts {
		inputbox.Echo(text)
	}
	prompt, err := config.Prompt("steer")
	if err != nil {
		c.SetError(err)
		return
	}
	var out []string
	switch rows := c.Result.(type) {
	case []string:
		out = append(out, rows...)
	case []any:
		for _, r := range rows {
			if s, ok := r.(string); ok {
				out = append(out, s)
			}
		}
	case nil:
	}
	for _, text := range texts {
		out = append(out, strings.ReplaceAll(strings.TrimSpace(prompt), "{message}", text))
	}
	c.SetResult(out)
}

// Send has a message answered; only interrupt interrupts another answer.
func Send(ctx context.Context, text string, interrupt bool) error {
	_, err := hook.DoCtx(ctx, "extensions.steer.send", []any{text, interrupt}, func(c *hook.Call) error {
		if interrupt && kernel.Busy() {
			done := kernel.TurnDone()
			kernel.CancelTurn()
			if done != nil {
				select {
				case <-done:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
		inputbox.Echo(text)
		return kernel.AnswerWait(ctx, text, false)
	})
	return err
}

func enterHandler(box *inputbox.Box, key string) bool {
	if box.Label != "" {
		return false
	}
	text := strings.TrimSpace(box.TextValue())
	if text == "" || strings.HasPrefix(text, "/") || !kernel.Busy() {
		return false
	}
	if key == "enter" {
		Add(text)
	} else {
		mu.Lock()
		queued = append(queued, text)
		mu.Unlock()
	}
	box.History = append(box.History, text)
	box.Reset()
	return true
}

func moveHandler(box *inputbox.Box, key string) bool {
	text := strings.TrimSpace(box.TextValue())
	switch key {
	case "f2":
		mu.Lock()
		if len(waiting) == 0 {
			mu.Unlock()
			return true
		}
		texts := take(&waiting)
		mu.Unlock()
		_ = chat.Start(func(ctx context.Context) error {
			return Send(ctx, strings.Join(texts, "\n\n"), true)
		})
	case "f4":
		mu.Lock()
		texts := take(&queued)
		mu.Unlock()
		Add(texts...)
	case "f3", "f5":
		if box.Label != "" {
			return true
		}
		mu.Lock()
		var texts []string
		if key == "f3" {
			texts = take(&waiting)
		} else {
			texts = take(&queued)
		}
		mu.Unlock()
		parts := append([]string{}, texts...)
		if text != "" {
			parts = append(parts, text)
		}
		_, n := box.Selection()
		_ = n
		box.Edit(0, len([]rune(box.TextValue())), strings.Join(parts, "\n\n"))
	}
	return true
}

// TogglePause pauses the answer that is being made once its tools are done,
// or lets a paused one go on. Lower wrappers use hook target extensions.steer.pause.
func TogglePause() bool {
	_, _ = hook.Do("extensions.steer.pause", nil, func(c *hook.Call) error {
		togglePauseImpl()
		return nil
	})
	return true
}

func togglePauseImpl() {
	mu.Lock()
	if paused != nil {
		close(paused)
		paused = nil
	} else if kernel.Busy() {
		paused = make(chan struct{})
	}
	mu.Unlock()
}

func pauseHandler(box *inputbox.Box, key string) bool {
	TogglePause()
	return true
}

func stopHandler(box *inputbox.Box, key string) bool {
	if key == "cancel" {
		if box.Label != "" || box.TextValue() != "" || !kernel.Busy() {
			return false
		}
	}
	if kernel.Busy() {
		kernel.CancelTurn()
	}
	return true
}

// PauseNow is the /pause command's pause without resuming an already paused answer.
func PauseNow() error {
	if !kernel.Busy() {
		return errors.New("No message is being answered")
	}
	mu.Lock()
	if paused == nil {
		paused = make(chan struct{})
	}
	mu.Unlock()
	return nil
}

// StopNow interrupts the answer that is being made.
func StopNow() error {
	if !kernel.Busy() {
		return errors.New("No message is being answered")
	}
	kernel.CancelTurn()
	return nil
}

func once(ctx context.Context, text string) error {
	if err := kernel.Start(ctx); err != nil {
		return err
	}
	return kernel.AnswerWait(ctx, text, true)
}

func local() bool {
	return agent.IsLocal != nil && agent.IsLocal()
}

func messageCommand(args string) (int, error) {
	flag, rest, _ := strings.Cut(args, " ")
	text := strings.TrimSpace(args)
	if flag == "--queue" {
		text = strings.TrimSpace(rest)
	}
	if text == "" || len(chat.Meta()) == 0 {
		return 1, errors.New("Usage, inside a session: message [--queue] <text>")
	}
	active := ServerActive != nil && ServerActive()
	if config.Local() != "" && !active {
		if err := once(context.Background(), text); err != nil {
			return 1, err
		}
		return 0, nil
	}
	if !local() {
		text = Outside + text
	}
	if kernel.Busy() {
		if flag == "--queue" {
			mu.Lock()
			queued = append(queued, text)
			mu.Unlock()
		} else {
			Add(text)
		}
		return 0, nil
	}
	_ = chat.Start(func(ctx context.Context) error {
		return Send(ctx, text, false)
	})
	return 0, nil
}

func ask(ctx context.Context) error {
	defer func() {
		mu.Lock()
		askOpen = false
		mu.Unlock()
	}()
	choices := []inputbox.Choice{{Text: "Pause", Description: "Hold it once the running tools are done (F6)"}, {Text: "Continue", Description: ""}}
	if !Paused() {
		choices = append([]inputbox.Choice{{Text: "Stop", Description: "Interrupt it now (F7)"}}, choices...)
	}
	answer, ok, err := inputbox.Run(ctx, &inputbox.Box{Label: "A message is being answered", Choices: choices})
	if err != nil || !ok {
		return err
	}
	switch answer {
	case "Stop":
		return StopNow()
	case "Pause":
		if !Paused() {
			TogglePause()
		}
	case "Continue":
		if Paused() {
			TogglePause()
		}
	}
	return nil
}

func interruptHandler(box *inputbox.Box, key string) bool {
	if box.Label != "" || !kernel.Busy() {
		return false
	}
	mu.Lock()
	if askOpen {
		mu.Unlock()
		return true
	}
	askOpen = true
	mu.Unlock()
	_ = chat.Start(ask)
	return true
}

func follow(c *hook.Call) {
	mu.Lock()
	if paused != nil {
		// Release anyone still waiting on the old pause channel.
		close(paused)
		paused = nil
	}
	hasWaiting := len(waiting) > 0
	hasQueued := len(queued) > 0
	var text string
	if hasWaiting {
		text = strings.Join(take(&waiting), "\n\n")
	} else if hasQueued {
		text = queued[0]
		queued = queued[1:]
	}
	mu.Unlock()
	if c.Err == nil && text != "" {
		_ = chat.Start(func(ctx context.Context) error {
			return Send(ctx, text, false)
		})
	}
}

func showNotes(c *hook.Call) {
	mu.Lock()
	p := paused
	pausedNow := p != nil && kernel.Busy()
	w := append([]string{}, waiting...)
	q := append([]string{}, queued...)
	mu.Unlock()
	var rows []string
	if r, ok := c.Result.([]string); ok {
		rows = r
	}
	if pausedNow {
		rows = append(rows, "Pauses once the running tools are done (F6 resume)")
	}
	lists := []struct {
		title string
		texts []string
	}{
		{"Sent after next tool call (F2 send immediately, F3 edit):", w},
		{"Queued messages (F4 send now, F5 edit):", q},
	}
	for _, list := range lists {
		if len(list.texts) > 0 {
			rows = append(rows, list.title)
		}
		for i, text := range list.texts {
			branch := "├"
			if i == len(list.texts)-1 {
				branch = "└"
			}
			rows = append(rows, fmt.Sprintf(" %s %s", branch, strings.Join(strings.Fields(text), " ")))
		}
	}
	c.SetResult(rows)
}

func hintRows(c *hook.Call) {
	box, _ := c.Args[0].(*inputbox.Box)
	if box == nil || !kernel.Busy() {
		return
	}
	rows, ok := c.Result.([]string)
	if !ok || len(rows) == 0 {
		return
	}
	text := strings.TrimSpace(box.TextValue())
	typed := text != "" && !strings.HasPrefix(text, "/")
	mu.Lock()
	isPaused := paused != nil
	mu.Unlock()
	if typed {
		c.SetResult(append([]string{"⇥ Queue"}, rows...))
	} else {
		first := "F6 Pause"
		if isPaused {
			first = "F6 Resume"
		}
		c.SetResult(append([]string{first, "F7 Stop"}, rows...))
	}
}

func resumePaused(c *hook.Call) {
	mu.Lock()
	p := paused
	mu.Unlock()
	if p != nil && kernel.Busy() {
		TogglePause()
		c.SetResult(nil)
	}
}

// Register installs keys, hooks and commands.
func Register() {
	for code, name := range map[string]string{
		"\x1bOQ": "f2", "\x1bOR": "f3", "\x1bOS": "f4",
		"\x1b[12~": "f2", "\x1b[13~": "f3", "\x1b[14~": "f4",
		"\x1b[15~": "f5", "\x1b[17~": "f6", "\x1b[18~": "f7",
	} {
		inputbox.RegisterKey(code, name)
	}
	inputbox.On("enter", enterHandler)
	inputbox.On("tab", enterHandler)
	inputbox.On("f2", moveHandler)
	inputbox.On("f3", moveHandler)
	inputbox.On("f4", moveHandler)
	inputbox.On("f5", moveHandler)
	inputbox.On("f6", pauseHandler)
	inputbox.On("f7", stopHandler)
	inputbox.On("cancel", stopHandler)
	inputbox.On("escape", interruptHandler)

	hook.Before("extensions.agent.more", 0, hold)
	hook.After("extensions.agent.more", 0, join)
	hook.Before("extensions.agent.go_on", 0, resumePaused)
	hook.After("extensions.agent.turn", 1000, follow)
	hook.After("extensions.input.notes", 0, showNotes)
	hook.After("extensions.input.hints", 0, hintRows)

	command.Register(command.Command{
		Name:        "pause",
		Description: "Pause the answer once its running tools are done; continue lets it go on",
		Run: func(args string) (int, error) {
			if err := PauseNow(); err != nil {
				return 1, err
			}
			return 0, nil
		},
	})
	command.Register(command.Command{
		Name:        "message",
		Description: "Send the agent a message, also from outside the session: message <text>",
		Options:     map[string]string{"--queue": "Send it when the answer is done: --queue <text>"},
		Run:         messageCommand,
	})
	command.Register(command.Command{
		Name:        "stop",
		Description: "Interrupt the answer that is being made",
		Run: func(args string) (int, error) {
			if err := StopNow(); err != nil {
				return 1, err
			}
			return 0, nil
		},
	})
}

// Reset clears steering state (for tests).
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	waiting, queued = nil, nil
	askOpen = false
	if paused != nil {
		close(paused)
		paused = nil
	}
}

var _ = ui.Write
