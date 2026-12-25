package inputbox

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"

	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/ui"
)

// outMu serializes terminal writes and box redraws: the progress ticker, input
// processing and output all draw at once, and interleaved cursor moves corrupt
// the screen.
var outMu sync.Mutex

var (
	lineOut string // output that has not reached its line break yet, drawn above the box
	spaced  = true // whether the output ends with an empty line
	stale   int    // rows on screen, from the cursor down, that hold an old drawing
	typed   string // the command the box took, until it is echoed
)

// Live holds rows that may still change, drawn above the box until their owner
// writes them as output. SetLive replaces it under the state lock.
var Live []string

// SetLive replaces the live rows drawn above the box.
func SetLive(rows []string) {
	mu.Lock()
	Live = append([]string(nil), rows...)
	mu.Unlock()
}

// LiveRows returns a copy of the live rows.
func LiveRows() []string {
	mu.Lock()
	defer mu.Unlock()
	return append([]string(nil), Live...)
}

// SetTyped keeps the command the box took until it is echoed by the next output.
func SetTyped(command string) {
	mu.Lock()
	typed = command
	mu.Unlock()
}

// Typed returns the command waiting to be echoed.
func Typed() string {
	mu.Lock()
	defer mu.Unlock()
	return typed
}

// Settle is how long a window keeps its size before it counts as resized.
var Settle = 100 * time.Millisecond

var (
	resizeTimer             *time.Timer
	windowCols, windowLines int
	hasWindow               bool
)

// SizeFunc overrides terminal size discovery (tests or a host that knows better).
var SizeFunc func() (columns, lines int)

func terminalSize() (int, int) {
	if SizeFunc != nil {
		if w, h := SizeFunc(); w > 0 && h > 0 {
			return w, h
		}
	}
	if ui.Terminal != nil {
		if f, ok := ui.Terminal.(interface{ Fd() uintptr }); ok {
			if w, h, err := term.GetSize(int(f.Fd())); err == nil && w > 0 && h > 0 {
				return w, h
			}
		}
	}
	if w, h, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 0 && h > 0 {
		return w, h
	}
	w, h := 0, 0
	if v, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil {
		w = v
	}
	if v, err := strconv.Atoi(os.Getenv("LINES")); err == nil {
		h = v
	}
	if w <= 0 {
		w = 80
	}
	if h <= 0 {
		h = 24
	}
	return w, h
}

// TerminalSize returns the current terminal size in columns and rows.
func TerminalSize() (int, int) { return terminalSize() }

func ttyWrite(s string) {
	if s == "" || ui.Terminal == nil {
		return
	}
	_, _ = io.WriteString(ui.Terminal, s)
}

func ttyFlush() {
	if f, ok := ui.Terminal.(interface{ Flush() error }); ok {
		_ = f.Flush()
	}
}

// eraseLocked moves to the top of the box as it sits on screen now. Its rows stay,
// as stale: cleared first, the box would flash. It never clears downward with
// CSI J, which some terminal hosts turn into scrolling newlines.
func eraseLocked(box *Box) string {
	columns, _ := terminalSize()
	if columns < 1 {
		columns = 1
	}
	up := 0
	for i := 0; i < len(box.Drawn)-1; i++ {
		n := (box.Drawn[i] + columns - 1) / columns
		if n < 1 {
			n = 1
		}
		up += n
	}
	if up+1 > stale {
		stale = up + 1
	}
	var sb strings.Builder
	sb.WriteString("\r")
	if up > 0 {
		fmt.Fprintf(&sb, "\x1b[%dA", up)
	}
	return sb.String()
}

// clearBelow clears n rows below the cursor without newlines, so nothing
// scrolls: the cursor is saved, moved down with cursor-down (which clamps at
// the last row), each row is erased, and the cursor is restored.
func clearBelow(n int) string {
	if n <= 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\x1b7")
	for i := 0; i < n; i++ {
		sb.WriteString("\x1b[B")
		sb.WriteString(CLEAR_RIGHT)
	}
	sb.WriteString("\x1b8")
	return sb.String()
}

func hideStringLocked(clear bool) string {
	var sb strings.Builder
	if len(boxes) > 0 {
		top := boxes[len(boxes)-1]
		sb.WriteString(eraseLocked(top))
		top.Drawn = nil
	}
	if clear {
		if stale > 0 {
			sb.WriteString(CLEAR_RIGHT)
			sb.WriteString(clearBelow(stale - 1))
		}
		stale = 0
	}
	return sb.String()
}

func hide(clear bool) {
	mu.Lock()
	s := hideStringLocked(clear)
	mu.Unlock()
	ttyWrite(s)
}

type renderedLine struct {
	used int
	text string
}

