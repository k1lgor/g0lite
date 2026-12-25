// Package tips ports the bundled g0lite tips plugin: a tip under the line of a
// running answer, a new one every EVERY seconds, and `/tips`, which lists
// them all.
//
// Tips come from `tips.txt` in every config root (closest first) and then in
// every plugin that is on, each line trimmed, inner spaces collapsed to one,
// empty lines dropped and duplicates kept once; read at first use and kept
// until the process ends or Reset is called.
//
// Hooks and command:
//
//	extensions.progress.rows  after; adds the tip of the moment under the
//	                          running rows, on at most two rows, in muted
//	tips                      command; lists all tips, one per line
//
// progress.go does not call extensions.progress.rows yet. RowsHook(rows,
// width) is exported so the orchestrator can wire it into progress; width is
// progress's width (terminal columns minus 2). The After hook reads the width
// from Args[0] when present, so either wiring works.
package tips

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/plugin"
	"github.com/k1lgor/g0lite/internal/termtext"
	"github.com/k1lgor/g0lite/internal/ui"
)

// EVERY is how many seconds a tip is shown.
const EVERY = 10

var (
	mu        sync.Mutex
	found     []string
	haveFound bool
)

// Reset clears the cached tips (for tests). The next Tips call reads the files
// again.
func Reset() {
	mu.Lock()
	found = nil
	haveFound = false
	mu.Unlock()
}

func resetForTest() { Reset() }

func gather() []string {
	places := append([]string{}, config.Roots("", false)...)
	for _, p := range plugin.Loaded {
		if p.Path != "" {
			places = append(places, p.Path)
		}
	}
	seen := map[string]bool{}
	out := []string{}
	for _, place := range places {
		file := filepath.Join(place, "tips.txt")
		st, err := os.Stat(file)
		if err != nil || st.IsDir() {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		text := strings.ReplaceAll(string(data), "\r\n", "\n")
		text = strings.ReplaceAll(text, "\r", "\n")
		for _, line := range strings.Split(text, "\n") {
			collapsed := strings.Join(strings.Fields(line), " ")
			if collapsed == "" || seen[collapsed] {
				continue
			}
			seen[collapsed] = true
			out = append(out, collapsed)
		}
	}
	return out
}

// Tips returns all tips: the lines of tips.txt in every config root and in
// every plugin that is on, each once. Read at first use and kept.
func Tips() []string {
	mu.Lock()
	if !haveFound {
		found = gather()
		haveFound = true
	}
	out := append([]string(nil), found...)
	mu.Unlock()
	return out
}

func progressWidth() int {
	cols, _ := inputbox.TerminalSize()
	w := cols - 2
	if w < 1 {
		w = 1
	}
	return w
}

// splitLong breaks a word wider than width into chunks no wider than width
// cells (as textwrap's break_long_words).
func splitLong(word string, width int) []string {
	var chunks []string
	var b strings.Builder
	used := 0
	for _, r := range word {
		w := termtext.RuneWidth(r)
		if w < 0 {
			w = 0
		}
		if used > 0 && used+w > width {
			chunks = append(chunks, b.String())
			b.Reset()
			used = 0
		}
		b.WriteRune(r)
		used += w
	}
	if b.Len() > 0 {
		chunks = append(chunks, b.String())
	}
	return chunks
}

// wrapText wraps text into rows no wider than width cells, at spaces where
// possible and inside long words when not, like textwrap.wrap with
// break_long_words.
func wrapText(text string, width int) []string {
	if width < 1 {
		width = 1
	}
	words := strings.Fields(text)
	if len(words) == 0 {
		return nil
	}
	var lines []string
	line := ""
	lineWidth := 0
	flush := func() {
		if line != "" {
			lines = append(lines, line)
			line = ""
			lineWidth = 0
		}
	}
	for _, word := range words {
		w := termtext.Cells(word)
		if line != "" && lineWidth+1+w <= width {
			line += " " + word
			lineWidth += 1 + w
			continue
		}
		if line != "" {
			flush()
		}
		if w <= width {
			line = word
			lineWidth = w
			continue
		}
		chunks := splitLong(word, width)
		for i, chunk := range chunks {
			if i < len(chunks)-1 {
				lines = append(lines, chunk)
			} else {
				line = chunk
				lineWidth = termtext.Cells(chunk)
			}
		}
	}
	flush()
	return lines
}

// rowsAt adds the tip at now under rows, wrapped at width-3 cells so the
// " └ " lead fits in width, on at most two rows.
func rowsAt(rows []string, width int, now time.Time) []string {
	if len(rows) == 0 {
		return rows
	}
	known := Tips()
	if len(known) == 0 {
		return rows
	}
	if width <= 0 {
		width = progressWidth()
	}
	index := int(now.Unix()/EVERY) % len(known)
	if index < 0 {
		index += len(known)
	}
	tip := known[index]
	wrap := width - 3
	if wrap < 1 {
		wrap = 1
	}
	lines := wrapText("Tip: "+tip, wrap)
	if len(lines) > 2 {
		lines = lines[:2]
	}
	leads := []string{" └ ", "   "}
	out := append([]string{}, rows...)
	for i, line := range lines {
		out = append(out, ui.Paint(leads[i]+line, "muted", false))
	}
	return out
}

// RowsHook adds the tip of the moment under rows and returns the new rows.
// width is progress's width (terminal columns minus 2). It is exported so
// progress can call it when it invokes extensions.progress.rows.
func RowsHook(rows []string, width int) []string {
	return rowsAt(rows, width, time.Now())
}

func under(c *hook.Call) {
	if c.Extras == nil {
		c.Extras = map[string]any{}
	}
	if c.Extras["tips.under"] == true {
		return
	}
	c.Extras["tips.under"] = true
	if c.Err != nil {
		return
	}
	rows, ok := c.Result.([]string)
	if !ok || len(rows) == 0 {
		return
	}
	width := progressWidth()
	if len(c.Args) > 0 {
		if n, ok := jsonv.AsInt(c.Args[0]); ok && n > 0 {
			width = int(n)
		}
	}
	c.Result = rowsAt(rows, width, time.Now())
}

func tipsCommand(args string) (int, error) {
	text := strings.Join(Tips(), "\n")
	if text == "" {
		text = "No tips"
	}
	ui.Write(text, false, "\n", "")
	return 0, nil
}

// Register installs the tips hook and command. Calling it again is safe, also
// after hook.Reset: the hook de-duplicates within a call.
func Register() {
	hook.After("extensions.progress.rows", 0, under)
	command.Register(command.Command{
		Name:        "tips",
		Description: "List all tips",
		Run:         tipsCommand,
	})
}
