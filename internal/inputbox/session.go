package inputbox

import (
	"context"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/ui"
)

var (
	boxes      []*Box // the open boxes; the last one is on screen and has the keyboard
	restore    func() // gives the keyboard back
	stopResize func() // stops the resize watcher
	History    []string
)

var (
	inputReader   io.Reader = os.Stdin
	readerRunning bool
	askingForced  *bool
	interruptFn   func()

	pending      string // decoded input not yet complete
	pendingRaw   []byte // incomplete UTF-8 bytes
	pendingTimer *time.Timer
	pendingGen   int
)

// EscTimeout is how long a lone Escape waits for the rest of a key sequence.
var EscTimeout = 30 * time.Millisecond

// takeRaw and startResizeWatcher are platform functions, replaceable in tests.
var (
	takeRaw            = nativeTakeRaw
	startResizeWatcher = nativeResizeWatcher
)

func init() {
	On("escape", leaveHandler)
	On("cancel", cancelHandler)
	hook.After("core.ui.clear", 0, clearedHook)
	hook.Before("extensions.commands.shutdown", 0, func(c *hook.Call) { Close() })
	hook.Before("core.ui.read", 0, readHook)
	hook.After("core.kernel.answered", 0, func(c *hook.Call) { Refresh() })
}

// readHook takes over core.ui.read on a terminal, as g0lite's input extension does.
func readHook(c *hook.Call) {
	if c.HasResult || !OnTerminal() {
		return
	}
	s, ok, err := Prompt(context.Background(), nil)
	if err != nil {
		c.SetError(err)
		return
	}
	if ok {
		c.SetResult(s)
	} else {
		c.SetResult(nil)
	}
}

func clearedHook(c *hook.Call) {
	mu.Lock()
	lineOut = ""
	spaced = true
	stale = 0
	typed = ""
	for _, b := range boxes {
		b.Drawn = nil
	}
	mu.Unlock()
}

func leaveHandler(box *Box, key string) bool {
	mu.Lock()
	defer mu.Unlock()
	if box.Label != "" {
		box.Done = true
	}
	return box.Done
}

func cancelHandler(box *Box, key string) bool {
	mu.Lock()
	box.Done = box.Text == ""
	editLocked(box, 0, runeLen(box.Text), "", false)
	mu.Unlock()
	return true
}

// OnTerminal reports whether input and output are a terminal.
func OnTerminal() bool {
	if !ui.StdinIsTTY() {
		return false
	}
	if ui.Terminal == nil {
		return false
	}
	if f, ok := ui.Terminal.(interface{ Fd() uintptr }); ok {
		return term.IsTerminal(int(f.Fd()))
	}
	if t, ok := ui.Terminal.(interface{ IsTerminal() bool }); ok {
		return t.IsTerminal()
	}
	return false
}

func baseAsking() bool {
	mu.Lock()
	forced := askingForced
	mu.Unlock()
	if forced != nil {
		return *forced
	}
	return OnTerminal()
}

// Asking reports whether a dialog can be opened now.
func Asking() bool {
	res, err := hook.Do("extensions.input.asking", nil, func(c *hook.Call) error {
		c.SetResult(baseAsking())
		return nil
	})
	if err == nil {
		if v, ok := res.(bool); ok {
			return v
		}
	}
	return baseAsking()
}

// SetAsking forces asking on or off, as a session does for commands from outside.
func SetAsking(v bool) {
	mu.Lock()
	askingForced = &v
	mu.Unlock()
}

// SetInterrupt sets what runs when Ctrl+C or input end arrives with no box
// taking keys, such as interrupting a running answer.
func SetInterrupt(fn func()) {
	mu.Lock()
	interruptFn = fn
	mu.Unlock()
}

func invokeInterrupt() {
	mu.Lock()
	fn := interruptFn
	mu.Unlock()
	if fn != nil {
		fn()
	}
}

func newSessionBoxLocked(history *[]string) *Box {
	var h []string
	if history != nil {
		h = append([]string(nil), (*history)...)
	} else {
		h = append([]string(nil), History...)
	}
	return &Box{History: h, Extras: map[string]any{}}
}

func newSessionBox(history *[]string) *Box {
	mu.Lock()
	defer mu.Unlock()
	return newSessionBoxLocked(history)
}