// Draw writes the box over the one on screen; final is what stays in scrollback.
func Draw(box *Box, final ...bool) {
	f := false
	if len(final) > 0 {
		f = final[0]
	}
	outMu.Lock()
	defer outMu.Unlock()
	drawHook(box, f)
}

// drawHook runs the draw with outMu held by the caller.
func drawHook(box *Box, final bool) {
	hook.Do("extensions.input.draw", []any{box, final}, func(c *hook.Call) error {
		b, _ := c.Args[0].(*Box)
		ff, _ := c.Args[1].(bool)
		if b != nil {
			drawImpl(b, ff)
		}
		return nil
	})
}

func drawImpl(box *Box, final bool) {
	columns, linesTerm := terminalSize()
	if columns < 1 {
		columns = 1
	}
	mu.Lock()
	before := eraseLocked(box)
	staleNow := stale
	width := columns - 2
	if width < 1 {
		width = 1
	}
	box.Width = width
	text := box.Text
	cursor := clampCursor(box)
	label := box.Label
	secret := box.Secret
	keysOnly := box.KeysOnly
	note := box.Note
	top := box.Top
	low, high := selectionLocked(box)
	alone := label != "" && ((len(boxes) == 1 && boxes[0] == box) || keysOnly)
	lineNow := lineOut
	liveNow := append([]string(nil), Live...)
	spacedNow := spaced
	mu.Unlock()

	table := Rows(text, width)
	if len(table) == 0 {
		table = [][2]int{{0, 0}}
	}
	if final {
		for len(table) > 1 {
			last := table[len(table)-1]
			if strings.TrimSpace(runeSlice(text, last[0], last[1])) == "" {
				table = table[:len(table)-1]
			} else {
				break
			}
		}
	}
	at := rowOf(table, cursor)
	height := len(table)
	if !final {
		height = linesTerm - 2
		if height < 1 {
			height = 1
		}
		top = min(max(top, at-height+1), at)
		if top < 0 {
			top = 0
		}
	} else {
		top = 0
	}
	mu.Lock()
	box.Top = top
	mu.Unlock()

	band := ""
	if !alone {
		band = Paint("band", "")
	}
	labelColor := "label"
	if alone {
		labelColor = "question"
	}
	var labels []renderedLine
	for _, l := range strings.Split(label, "\n") {
		for _, r := range Rows(l, width) {
			piece := " " + runeSlice(l, r[0], r[1])
			labels = append(labels, renderedLine{Cells(piece), band + Paint(labelColor, piece)})
		}
	}
	if len(labels) == 0 {
		labels = append(labels, renderedLine{1, band + Paint(labelColor, " ")})
	}

	var lines []renderedLine
	if !final {
		fit := func(found []string) []string {
			out := make([]string, 0, len(found))
			for _, row := range found {
				out = append(out, Cut(row, width))
			}
			return out
		}
		var waiting []renderedLine
		if lineNow != "" {
			for _, r := range Rows(lineNow, width) {
				part := runeSlice(lineNow, r[0], r[1])
				waiting = append(waiting, renderedLine{1 + Cells(part), " " + part + RESET})
			}
		}
		var changing []renderedLine
		for _, row := range fit(liveNow) {
			changing = append(changing, renderedLine{1 + Cells(row), " " + row})
		}
		var state []renderedLine
		if !keysOnly {
			for _, row := range fit(Above(box)) {
				state = append(state, renderedLine{1 + Cells(row), " " + row})
			}
		}
		var noted []renderedLine
		if !keysOnly {
			for _, row := range fit(Notes()) {
				noted = append(noted, renderedLine{1 + Cells(row), " " + Paint("hint", row)})
			}
		}
		lines = append(lines, waiting...)
		lines = append(lines, changing...)
		if lineNow != "" || len(liveNow) > 0 || !spacedNow || alone {
			lines = append(lines, renderedLine{0, ""})
		}
		lines = append(lines, noted...)
		if len(noted) > 0 {
			lines = append(lines, renderedLine{0, ""})
		}
		lines = append(lines, state...)
	}
	lines = append(lines, labels...)

	if !keysOnly {
		startIdx := top
		endIdx := top + height
		if startIdx < 0 {
			startIdx = 0
		}
		if endIdx > len(table) {
			endIdx = len(table)
		}
		for row := startIdx; row < endIdx; row++ {
			start, end := table[row][0], table[row][1]
			bodyRunes := []rune(runeSlice(text, start, end))
			var body string
			if secret {
				body = strings.Repeat("•", len(bodyRunes))
			} else {
				body = string(bodyRunes)
			}
			a := min(max(low, start), end) - start
			b := min(max(high, start), end) - start
			if low == high && row == at && !final {
				a = cursor - start
				b = cursor - start + 1
				if cursor == end {
					body += " "
				}
			}
			bodyLen := runeLen(body)
			if a < 0 {
				a = 0
			}
			if b > bodyLen {
				b = bodyLen
			}
			if a > b {
				a = b
			}
			marked := ""
			if a < b {
				marked = Paint("selection", runeSlice(body, a, b)) + "\x1b[27;" + ui.COLORS["primary"] + "m"
			}
			lineText := band + " " + runeSlice(body, 0, a) + marked + runeSlice(body, b, bodyLen)
			lines = append(lines, renderedLine{1 + Cells(body), lineText})
		}
		lines = append(lines, renderedLine{0, band})
	}

	if !final {
		menu := Completions(box)
		menuHeight := MENU_ROWS
		if v := linesTerm - 10; v < menuHeight {
			menuHeight = v
		}
		if menuHeight < 1 {
			menuHeight = 1
		}
		for _, r := range Listing(box, columns, menuHeight) {
			lines = append(lines, renderedLine{r.Used, r.Text})
		}
		if note != "" && len(menu) == 0 {
			lines = append(lines, renderedLine{1 + Cells(note), " " + Paint("hint", note)})
		} else if len(menu) == 0 {
			keys := Cut(strings.Join(Hints(box), "  "), width)
			if keys != "" {
				var parts []string
				for _, hint := range strings.Split(keys, "  ") {
					key, text, _ := strings.Cut(hint, " ")
					parts = append(parts, key+Paint("hint", " "+text+"\x1b[22m"))
				}
				lines = append(lines, renderedLine{1 + Cells(keys), " " + strings.Join(parts, "  ")})
			}
		}
	}

	var sb strings.Builder
	sb.WriteString(before)
	for i, l := range lines {
		sb.WriteString(l.text)
		if l.used < columns {
			sb.WriteString(CLEAR_RIGHT)
		}
		sb.WriteString(RESET)
		if i < len(lines)-1 {
			sb.WriteString("\r\n")
		}
	}
	if final {
		sb.WriteString("\r\n")
		sb.WriteString(CLEAR_RIGHT)
		if extra := staleNow - len(lines) - 1; extra > 0 {
			sb.WriteString(clearBelow(extra))
		}
		sb.WriteString("\r\n")
	} else {
		sb.WriteString("\r")
		if extra := staleNow - len(lines); extra > 0 {
			sb.WriteString(clearBelow(extra))
		}
	}
	ttyWrite(sb.String())
	ttyFlush()

	mu.Lock()
	stale = 0
	if final {
		box.Drawn = nil
	} else {
		drawn := make([]int, len(lines))
		for i, l := range lines {
			drawn[i] = l.used
		}
		box.Drawn = drawn
	}
	mu.Unlock()
}

