// Package statusline is g0lite's port of g0lite's extensions/statusline.py: short
// items in rows right above the input box, and the /statusline command that
// chooses and orders them.
//
// Hook contracts:
//
//	extensions.statusline.items  extensible; the base result is an empty
//	    map[string]Item. After hooks add items with
//	    call.Result.(map[string]statusline.Item)[name] = statusline.Item{...}.
//	extensions.input.refresh     before hook; collects the items once and fills
//	    the bar with the visible texts of the arrangement.
//	extensions.input.above       after hook; appends the packed, styled rows of
//	    the bar.
//
// RegisterItem records an item's default position for Arranged. Items added
// directly through a raw hook of extensions.statusline.items follow the
// registered items, sorted by name.
package statusline

import (
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/ui"
)

// LINE stands for the line in the dialog rows: what is under it is not shown.
const LINE = ""

// Item is one item of the status line.
type Item struct {
	Text  string // what is shown: one short line; nothing is shown while it is empty
	Title string // what it is called where items are listed; its name when empty
	Off   bool   // not shown until the user turns it on
}

type registered struct {
	name  string
	order int
	seq   int
}

var (
	mu           sync.Mutex
	registry     []registered
	registeredFn = map[string]func() Item{}
	regSeq       int
	draft        []string
	draftOn      bool
	bar          []string
)

// RegisterItem adds a status item. It registers an after hook of
// extensions.statusline.items at order and keeps the item's default position:
// lower orders come first, then registration order. Calling it again for the
// same name replaces the function and order.
func RegisterItem(name string, order int, fn func() Item) {
	if fn == nil {
		return
	}
	mu.Lock()
	found := false
	for i := range registry {
		if registry[i].name == name {
			registry[i].order = order
			found = true
			break
		}
	}
	if !found {
		regSeq++
		registry = append(registry, registered{name: name, order: order, seq: regSeq})
	}
	registeredFn[name] = fn
	sort.SliceStable(registry, func(i, j int) bool {
		if registry[i].order != registry[j].order {
			return registry[i].order < registry[j].order
		}
		return registry[i].seq < registry[j].seq
	})
	mu.Unlock()
	hook.After("extensions.statusline.items", order, func(c *hook.Call) {
		if c.Extras == nil {
			c.Extras = map[string]any{}
		}
		key := "statusline.item." + name
		if c.Extras[key] == true {
			return
		}
		mu.Lock()
		f := registeredFn[name]
		mu.Unlock()
		if f == nil {
			return
		}
		c.Extras[key] = true
		m, ok := c.Result.(map[string]Item)
		if !ok || m == nil {
			m = map[string]Item{}
			c.Result = m
		}
		m[name] = f()
	})
}

// Items returns all status items by name: extensions add theirs to the result
// of extensions.statusline.items. It is empty by itself.
func Items() map[string]Item {
	res, err := hook.Do("extensions.statusline.items", nil, func(c *hook.Call) error {
		c.SetResult(map[string]Item{})
		return nil
	})
	if err == nil {
		if m, ok := res.(map[string]Item); ok && m != nil {
			return m
		}
	}
	// Fallback to the registered items when the hook call failed.
	out := map[string]Item{}
	mu.Lock()
	fns := make(map[string]func() Item, len(registeredFn))
	for name, fn := range registeredFn {
		fns[name] = fn
	}
	regs := append([]registered(nil), registry...)
	mu.Unlock()
	for _, r := range regs {
		if fn := fns[r.name]; fn != nil {
			out[r.name] = fn()
		}
	}
	return out
}