func openBox(box *Box) error {
	outMu.Lock()
	defer outMu.Unlock()
	mu.Lock()
	if box.Extras == nil {
		box.Extras = map[string]any{}
	}
	if box.finish == nil {
		box.finish = make(chan struct{})
		box.finished = false
	}
	first := restore == nil
	prefix := ""
	if first {
		fn, err := takeRaw()
		if err != nil {
			mu.Unlock()
			return err
		}
		restore = fn
		windowCols, windowLines = terminalSize()
		hasWindow = true
		stopResize = startResizeWatcher()
		prefix += ENTER
	}
	prefix += hideStringLocked(false)
	boxes = append(boxes, box)
	startLoop := !readerRunning
	if startLoop {
		readerRunning = true
	}
	mu.Unlock()
	ttyWrite(prefix)
	drawHook(box, false)
	if startLoop {
		startReadLoop()
	}
	return nil
}

func closeBox(box *Box) {
	outMu.Lock()
	defer outMu.Unlock()
	mu.Lock()
	out := hideStringLocked(len(boxes) == 1)
	idx := -1
	for i, b := range boxes {
		if b == box {
			idx = i
			break
		}
	}
	if idx >= 0 {
		boxes = append(boxes[:idx], boxes[idx+1:]...)
	}
	if len(boxes) == 0 && restore != nil {
		out += LEAVE
		restore()
		restore = nil
		if stopResize != nil {
			stopResize()
			stopResize = nil
		}
	}
	var top *Box
	if len(boxes) > 0 {
		top = boxes[len(boxes)-1]
	}
	mu.Unlock()
	if out != "" {
		ttyWrite(out)
	}
	if top != nil {
		drawHook(top, false)
	} else {
		ttyFlush()
	}
}

func startReadLoop() {
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := inputReader.Read(buf)
			if n > 0 {
				data := make([]byte, n)
				copy(data, buf[:n])
				onInput(data)
			}
			if err != nil {
				if err == io.EOF {
					onEOF()
				}
				mu.Lock()
				readerRunning = false
				mu.Unlock()
				return
			}
		}
	}()
}

func onInput(data []byte) {
	mu.Lock()
	raw := make([]byte, 0, len(pendingRaw)+len(data))
	raw = append(raw, pendingRaw...)
	raw = append(raw, data...)
	pendingRaw = nil
	var sb strings.Builder
	sb.WriteString(pending)
	for len(raw) > 0 {
		r, size := utf8.DecodeRune(raw)
		if r == utf8.RuneError && size == 1 {
			if !utf8.FullRune(raw) {
				pendingRaw = append([]byte(nil), raw...)
				break
			}
			raw = raw[1:]
			continue
		}
		sb.WriteRune(r)
		raw = raw[size:]
	}
	pending = sb.String()
	if pendingTimer != nil {
		pendingTimer.Stop()
		pendingTimer = nil
	}
	pendingGen++
	mu.Unlock()
	pumpPending(false)
}

func scheduleFlushLocked() {
	if pendingTimer != nil {
		pendingTimer.Stop()
	}
	gen := pendingGen + 1
	pendingGen = gen
	pendingTimer = time.AfterFunc(EscTimeout, func() {
		mu.Lock()
		if pendingGen != gen {
			mu.Unlock()
			return
		}
		pendingTimer = nil
		mu.Unlock()
		pumpPending(true)
	})
}

func pumpPending(force bool) {
	mu.Lock()
	s := pending
	if s == "" {
		mu.Unlock()
		return
	}
	toks, rest, wait := scanTokens(s)
	if wait != waitNone && !force {
		pending = rest
		if wait == waitTimed {
			scheduleFlushLocked()
		} else {
			if pendingTimer != nil {
				pendingTimer.Stop()
				pendingTimer = nil
			}
			pendingGen++
		}
		mu.Unlock()
		if len(toks) > 0 {
			processTokens(toks)
		}
		return
	}
	if force && rest != "" && rest == "\x1b" {
		toks = append(toks, token{raw: "\x1b"})
	}
	pending = ""
	if pendingTimer != nil {
		pendingTimer.Stop()
		pendingTimer = nil
	}
	pendingGen++
	mu.Unlock()
	if len(toks) > 0 {
		processTokens(toks)
	}
}