// Refresh draws the box on screen again, asking extensions in a before hook of
// extensions.input.refresh for anything they show around it.
func Refresh() {
	hook.Do("extensions.input.refresh", nil, func(c *hook.Call) error {
		mu.Lock()
		var top *Box
		if len(boxes) > 0 {
			top = boxes[len(boxes)-1]
		}
		mu.Unlock()
		if top != nil {
			Draw(top, false)
		}
		return nil
	})
}

// Show writes output above the open box, wrapped at spaces with one column of
// padding on each side. Text that has not reached its line break yet waits and
// is drawn with the box.
func Show(text string) {
	outMu.Lock()
	defer outMu.Unlock()
	showHook(text)
}

// showHook runs the show with outMu held by the caller.
func showHook(text string) {
	hook.Do("extensions.input.show", []any{text}, func(c *hook.Call) error {
		t, _ := c.Args[0].(string)
		showImpl(t)
		return nil
	})
}

func showImpl(text string) {
	mu.Lock()
	command := typed
	mu.Unlock()
	if command != "" {
		traceHook(command)
	}
	columns, _ := terminalSize()
	width := columns - 2
	if width < 1 {
		width = 1
	}
	var laid []string
	if m := ui.MARK.FindStringSubmatchIndex(text); m != nil && m[0] == 0 && m[3] > m[2] {
		mark := text[m[2]:m[3]]
		body := strings.TrimSuffix(text[m[1]:], "\n")
		laid = Layout(body, width, mark)
	} else {
		mu.Lock()
		parts := strings.Split(lineOut+text, "\n")
		whole := parts[:len(parts)-1]
		lineOut = parts[len(parts)-1]
		mu.Unlock()
		if len(whole) > 0 {
			laid = Layout(strings.Join(whole, "\n"), width, "")
		}
	}
	hide(false)
	var sb strings.Builder
	for _, row := range laid {
		sb.WriteString(strings.TrimRight(" "+row, " "))
		sb.WriteString(CLEAR_RIGHT)
		sb.WriteString("\r\n")
	}
	ttyWrite(sb.String())
	mu.Lock()
	stale = max(0, stale-len(laid))
	if len(laid) > 0 {
		spaced = laid[len(laid)-1] == ""
	}
	var top *Box
	if len(boxes) > 0 {
		top = boxes[len(boxes)-1]
	}
	mu.Unlock()
	if top != nil {
		drawHook(top, false)
	} else {
		ttyFlush()
	}
}

