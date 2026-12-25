// Package inputbox is a scrollback-only input box, dialog and screen layer for
// the interactive session: it reads raw keys, draws boxes over the scrollback and
// lays output out for the terminal width. It works on Unix terminals and on the
// native Windows console.
package inputbox

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/termtext"
	"github.com/k1lgor/g0lite/internal/ui"
)

const (
	RESET       = "\x1b[0m"
	CLEAR_RIGHT = "\x1b[K"
	CLEAR_DOWN  = "\x1b[J"
	// ENTER turns on bracketed paste, Shift+Enter reporting and hides the real cursor.
	ENTER = "\x1b[?2004h\x1b[>4;1m\x1b[?25l"
	// LEAVE turns those off and shows the cursor again.
	LEAVE     = "\x1b[?2004l\x1b[>4;0m\x1b[?25h"
	MENU_ROWS = 20
)

// CODE matches a color or style code, which takes no room.
var CODE = regexp.MustCompile(`\x1b\[[\d;]*m`)

// STYLE holds SGR codes, a color as its role in ui.COLORS looked up when painted.
var STYLE = map[string]string{
	"band":      "{userbg};{primary}",
	"selection": "7;{highlight}",
	"pick":      "1;{highlight}",
	"hint":      "{muted}",
	"label":     "{highlight}",
	"question":  "{primary}",
	"track":     "{muted}",
	"thumb":     "{highlight}",
}

// Style returns the SGR codes of a style in the colors as they are now.
func Style(name string) string {
	s, ok := STYLE[name]
	if !ok {
		return ""
	}
	for role, code := range ui.COLORS {
		s = strings.ReplaceAll(s, "{"+role+"}", code)
	}
	return s
}

// Paint opens a style and appends text, without a reset.
func Paint(name, text string) string {
	return "\x1b[" + Style(name) + "m" + text
}

// Cells returns the terminal columns text takes.
func Cells(text string) int { return termtext.Cells(text) }

func runeLen(s string) int { return utf8.RuneCountInString(s) }

func runeSlice(s string, a, b int) string {
	r := []rune(s)
	if a < 0 {
		a = 0
	}
	if b < 0 {
		b = 0
	}
	if a > len(r) {
		a = len(r)
	}
	if b > len(r) {
		b = len(r)
	}
	if a > b {
		a = b
	}
	return string(r[a:b])
}

// eachPiece walks line as color codes and single characters; positions are rune
// indices, so returned rows slice strings by rune.
func eachPiece(line string, fn func(start, end int, piece string) bool) {
	r := 0
	for i := 0; i < len(line); {
		if line[i] == 0x1b {
			if loc := CODE.FindStringIndex(line[i:]); loc != nil && loc[0] == 0 {
				p := line[i : i+loc[1]]
				n := utf8.RuneCountInString(p)
				if !fn(r, r+n, p) {
					return
				}
				r += n
				i += loc[1]
				continue
			}
		}
		_, size := utf8.DecodeRuneInString(line[i:])
		if size <= 0 {
			size = 1
		}
		if !fn(r, r+1, line[i:i+size]) {
			return
		}
		r++
		i += size
	}
}

func wrapImpl(line string, width int) []int {
	if width < 1 {
		width = 1
	}
	starts := []int{0}
	used, word := 0, 0
	eachPiece(line, func(start, _ int, piece string) bool {
		size := Cells(piece)
		if used+size > width {
			next := start
			if word > starts[len(starts)-1] {
				next = word
			}
			starts = append(starts, next)
			used = Cells(runeSlice(line, starts[len(starts)-1], start))
		}
		used += size
		if piece == " " {
			word = start + 1
		}
		return true
	})
	if used == width {
		starts = append(starts, runeLen(line))
	}
	return starts
}

// Wrap returns the rune columns where the rendered rows of one text line start:
// after a space, or inside a word too long to fit.
func Wrap(line string, width int) []int {
	res, err := hook.Do("extensions.input.wrap", []any{line, width}, func(c *hook.Call) error {
		l, _ := c.Args[0].(string)
		w, _ := c.Args[1].(int)
		c.SetResult(wrapImpl(l, w))
		return nil
	})
	if err == nil {
		if v, ok := res.([]int); ok {
			return v
		}
	}
	return wrapImpl(line, width)
}

// Rows returns every rendered row of text as (start, end) rune positions.
func Rows(text string, width int) [][2]int {
	if width < 1 {
		width = 1
	}
	var table [][2]int
	offset := 0
	for _, line := range strings.Split(text, "\n") {
		starts := Wrap(line, width)
		if len(starts) == 0 {
			starts = []int{0}
		}
		n := runeLen(line)
		for i, s := range starts {
			end := n
			if i+1 < len(starts) {
				end = starts[i+1]
			}
			table = append(table, [2]int{offset + s, offset + end})
		}
		offset += n + 1
	}
	if len(table) == 0 {
		table = append(table, [2]int{0, 0})
	}
	return table
}

// Cut shortens a line to width columns: what is before ui.CUT ends in an ellipsis
// where it has no room, what is behind it is kept.
func Cut(line string, width int) string {
	head, tail, _ := strings.Cut(line, ui.CUT)
	room := width - Cells(tail)
	if Cells(head) <= room {
		return head + tail
	}
	used := 0
	var kept strings.Builder
	eachPiece(head, func(_, _ int, piece string) bool {
		used += Cells(piece)
		if used >= room {
			return false
		}
		kept.WriteString(piece)
		return true
	})
	return kept.String() + "…" + RESET + tail
}

func layoutImpl(text string, width int, mark string) []string {
	if width < 1 {
		width = 1
	}
	out := []string{}
	for _, full := range strings.Split(text, "\n") {
		if strings.Contains(full, ui.CUT) {
			out = append(out, Cut(full, width))
			continue
		}
		for _, r := range Rows(full, width) {
			if r[0] < r[1] || r[0] == 0 {
				out = append(out, runeSlice(full, r[0], r[1]))
			}
		}
	}
	return out
}

// Layout turns output into rows no wider than width: every line wrapped at
// spaces, or cut where it holds ui.CUT. A mark is laid out by whoever owns it
// in a before hook of extensions.input.layout.
func Layout(text string, width int, mark string) []string {
	res, err := hook.Do("extensions.input.layout", []any{text, width, mark}, func(c *hook.Call) error {
		t, _ := c.Args[0].(string)
		w, _ := c.Args[1].(int)
		m, _ := c.Args[2].(string)
		c.SetResult(layoutImpl(t, w, m))
		return nil
	})
	if err == nil {
		if v, ok := res.([]string); ok {
			return v
		}
	}
	return layoutImpl(text, width, mark)
}

func rowOf(table [][2]int, position int) int {
	found := 0
	for i, r := range table {
		if r[0] <= position {
			found = i
		}
	}
	return found
}