func processTokens(toks []token) {
	mu.Lock()
	var top *Box
	if len(boxes) > 0 {
		top = boxes[len(boxes)-1]
	}
	mu.Unlock()
	if top == nil || top.Done {
		for _, t := range toks {
			if t.raw == "\x03" {
				invokeInterrupt()
				break
			}
		}
		return
	}
	for _, t := range toks {
		mu.Lock()
		var cur *Box
		if len(boxes) > 0 {
			cur = boxes[len(boxes)-1]
		}
		doneBefore := top.Done
		mu.Unlock()
		if cur != top || doneBefore {
			return
		}
		if name, ok := KEYS[t.raw]; ok {
			Press(top, name)
		} else if t.paste {
			if t.content != "" {
				Insert(top, t.content, true)
			}
		} else if !strings.HasPrefix(t.raw, "\x1b") {
			Insert(top, t.raw, false)
		}
		mu.Lock()
		done := top.Done
		mu.Unlock()
		if done {
			break
		}
	}
	mu.Lock()
	var cur *Box
	if len(boxes) > 0 {
		cur = boxes[len(boxes)-1]
	}
	done := top.Done
	if cur == top && done {
		closeFinishLocked(top)
	}
	mu.Unlock()
	if cur == top && !done {
		Draw(top, false)
	}
}

func closeFinishLocked(box *Box) {
	if box.finish != nil && !box.finished {
		box.finished = true
		close(box.finish)
	}
}

func onEOF() {
	mu.Lock()
	if pendingTimer != nil {
		pendingTimer.Stop()
		pendingTimer = nil
	}
	pendingGen++
	hasPending := pending != "" || len(pendingRaw) > 0
	var top *Box
	if len(boxes) > 0 {
		top = boxes[len(boxes)-1]
	}
	wasDone := top == nil || top.Done
	mu.Unlock()
	if hasPending {
		pumpPending(true)
	}
	mu.Lock()
	top = nil
	if len(boxes) > 0 {
		top = boxes[len(boxes)-1]
	}
	if top == nil || wasDone {
		mu.Unlock()
		invokeInterrupt()
		return
	}
	if top.Done {
		closeFinishLocked(top)
		mu.Unlock()
		return
	}
	top.Done = true
	closeFinishLocked(top)
	mu.Unlock()
}

// Run shows a box on top of any other until it is submitted or left, then takes
// it away. It returns the submitted text and true, or "", false when left (nil,
// as with Escape or Ctrl+C on an empty box) and false.
func Run(ctx context.Context, box *Box) (string, bool, error) {
	res, err := hook.Do("extensions.input.run", []any{box}, func(c *hook.Call) error {
		b, _ := c.Args[0].(*Box)
		if b == nil {
			b = box
		}
		s, ok, err := runImpl(ctx, b)
		if err != nil {
			return err
		}
		if ok {
			c.SetResult(s)
		} else {
			c.SetResult(nil)
		}
		return nil
	})
	if err != nil {
		return "", false, err
	}
	if res == nil {
		return "", false, nil
	}
	if s, ok := res.(string); ok {
		return s, true, nil
	}
	return "", false, nil
}

