package statusline

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/ui"
)

const dialogLabel = "Status line: ← → move, Enter saves"

func registerCommand() {
	command.Register(command.Command{
		Name:        "statusline",
		Description: "Choose and order the items of the status line: statusline [<item> ...]",
		Run:         runStatusline,
	})
}

// lineIndex returns where LINE sits in rows.
func lineIndex(rows []string) int {
	for i, name := range rows {
		if name == LINE {
			return i
		}
	}
	return len(rows)
}

// choices builds the dialog's entries: items by title, a shown one with its
// position beside it, and the line as wide as they are, muted.
func choices(rows []string, available map[string]Item) []inputbox.Choice {
	titles := make(map[string]string, len(available))
	width := 0
	for name, item := range available {
		title := item.Title
		if title == "" {
			title = name
		}
		titles[name] = title
		if n := utf8.RuneCountInString(title); n > width {
			width = n
		}
	}
	label := " off below "
	if pad := width + 7 - utf8.RuneCountInString(label); pad > 0 {
		left := pad / 2
		label = strings.Repeat("─", left) + label + strings.Repeat("─", pad-left)
	}
	line := "\x1b[" + inputbox.Style("hint") + "m" + label + "\x1b[22m"
	split := lineIndex(rows)
	out := make([]inputbox.Choice, 0, len(rows))
	for at, name := range rows {
		var text string
		title := titles[name]
		if title == "" {
			title = name
		}
		switch {
		case at < split:
			pad := width - utf8.RuneCountInString(title)
			if pad < 0 {
				pad = 0
			}
			text = title + strings.Repeat(" ", pad) + fmt.Sprintf("  ‹ %d ›", at+1)
		case name != "":
			text = title
		default:
			text = line
		}
		out = append(out, inputbox.Choice{Text: text})
	}
	return out
}

// dialogFor builds the /statusline dialog over rows. Left and Right carry the
// highlighted item up and down, across the line too; the line stays. While a
// filter is typed, Left and Right move in it.
func dialogFor(rows []string, available map[string]Item) *inputbox.Box {
	dialog := &inputbox.Box{
		Label:   dialogLabel,
		Choices: choices(rows, available),
	}
	dialog.OnKey = func(d *inputbox.Box, key string) bool {
		if (key != "left" && key != "right") || d.Text != "" {
			return false
		}
		at := d.Picked()
		if at < 0 || at >= len(rows) {
			return true
		}
		to := at + 1
		if key == "left" {
			to = at - 1
		}
		if rows[at] != LINE && to >= 0 && to < len(rows) {
			rows[at], rows[to] = rows[to], rows[at]
			setDraft(rows)
			d.Choices = choices(rows, available)
			pick := to
			d.Pick = &pick
			inputbox.Refresh()
		}
		return true
	}
	return dialog
}

func saveStatus(order, off []string) error {
	if order == nil {
		order = []string{}
	}
	if off == nil {
		off = []string{}
	}
	return config.Save(map[string]any{
		"status": map[string]any{
			"order": order,
			"off":   off,
		},
	}, true)
}

func runStatusline(args string) (int, error) {
	available := Items()
	names := strings.Fields(args)
	if len(names) > 0 {
		var unknown []string
		for _, name := range names {
			if _, ok := available[name]; !ok {
				unknown = append(unknown, name)
			}
		}
		if len(unknown) > 0 {
			return 1, fmt.Errorf("No status item %s. The items are: %s",
				strings.Join(unknown, " "), strings.Join(defaultOrder(available), " "))
		}
		in := make(map[string]bool, len(names))
		for _, name := range names {
			in[name] = true
		}
		off := []string{}
		for _, name := range defaultOrder(available) {
			if !in[name] {
				off = append(off, name)
			}
		}
		if err := saveStatus(names, off); err != nil {
			return 1, err
		}
		inputbox.Refresh()
	}
	on, off := ArrangedNames(available)
	if len(names) > 0 || !inputbox.Asking() {
		text := strings.Join(on, " ")
		if len(off) > 0 {
			text += "  off: " + strings.Join(off, " ")
		}
		ui.Write(text, false, "\n", "")
		return 0, nil
	}
	rows := make([]string, 0, len(on)+1+len(off))
	rows = append(rows, on...)
	rows = append(rows, LINE)
	rows = append(rows, off...)
	setDraft(rows)
	dialog := dialogFor(rows, available)
	var runErr error
	func() {
		defer func() {
			clearDraft()
			inputbox.Refresh()
		}()
		_, ok, err := inputbox.Run(context.Background(), dialog)
		if err != nil {
			runErr = err
			return
		}
		if ok {
			onNow, offNow := ArrangedNames(available)
			if err := saveStatus(onNow, offNow); err != nil {
				runErr = err
			}
		}
	}()
	if runErr != nil {
		return 1, runErr
	}
	return 0, nil
}
