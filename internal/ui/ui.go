// Package ui is the only way text comes in and goes out. Plain stdin/stdout
// unless an extension (the input box, a session capture) replaces it.
package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/term"

	"github.com/k1lgor/g0lite/internal/hook"
)

// Terminal is the real terminal output, for boxes, bars and control codes.
var Terminal io.Writer = os.Stdout

// MARK matches a mark in output: ESC _ name ESC \.
var MARK = regexp.MustCompile(`\x1b_(\w*)\x1b\\`)

// CUT is the mark without a name, inside a line: before it is cut, behind kept.
const CUT = "\x1b_\x1b\\"

// Marked tells whether whoever takes output lays it out: marks only then.
var Marked bool

// Midline tells whether output ends inside a line.
var Midline bool

// COLORS maps a role to SGR codes, shared by all extensions.
// The g0lite theme uses Go's brand colors: Gopher Blue (#00ADD8) and
// Light Blue (#5DC9E2).
var COLORS = map[string]string{
	"primary":   "39",
	"highlight": "38;2;0;173;216",
	"muted":     "2",
	"success":   "38;2;166;227;161",
	"error":     "38;2;243;139;168",
	"warning":   "38;2;250;179;135",
	"red":       "38;2;243;139;168",
	"orange":    "38;2;250;179;135",
	"yellow":    "38;2;249;226;175",
	"green":     "38;2;166;227;161",
	"blue":      "38;2;93;201;226",
	"purple":    "38;2;203;166;247",
	"go":        "38;2;0;173;216",
	"goLight":   "38;2;93;201;226",
	"rule":      "38;2;88;91;112",
	"userbg":    "48;2;52;57;70",
	"bar":       "48;5;243",
}

func init() {
	switch strings.ToLower(os.Getenv("COLORTERM")) {
	case "truecolor", "24bit":
	default:
		COLORS["highlight"] = "38;5;38"
		COLORS["success"] = "38;5;151"
		COLORS["error"] = "38;5;211"
		COLORS["red"] = "38;5;211"
		COLORS["warning"] = "38;5;216"
		COLORS["orange"] = "38;5;216"
		COLORS["yellow"] = "38;5;223"
		COLORS["green"] = "38;5;151"
		COLORS["blue"] = "38;5;74"
		COLORS["purple"] = "38;5;183"
		COLORS["go"] = "38;5;38"
		COLORS["goLight"] = "38;5;74"
		COLORS["rule"] = "38;5;241"
		COLORS["userbg"] = "48;5;237"
	}
}

func isTTY(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	return term.IsTerminal(int(f.Fd()))
}

// StdoutIsTTY reports whether standard output is a terminal.
func StdoutIsTTY() bool { return isTTY(os.Stdout) }

// StdinIsTTY reports whether standard input is a terminal.
func StdinIsTTY() bool { return isTTY(os.Stdin) }

// Number formats a count in at most three places before the suffix, rounded half up.
func Number(count int64) string {
	// hook target core.ui.number
	res, err := hook.Do("core.ui.number", []any{count}, func(c *hook.Call) error {
		c.SetResult(NumberImpl(count))
		return nil
	})
	if err == nil {
		if s, ok := res.(string); ok {
			return s
		}
	}
	return NumberImpl(count)
}

// NumberImpl is the unextended count formatter.
func NumberImpl(count int64) string {
	if count < 1000 {
		return strconv.FormatInt(count, 10)
	}
	units := []string{"K", "M", "B", "T", "Q"}
	var scale int64 = 1
	for _, unit := range units {
		scale *= 1000
		whole := (count + scale/2) / scale
		tenths := (10*count + scale/2) / scale
		if tenths < 100 {
			return fmt.Sprintf("%d.%d%s", tenths/10, tenths%10, unit)
		}
		if whole < 1000 {
			return fmt.Sprintf("%d%s", whole, unit)
		}
	}
	return strconv.FormatFloat(float64(count), 'e', 0, 64)
}

// Paint wraps text in a role's color, or raw SGR codes, plain when stdout is not a terminal.
func Paint(text, color string, bold bool) string {
	res, err := hook.Do("core.ui.paint", []any{text, color, bold}, func(c *hook.Call) error {
		c.SetResult(PaintImpl(text, color, bold))
		return nil
	})
	if err == nil {
		if s, ok := res.(string); ok {
			return s
		}
	}
	return PaintImpl(text, color, bold)
}

// PaintImpl is the unextended painter.
func PaintImpl(text, color string, bold bool) string {
	if !isTTY(os.Stdout) {
		return text
	}
	code, ok := COLORS[color]
	if !ok {
		code = color
	}
	prefix := ""
	if bold {
		prefix = "1;"
	}
	return "\x1b[" + prefix + code + "m" + text + "\x1b[0m"
}

// Write shows text to the user. mark names how the whole text is laid out.
func Write(text string, isError bool, end string, mark string) {
	hook.Do("core.ui.write", []any{text, isError, end, mark}, func(c *hook.Call) error {
		WriteImpl(text, isError, end, mark)
		return nil
	})
}

// WriteLine writes a line with default settings.
func WriteLine(text string) { Write(text, false, "\n", "") }

// WriteImpl is the plain writer.
func WriteImpl(text string, isError bool, end string, mark string) {
	stream := io.Writer(os.Stdout)
	if isError {
		stream = os.Stderr
	}
	if !Marked {
		text = MARK.ReplaceAllString(text, "")
		mark = ""
	}
	if mark != "" && Midline {
		_, _ = io.WriteString(stream, "\n")
	}
	if mark != "" {
		_, _ = io.WriteString(stream, "\x1b_"+mark+"\x1b\\")
	}
	_, _ = io.WriteString(stream, fmt.Sprintf("%s%s", text, end))
	Midline = !strings.HasSuffix(text+end, "\n")
}

// Fail tells the user what they asked for failed: Error: <message>.
func Fail(err error) {
	if err == nil {
		return
	}
	hook.Do("core.ui.fail", []any{err}, func(c *hook.Call) error {
		Write("Error: "+err.Error(), true, "\n", "")
		return nil
	})
}

// Clear clears the screen and its scrollback.
func Clear() {
	hook.Do("core.ui.clear", nil, func(c *hook.Call) error {
		_, _ = io.WriteString(Terminal, "\x1b[2J\x1b[3J\x1b[H")
		return nil
	})
}

// Reader is an optional replacement for stdin reading (the input box installs one).
var Reader func(ctx context.Context) (string, bool, error)

// ErrInterrupted may be returned by a Reader when input was interrupted.
var ErrInterrupted = errors.New("interrupted")

// Read returns the next user input; ok=false at end of input.
func Read(ctx context.Context) (string, bool, error) {
	if Reader != nil {
		return Reader(ctx)
	}
	res, err := hook.Do("core.ui.read", nil, func(c *hook.Call) error {
		line, ok, err := readLine()
		if err != nil {
			return err
		}
		if !ok {
			c.SetResult(nil)
		} else {
			c.SetResult(line)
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

func readLine() (string, bool, error) {
	// Read one byte at a time so no buffered look-ahead is lost across restarts.
	var buf []byte
	one := make([]byte, 1)
	for {
		n, err := os.Stdin.Read(one)
		if n > 0 {
			if one[0] == '\n' {
				line := strings.TrimSuffix(string(buf), "\r")
				return line, true, nil
			}
			buf = append(buf, one[0])
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if len(buf) == 0 {
					return "", false, nil
				}
				line := strings.TrimSuffix(string(buf), "\r")
				return line, true, nil
			}
			return "", false, err
		}
	}
}