func runImpl(ctx context.Context, box *Box) (string, bool, error) {
	mu.Lock()
	box.finish = make(chan struct{})
	box.finished = false
	mu.Unlock()
	if err := openBox(box); err != nil {
		return "", false, err
	}
	defer closeBox(box)
	fin := box.finish
	select {
	case <-fin:
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
	mu.Lock()
	var result *string
	if box.Result != nil {
		v := *box.Result
		result = &v
	}
	mu.Unlock()
	if result == nil {
		return "", false, nil
	}
	return *result, true, nil
}

// Prompt returns the next input from the session's box; ok is false when the
// session ends (Ctrl+C or Ctrl+D on an empty box, or input end). The box stays
// open while the input is handled and a new empty box opens for the next input.
func Prompt(ctx context.Context, history *[]string) (string, bool, error) {
	res, err := hook.Do("extensions.input.prompt", nil, func(c *hook.Call) error {
		s, ok, err := promptImpl(ctx, history)
		if err != nil {
			return err
		}
		if ok {
			c.SetResult(s)
		} else {
			c.SetResult(nil)
		}
		return nil
	})
	if err != nil {
		return "", false, err
	}
	if res == nil {
		return "", false, nil
	}
	if s, ok := res.(string); ok {
		return s, true, nil
	}
	return "", false, nil
}

// resetSessionBoxLocked prepares the session's box for the next input while
// keeping it open on screen. The terminal stays in raw mode between inputs:
// restoring and re-taking it on Windows can disturb the pending console read
// and leave the session unable to receive keys. Drawn is kept so the box can
// still be erased from where it sits on screen.
func resetSessionBoxLocked(box *Box) {
	box.Text = ""
	box.Cursor = 0
	box.Anchor = nil
	box.Pick = nil
	box.Past = nil
	box.Undo = nil
	box.Redo = nil
	box.Typing = false
	box.Done = false
	box.Result = nil
	box.Note = ""
	box.Top = 0
	box.Extras = map[string]any{}
	box.finish = make(chan struct{})
	box.finished = false
}

func promptImpl(ctx context.Context, history *[]string) (string, bool, error) {
	// Any command left un-echoed by a finished action belongs to its own task.
	mu.Lock()
	typed = ""
	var box *Box
	if len(boxes) == 0 {
		box = newSessionBoxLocked(history)
		mu.Unlock()
		if err := openBox(box); err != nil {
			return "", false, err
		}
	} else {
		box = boxes[0]
		mu.Unlock()
	}
	for {
		mu.Lock()
		already := box.Done
		if !already {
			if box.finish == nil {
				box.finish = make(chan struct{})
				box.finished = false
			}
			fin := box.finish
			mu.Unlock()
			select {
			case <-fin:
			case <-ctx.Done():
				return "", false, ctx.Err()
			}
		} else {
			mu.Unlock()
		}
		mu.Lock()
		var result *string
		if box.Result != nil {
			v := *box.Result
			result = &v
		}
		boxHistory := append([]string(nil), box.History...)
		mu.Unlock()
		if result == nil {
			// The session ends (Ctrl+C/Ctrl+D on an empty box, or input end).
			closeBox(box)
			if history != nil {
				mu.Lock()
				*history = append([]string(nil), boxHistory...)
				mu.Unlock()
			}
			return "", false, nil
		}
		if *result == "" {
			// Empty submit in the session's box does nothing; keep reading.
			mu.Lock()
			resetSessionBoxLocked(box)
			mu.Unlock()
			Draw(box, false)
			continue
		}
		boxHistory = append(boxHistory, *result)
		if history != nil {
			mu.Lock()
			*history = append([]string(nil), boxHistory...)
			mu.Unlock()
		} else {
			mu.Lock()
			History = append([]string(nil), boxHistory...)
			mu.Unlock()
		}
		// Reset the same box and keep it open, so raw mode is never released
		// between prompts. Draw first so the next keys see an empty box.
		mu.Lock()
		resetSessionBoxLocked(box)
		box.History = append([]string(nil), boxHistory...)
		mu.Unlock()
		Draw(box, false)
		name := ""
		if trimmed := strings.TrimSpace(*result); trimmed != "" {
			name = strings.TrimLeft(strings.SplitN(trimmed, " ", 2)[0], "/-")
		}
		_, known := command.Find(name)
		if !strings.HasPrefix(*result, "/") || !known {
			Echo(*result)
		} else {
			SetTyped(*result)
		}
		return *result, true, nil
	}
}

// InstallReader points ui.Reader at Prompt, so ui.Read gets input box lines.
func InstallReader(history *[]string) {
	ui.Reader = func(ctx context.Context) (string, bool, error) {
		return Prompt(ctx, history)
	}
}

// Close gives the terminal back as it was: hides the box, shows the cursor and
// restores raw mode.
func Close() {
	outMu.Lock()
	defer outMu.Unlock()
	mu.Lock()
	if restore == nil {
		mu.Unlock()
		return
	}
	out := hideStringLocked(true) + LEAVE
	ttyWrite(out)
	restore()
	restore = nil
	if stopResize != nil {
		stopResize()
		stopResize = nil
	}
	mu.Unlock()
	ttyFlush()
}