// Echo leaves an input in the scrollback as a finished box, above the open box.
func Echo(text string) {
	outMu.Lock()
	defer outMu.Unlock()
	echoHook(text)
}

// echoHook runs the echo with outMu held by the caller.
func echoHook(text string) {
	hook.Do("extensions.input.echo", []any{text}, func(c *hook.Call) error {
		t, _ := c.Args[0].(string)
		echoImpl(t)
		return nil
	})
}

func echoImpl(text string) {
	mu.Lock()
	typed = ""
	hasLine := lineOut != ""
	mu.Unlock()
	if hasLine {
		showHook("\n")
	}
	hide(false)
	mu.Lock()
	blank := !spaced
	mu.Unlock()
	if blank {
		ttyWrite(CLEAR_RIGHT + "\r\n")
	}
	drawHook(&Box{Text: text}, true)
	mu.Lock()
	spaced = true
	var top *Box
	if len(boxes) > 0 {
		top = boxes[len(boxes)-1]
	}
	mu.Unlock()
	if top != nil {
		drawHook(top, false)
	}
}

// Trace echoes a command entered in the box ahead of the first output it writes.
func Trace(command string) {
	outMu.Lock()
	defer outMu.Unlock()
	traceHook(command)
}

// traceHook runs the trace with outMu held by the caller.
func traceHook(command string) {
	hook.Do("extensions.input.trace", []any{command}, func(c *hook.Call) error {
		cmd, _ := c.Args[0].(string)
		echoHook(cmd)
		return nil
	})
}

// Above returns rows drawn right above the box, styled by whoever adds them.
func Above(box *Box) []string {
	res, err := hook.Do("extensions.input.above", []any{box}, func(c *hook.Call) error {
		c.SetResult([]string{})
		return nil
	})
	if err == nil {
		if v, ok := res.([]string); ok {
			return v
		}
	}
	return []string{}
}

// Notes returns rows drawn in the hint style over those of Above.
func Notes() []string {
	res, err := hook.Do("extensions.input.notes", nil, func(c *hook.Call) error {
		c.SetResult([]string{})
		return nil
	})
	if err == nil {
		if v, ok := res.([]string); ok {
			return v
		}
	}
	return []string{}
}

// Hints returns what the keys do now, each a key, a space and a text.
func Hints(box *Box) []string {
	res, err := hook.Do("extensions.input.hints", []any{box}, func(c *hook.Call) error {
		b, _ := c.Args[0].(*Box)
		if b != nil {
			c.SetResult(hintsImpl(b))
		}
		return nil
	})
	if err == nil {
		if v, ok := res.([]string); ok {
			return v
		}
	}
	return hintsImpl(box)
}

func hintsImpl(box *Box) []string {
	mu.Lock()
	label := box.Label
	choices := box.Choices
	text := box.Text
	history := len(box.History)
	past := box.Past
	hasUndo := len(box.Undo) > 0
	hasRedo := len(box.Redo) > 0
	mu.Unlock()
	if label != "" || choices != nil {
		return []string{}
	}
	keys := []string{}
	if text != "" {
		keys = append(keys, "↵ Send", "⇧↵ Line")
	} else {
		keys = append(keys, "/ Commands")
	}
	if text == "" && history > 0 && (past == nil || *past != 0) {
		keys = append(keys, "↑ Previous")
	}
	if hasUndo {
		keys = append(keys, "^Z Undo")
	}
	if hasRedo {
		keys = append(keys, "^Y Redo")
	}
	return keys
}

// Resized asks for a full redraw after a width change or a clipped box.
func Resized() {
	hook.Do("extensions.input.resized", nil, func(c *hook.Call) error {
		Refresh()
		return nil
	})
}

// Resizing waits for the window to keep one size for Settle before calling Settled.
func Resizing() {
	mu.Lock()
	if resizeTimer != nil {
		resizeTimer.Stop()
	}
	resizeTimer = time.AfterFunc(Settle, Settled)
	mu.Unlock()
}

// Settled redraws after the window rests: a width change or a clipped box asks
// for Resized; a height-only change calls Refresh; an unchanged size does nothing.
func Settled() {
	mu.Lock()
	cols, lines := terminalSize()
	prevCols, prevLines, had := windowCols, windowLines, hasWindow
	windowCols, windowLines, hasWindow = cols, lines, true
	if had && cols == prevCols && lines == prevLines {
		mu.Unlock()
		return
	}
	resizedNeeded := !had || cols != prevCols || (len(boxes) > 0 && len(boxes[len(boxes)-1].Drawn) > lines)
	mu.Unlock()
	if resizedNeeded {
		Resized()
	} else {
		Refresh()
	}
}
