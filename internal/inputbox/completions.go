package inputbox

import (
	"sort"
	"strings"

	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/hook"
)

// Completions returns the menu entries as (text, description): the choices
// holding every typed word, commands for a `/prefix`, or behind a command and a
// space its options for the word that is typed.
func Completions(box *Box) []Choice {
	res, err := hook.Do("extensions.input.completions", []any{box}, func(c *hook.Call) error {
		b, _ := c.Args[0].(*Box)
		if b != nil {
			c.SetResult(completionsImpl(b))
		}
		return nil
	})
	if err == nil {
		if v, ok := res.([]Choice); ok {
			return v
		}
	}
	return completionsImpl(box)
}

func completionsImpl(box *Box) []Choice {
	mu.Lock()
	text := box.Text
	choices := box.Choices
	if choices != nil {
		choices = append([]Choice(nil), choices...)
	}
	mu.Unlock()
	if choices != nil {
		words := strings.Fields(strings.ToLower(text))
		out := []Choice{}
		for _, entry := range choices {
			hay := strings.ToLower(entry.Text + " " + entry.Description)
			ok := true
			for _, word := range words {
				if !strings.Contains(hay, word) {
					ok = false
					break
				}
			}
			if ok {
				out = append(out, entry)
			}
		}
		return out
	}
	if !strings.HasPrefix(text, "/") || strings.Contains(text, "\n") {
		return []Choice{}
	}
	body := text[1:]
	name, word, hasSpace := strings.Cut(body, " ")
	if hasSpace {
		options := map[string]string{}
		if cmd, ok := command.Find(name); ok {
			options = cmd.Options
		}
		keys := make([]string, 0, len(options))
		for option := range options {
			if strings.HasPrefix(option, word) {
				keys = append(keys, option)
			}
		}
		sort.Strings(keys)
		out := make([]Choice, 0, len(keys))
		for _, option := range keys {
			out = append(out, Choice{option, options[option]})
		}
		return out
	}
	cmds, err := command.List()
	if err != nil {
		cmds = map[string]command.Command{}
	}
	names := make([]string, 0, len(cmds))
	for key := range cmds {
		names = append(names, key)
	}
	sort.Strings(names)
	out := []Choice{}
	for _, key := range names {
		cmd := cmds[key]
		match := ""
		if strings.HasPrefix(cmd.Name, name) {
			match = cmd.Name
		} else {
			for _, alias := range cmd.Aliases {
				if strings.HasPrefix(alias, name) {
					match = alias
					break
				}
			}
		}
		if match != "" {
			out = append(out, Choice{"/" + match, cmd.Description})
		}
	}
	return out
}

// Row is one menu row: the columns it uses and its styled text.
type Row struct {
	Used int
	Text string
}

// Listing returns the menu as rows of at most height rows, scrolled to keep the
// highlight in view, with the highlighted entry's description wrapped under it
// and a scrollbar in the last column when entries are out of view.
func Listing(box *Box, columns, height int) []Row {
	res, err := hook.Do("extensions.input.listing", []any{box, columns, height}, func(c *hook.Call) error {
		b, _ := c.Args[0].(*Box)
		cols, _ := c.Args[1].(int)
		h, _ := c.Args[2].(int)
		if b != nil {
			c.SetResult(listingImpl(b, cols, h))
		}
		return nil
	})
	if err == nil {
		if v, ok := res.([]Row); ok {
			return v
		}
	}
	return listingImpl(box, columns, height)
}

func listingImpl(box *Box, columns, height int) []Row {
	if height < 1 {
		height = 1
	}
	menu := Completions(box)
	if len(menu) == 0 {
		return []Row{}
	}
	mu.Lock()
	pick := pickedLocked(box)
	first := box.First
	mu.Unlock()
	at := 0
	if pick >= 0 {
		at = pick
	}
	if at >= len(menu) {
		at = len(menu) - 1
	}
	if !(first-1 <= at && at <= first+height) {
		first = min(at-height/2, len(menu)-height)
	}
	first = max(0, min(max(first, at-height+1), at))
	storedFirst := first
	mu.Lock()
	box.First = storedFirst
	mu.Unlock()

	names := 0
	for _, entry := range menu {
		if c := Cells(entry.Text); c > names {
			names = c
		}
	}
	room := max(1, columns-5-names)
	var full []string
	if pick >= 0 && room >= 20 {
		desc := menu[at].Description
		for _, r := range Rows(desc, room) {
			if r[0] < r[1] {
				full = append(full, runeSlice(desc, r[0], r[1]))
				if len(full) >= 1+height/2 {
					break
				}
			}
		}
	}
	last := min(first+height, len(menu))
	over := max(0, last-first+len(full)-1-height)
	below := min(over, last-1-at)
	if below < 0 {
		below = 0
	}
	last -= below
	first += over - below
	if first < 0 {
		first = 0
	}
	if last > len(menu) {
		last = len(menu)
	}
	lines := []Row{}
	for index := first; index < last; index++ {
		entry := menu[index]
		pad := names - Cells(entry.Text)
		if pad < 0 {
			pad = 0
		}
		prefix := " " + entry.Text + strings.Repeat(" ", pad) + "  "
		var parts []string
		if index == pick && len(full) > 0 {
			parts = full
		} else {
			parts = []string{Cut(entry.Description, room)}
		}
		entryText := prefix
		for _, part := range parts {
			joined := entryText + part
			var line string
			if index == pick {
				line = Paint("pick", joined)
			} else {
				line = entryText + Paint("hint", part)
			}
			lines = append(lines, Row{Used: Cells(joined), Text: line})
			entryText = strings.Repeat(" ", Cells(prefix))
		}
	}
	if len(menu) > height {
		size := max(1, len(lines)*height/len(menu))
		top := 0
		if len(menu)-height > 0 {
			top = (len(lines) - size) * storedFirst / (len(menu) - height)
		}
		marks := make([]string, len(lines))
		for row := range lines {
			if top <= row && row < top+size {
				marks[row] = Paint("thumb", "┃")
			} else {
				marks[row] = Paint("track", "│")
			}
		}
		for i, row := range lines {
			padding := columns - 1 - row.Used
			if padding < 0 {
				padding = 0
			}
			lines[i] = Row{Used: columns, Text: row.Text + RESET + strings.Repeat(" ", padding) + marks[i]}
		}
	}
	return lines
}