// defaultOrder lists available names: registered items in their saved default
// order, then any other items sorted by name.
func defaultOrder(available map[string]Item) []string {
	mu.Lock()
	regs := append([]registered(nil), registry...)
	mu.Unlock()
	seen := map[string]bool{}
	out := make([]string, 0, len(available))
	for _, r := range regs {
		if _, ok := available[r.name]; ok && !seen[r.name] {
			out = append(out, r.name)
			seen[r.name] = true
		}
	}
	var rest []string
	for name := range available {
		if !seen[name] {
			rest = append(rest, name)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// stringList reads a JSON string list from config.
func stringList(v any) []string {
	switch x := v.(type) {
	case []string:
		return append([]string{}, x...)
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// statusConfig reads status.order and status.off from the config.
func statusConfig() (order, off []string) {
	settings, err := config.Load()
	if err != nil {
		return nil, nil
	}
	status, _ := settings["status"].(map[string]any)
	if status == nil {
		return nil, nil
	}
	return stringList(status["order"]), stringList(status["off"])
}

// ArrangedNames returns the shown and hidden item names in order. New items
// follow the saved ones, on unless marked off. While the /statusline dialog is
// open, its draft arrangement is returned instead.
func ArrangedNames(available map[string]Item) (on, off []string) {
	mu.Lock()
	d := append([]string(nil), draft...)
	active := draftOn
	mu.Unlock()
	if active {
		on, off = []string{}, []string{}
		for i, name := range d {
			if name == LINE {
				return append(on, d[:i]...), append(off, d[i+1:]...)
			}
		}
		return append(on, d...), off
	}
	on, off = []string{}, []string{}
	order, offCfg := statusConfig()
	inOff := map[string]bool{}
	for _, name := range offCfg {
		if _, ok := available[name]; ok {
			off = append(off, name)
			inOff[name] = true
		}
	}
	inOn := map[string]bool{}
	for _, name := range order {
		if _, ok := available[name]; ok && !inOff[name] {
			on = append(on, name)
			inOn[name] = true
		}
	}
	for _, name := range defaultOrder(available) {
		if !inOn[name] && !inOff[name] {
			if available[name].Off {
				off = append(off, name)
			} else {
				on = append(on, name)
			}
		}
	}
	return on, off
}

// Arranged applies status.order and status.off to available and returns the
// visible item texts in order (items with an empty Text are left out).
func Arranged(available map[string]Item) []string {
	on, _ := ArrangedNames(available)
	texts := make([]string, 0, len(on))
	for _, name := range on {
		if item, ok := available[name]; ok && item.Text != "" {
			texts = append(texts, item.Text)
		}
	}
	return texts
}

// Pack lays texts out in rows, each row holding its texts two spaces apart and
// no wider than width. A text is never broken: it joins the first row that has
// room for it, or starts a new one, which the box cuts if it is too wide.
func Pack(texts []string, width int) [][]string {
	packed := [][]string{}
	for _, text := range texts {
		room := -1
		for i, row := range packed {
			if inputbox.Cells(strings.Join(row, "  "))+2+inputbox.Cells(text) <= width {
				room = i
				break
			}
		}
		if room < 0 {
			packed = append(packed, []string{text})
		} else {
			packed[room] = append(packed[room], text)
		}
	}
	return packed
}

// Look styles an item as it is drawn: its first character, the mark, in
// highlight, the rest in the input box's hint style.
func Look(text string) string {
	first, rest := "", ""
	if text != "" {
		r, size := utf8.DecodeRuneInString(text)
		first, rest = string(r), text[size:]
	}
	return "\x1b[" + ui.COLORS["highlight"] + "m" + first + "\x1b[39;" + inputbox.Style("hint") + "m" + rest + "\x1b[22m"
}

// Bar returns the visible item texts of the last refresh.
func Bar() []string {
	mu.Lock()
	defer mu.Unlock()
	return append([]string{}, bar...)
}

// Above returns the status line rows for box: the packed bar, each item drawn
// as Look gives it, two spaces apart.
func Above(box *inputbox.Box) []string {
	mu.Lock()
	texts := append([]string{}, bar...)
	mu.Unlock()
	if len(texts) == 0 {
		return []string{}
	}
	width := 80
	if box != nil && box.Width > 0 {
		width = box.Width
	}
	rows := []string{}
	for _, row := range Pack(texts, width) {
		styled := make([]string, len(row))
		for i, text := range row {
			styled[i] = Look(text)
		}
		rows = append(rows, strings.Join(styled, "  "))
	}
	return rows
}

// ask collects the items once per input refresh and keeps the visible texts.
func ask() {
	available := Items()
	on, _ := ArrangedNames(available)
	texts := make([]string, 0, len(on))
	for _, name := range on {
		if item, ok := available[name]; ok && item.Text != "" {
			texts = append(texts, item.Text)
		}
	}
	mu.Lock()
	bar = texts
	mu.Unlock()
}

func askHook(c *hook.Call) {
	if c.Extras == nil {
		c.Extras = map[string]any{}
	}
	if c.Extras["statusline.asked"] == true {
		return
	}
	c.Extras["statusline.asked"] = true
	ask()
}

func addAbove(c *hook.Call) {
	if c.Extras == nil {
		c.Extras = map[string]any{}
	}
	if c.Extras["statusline.above"] == true {
		return
	}
	c.Extras["statusline.above"] = true
	var box *inputbox.Box
	if len(c.Args) > 0 {
		box, _ = c.Args[0].(*inputbox.Box)
	}
	rows := Above(box)
	if len(rows) == 0 {
		return
	}
	cur, _ := c.Result.([]string)
	c.Result = append(append([]string{}, cur...), rows...)
}

// Register installs the status line hooks and the statusline command. Calling
// it again is safe, also after hook.Reset: hooks de-duplicate within a call.
func Register() {
	hook.Before("extensions.input.refresh", 0, askHook)
	hook.Before("extensions.input.above", 0, askHook)
	hook.After("extensions.input.above", 0, addAbove)
	registerCommand()
}

// setDraft makes rows the draft arrangement shown above the dialog.
func setDraft(rows []string) {
	mu.Lock()
	draft = append([]string(nil), rows...)
	draftOn = true
	mu.Unlock()
}

// clearDraft drops the draft arrangement.
func clearDraft() {
	mu.Lock()
	draft = nil
	draftOn = false
	mu.Unlock()
}

// resetForTest clears package state so tests can start clean.
func resetForTest() {
	mu.Lock()
	registry = nil
	registeredFn = map[string]func() Item{}
	regSeq = 0
	draft = nil
	draftOn = false
	bar = nil
	mu.Unlock()
}
