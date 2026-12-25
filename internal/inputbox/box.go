package inputbox

import (
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/k1lgor/g0lite/internal/hook"
)

// Choice is one menu entry: its text and a description shown beside or under it.
type Choice struct {
	Text        string
	Description string
}

// Snapshot is one undo/redo state: text, cursor and selection anchor.
type Snapshot struct {
	Text   string
	Cursor int
	Anchor *int
}

// Box is the state of one prompt: the session's input box, or a dialog with a
// label, choices or a secret.
type Box struct {
	Text     string
	Label    string   // a dialog's question, shown above the text
	Choices  []Choice // nil when not a choice dialog; a non-nil empty slice shows the note
	Note     string   // shown where the menu goes while it has no entries, such as "Loading..."
	Secret   bool     // show dots in place of the text
	KeysOnly bool     // a dialog that takes keys, not text
	OnKey    func(box *Box, key string) bool
	History  []string // earlier inputs to step through
	Cursor   int      // rune index into Text
	Anchor   *int     // where the selection started; nil when none
	Pick     *int     // highlighted menu entry; nil when none yet
	Past     *int     // history entry being shown; nil when not browsing
	Undo     []Snapshot
	Redo     []Snapshot
	Typing   bool // the next character continues this word
	Done     bool
	Result   *string
	Width    int   // of the text area, set on every draw
	Top      int   // first visible row when the text is taller than the terminal
	First    int   // first visible menu entry
	Drawn    []int // columns used by each row of the box on screen
	Extras   map[string]any

	draft    *draftState
	finish   chan struct{}
	finished bool
}

type draftState struct {
	text       string
	undo, redo []Snapshot
}

var (
	mu       sync.Mutex
	handlers = map[string][]func(*Box, string) bool{}
)

func intPtr(v int) *int { return &v }

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneSnapshots(s []Snapshot) []Snapshot {
	if len(s) == 0 {
		return nil
	}
	out := make([]Snapshot, len(s))
	for i, snap := range s {
		out[i] = Snapshot{Text: snap.Text, Cursor: snap.Cursor, Anchor: cloneIntPtr(snap.Anchor)}
	}
	return out
}

func clampCursor(b *Box) int {
	n := runeLen(b.Text)
	c := b.Cursor
	if c < 0 {
		return 0
	}
	if c > n {
		return n
	}
	return c
}

func selectionLocked(b *Box) (int, int) {
	anchor := b.Cursor
	if b.Anchor != nil {
		anchor = *b.Anchor
	}
	if anchor < b.Cursor {
		return anchor, b.Cursor
	}
	return b.Cursor, anchor
}

// Selection returns the selected rune range (low, high); low == high when nothing is selected.
func (b *Box) Selection() (int, int) {
	mu.Lock()
	defer mu.Unlock()
	return selectionLocked(b)
}

func pickedLocked(b *Box) int {
	if b.Choices == nil {
		if b.Pick == nil {
			return -1
		}
		return *b.Pick
	}
	if b.Pick == nil {
		return 0
	}
	return *b.Pick
}

// Picked returns the highlighted menu entry, or -1 when none is highlighted.
// Among choices there always is one (0 by default).
func (b *Box) Picked() int {
	mu.Lock()
	defer mu.Unlock()
	return pickedLocked(b)
}

// TextValue returns the current text.
func (b *Box) TextValue() string {
	mu.Lock()
	defer mu.Unlock()
	return b.Text
}

// SetText replaces the text, puts the cursor at its end and clears any selection.
func (b *Box) SetText(text string) {
	mu.Lock()
	defer mu.Unlock()
	b.Text = text
	b.Cursor = runeLen(text)
	b.Anchor = nil
}

func allSpace(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func editLocked(b *Box, start, end int, new string, typing bool) {
	n := runeLen(b.Text)
	if start < 0 {
		start = 0
	}
	if start > n {
		start = n
	}
	if end < start {
		end = start
	}
	if end > n {
		end = n
	}
	text := runeSlice(b.Text, 0, start) + new + runeSlice(b.Text, end, n)
	if !b.Secret && text != b.Text {
		if !(typing && b.Typing) {
			b.Undo = append(b.Undo, Snapshot{Text: b.Text, Cursor: b.Cursor, Anchor: cloneIntPtr(b.Anchor)})
			if len(b.Undo) > 100 {
				b.Undo = append([]Snapshot(nil), b.Undo[len(b.Undo)-100:]...)
			}
		}
		b.Redo = nil
	}
	b.Typing = typing && !allSpace(new)
	b.Text = text
	b.Cursor = start + runeLen(new)
	b.Anchor = nil
	b.Pick = nil
}

// Edit replaces the stretch of text [start, end) with new and leaves the cursor
// behind it. The new text defaults to "".
func (b *Box) Edit(start, end int, new ...string) {
	text := ""
	if len(new) > 0 {
		text = new[0]
	}
	mu.Lock()
	defer mu.Unlock()
	editLocked(b, start, end, text, false)
}

func resetLocked(b *Box, text string) {
	b.Text = text
	b.Cursor = runeLen(text)
	b.Typing = false
	b.Anchor = nil
	b.Pick = nil
	b.Past = nil
	b.draft = nil
	b.Undo = nil
	b.Redo = nil
}

// Reset forgets edits and history position on submission, including a queued message.
func (b *Box) Reset(text ...string) {
	t := ""
	if len(text) > 0 {
		t = text[0]
	}
	mu.Lock()
	defer mu.Unlock()
	resetLocked(b, t)
}

// Insert types or pastes text at the cursor, replacing the selection. Pasted text
// has line breaks normalized, tabs turned into four spaces and other control
// characters dropped.
func Insert(box *Box, text string, paste ...bool) {
	p := false
	if len(paste) > 0 {
		p = paste[0]
	}
	hook.Do("extensions.input.insert", []any{box, text, p}, func(c *hook.Call) error {
		b, _ := c.Args[0].(*Box)
		t, _ := c.Args[1].(string)
		pp, _ := c.Args[2].(bool)
		if b != nil {
			insertImpl(b, t, pp)
		}
		return nil
	})
}

func insertImpl(box *Box, text string, paste bool) {
	mu.Lock()
	onKey := box.OnKey
	mu.Unlock()
	if onKey != nil && onKey(box, text) {
		return
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.ReplaceAll(text, "\t", "    ")
	var sb strings.Builder
	for _, r := range text {
		if r == '\n' || unicode.IsPrint(r) {
			sb.WriteRune(r)
		}
	}
	clean := sb.String()
	mu.Lock()
	if box.Extras == nil {
		box.Extras = map[string]any{}
	}
	low, high := selectionLocked(box)
	typing := !paste && runeLen(clean) == 1 && clean != "\n"
	editLocked(box, low, high, clean, typing)
	mu.Unlock()
}

// On registers a handler of a key, named as in KEYS. The handler registered last
// is asked first; a key nobody took is applied by Press.
func On(key string, handler func(box *Box, key string) bool) {
	if handler == nil {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	handlers[key] = append([]func(*Box, string) bool{handler}, handlers[key]...)
}

// Press applies one key, named as in KEYS: the box's own OnKey first, then the
// handlers of the key, then what the key does in the box.
func Press(box *Box, key string) {
	hook.Do("extensions.input.press", []any{box, key}, func(c *hook.Call) error {
		b, _ := c.Args[0].(*Box)
		k, _ := c.Args[1].(string)
		if b != nil {
			pressImpl(b, k)
		}
		return nil
	})
}

func wordStartLocked(b *Box) int {
	r := []rune(b.Text)
	i := clampCursor(b)
	for i > 0 && unicode.IsSpace(r[i-1]) {
		i--
	}
	if i == 0 {
		return 0
	}
	for i > 0 && !unicode.IsSpace(r[i-1]) {
		i--
	}
	return i
}

func wordEndLocked(b *Box) int {
	r := []rune(b.Text)
	c := clampCursor(b)
	n := len(r)
	i := c
	for i < n && unicode.IsSpace(r[i]) {
		i++
	}
	if i == n {
		return n
	}
	for i < n && !unicode.IsSpace(r[i]) {
		i++
	}
	return i
}

func moveHomeLocked(b *Box) int {
	r := []rune(b.Text)
	for i := clampCursor(b) - 1; i >= 0; i-- {
		if r[i] == '\n' {
			return i + 1
		}
	}
	return 0
}

func moveEndLocked(b *Box) int {
	r := []rune(b.Text)
	c := clampCursor(b)
	for i := c; i < len(r); i++ {
		if r[i] == '\n' {
			return i
		}
	}
	return len(r)
}

func pressImpl(box *Box, key string) {
	mu.Lock()
	box.Typing = false
	onKey := box.OnKey
	hs := append([]func(*Box, string) bool(nil), handlers[key]...)
	mu.Unlock()
	if onKey != nil && onKey(box, key) {
		return
	}
	for _, h := range hs {
		if h(box, key) {
			return
		}
	}

	menu := Completions(box)
	move := strings.TrimPrefix(key, "shift+")

	if len(menu) > 0 && (key == "up" || key == "down") {
		mu.Lock()
		pick := pickedLocked(box)
		step := 1
		if key == "up" {
			step = -1
		}
		if pick < 0 {
			if step > 0 {
				pick = 0
			} else {
				pick = len(menu) - 1
			}
		} else {
			pick = (pick + step) % len(menu)
			if pick < 0 {
				pick += len(menu)
			}
		}
		box.Pick = intPtr(pick)
		mu.Unlock()
		return
	}
	if key == "undo" || key == "redo" {
		mu.Lock()
		var take, keep *[]Snapshot
		if key == "undo" {
			take, keep = &box.Undo, &box.Redo
		} else {
			take, keep = &box.Redo, &box.Undo
		}
		if len(*take) > 0 {
			*keep = append(*keep, Snapshot{Text: box.Text, Cursor: box.Cursor, Anchor: cloneIntPtr(box.Anchor)})
			snap := (*take)[len(*take)-1]
			*take = (*take)[:len(*take)-1]
			box.Text = snap.Text
			box.Cursor = snap.Cursor
			box.Anchor = cloneIntPtr(snap.Anchor)
			box.Pick = nil
		}
		mu.Unlock()
		return
	}
	if move == "up" || move == "down" {
		step := -1
		if move == "down" {
			step = 1
		}
		mu.Lock()
		if key == move {
			box.Anchor = nil
		} else if box.Anchor == nil {
			box.Anchor = intPtr(box.Cursor)
		}
		mu.Unlock()
		pos := verticalBox(box, step)
		mu.Lock()
		if pos < 0 {
			pos = 0
		}
		if n := runeLen(box.Text); pos > n {
			pos = n
		}
		box.Cursor = pos
		mu.Unlock()
		return
	}
	switch move {
	case "left", "right", "home", "end", "ctrl+left", "ctrl+right", "ctrl+up", "ctrl+down":
		mu.Lock()
		if key == move {
			box.Anchor = nil
		} else if box.Anchor == nil {
			box.Anchor = intPtr(box.Cursor)
		}
		var pos int
		switch move {
		case "left":
			pos = box.Cursor - 1
		case "right":
			pos = box.Cursor + 1
		case "home":
			pos = moveHomeLocked(box)
		case "end":
			pos = moveEndLocked(box)
		case "ctrl+left":
			pos = wordStartLocked(box)
		case "ctrl+right":
			pos = wordEndLocked(box)
		case "ctrl+up":
			pos = 0
		case "ctrl+down":
			pos = runeLen(box.Text)
		}
		n := runeLen(box.Text)
		if pos < 0 {
			pos = 0
		}
		if pos > n {
			pos = n
		}
		box.Cursor = pos
		mu.Unlock()
		return
	}
	switch key {
	case "backspace", "delete", "ctrl+backspace", "ctrl+delete":
		mu.Lock()
		var s, e int
		if box.Anchor != nil {
			s, e = selectionLocked(box)
		} else {
			switch key {
			case "backspace":
				s, e = box.Cursor-1, box.Cursor
			case "delete":
				s, e = box.Cursor, box.Cursor+1
			case "ctrl+backspace":
				s, e = wordStartLocked(box), box.Cursor
			case "ctrl+delete":
				s, e = box.Cursor, wordEndLocked(box)
			}
		}
		if s < 0 {
			s = 0
		}
		editLocked(box, s, e, "", false)
		mu.Unlock()
		return
	}
	if key == "newline" {
		Insert(box, "\n", false)
		return
	}

	mu.Lock()
	defer mu.Unlock()
	pick := pickedLocked(box)
	text := box.Text
	choices := box.Choices
	start := 0
	if choices == nil {
		if idx := strings.LastIndexByte(text, ' '); idx >= 0 {
			start = utf8.RuneCountInString(text[:idx]) + 1
		}
	}
	if key == "tab" && len(menu) > 0 {
		p := pick
		if p < 0 {
			p = 0
		}
		if p >= len(menu) {
			p = len(menu) - 1
		}
		editLocked(box, start, runeLen(box.Text), menu[p].Text, false)
		return
	}
	if key == "enter" {
		allow := false
		if choices != nil {
			allow = len(menu) > 0
		} else {
			allow = strings.TrimSpace(text) != "" || box.Label != ""
		}
		if allow {
			var result string
			if pick < 0 || len(menu) == 0 {
				result = box.Text
			} else {
				p := pick
				if p >= len(menu) {
					p = len(menu) - 1
				}
				result = runeSlice(box.Text, 0, start) + menu[p].Text
			}
			box.Result = &result
			resetLocked(box, result)
			box.Done = true
		}
	}
}

// Vertical returns the cursor position one rendered row up (-1) or down (1), in
// the same column; on the first or last row it is the first or last character,
// and from there history.
func Vertical(box *Box, step int) int { return verticalBox(box, step) }

func verticalBox(box *Box, step int) int {
	mu.Lock()
	text := box.Text
	cursor := clampCursor(box)
	hasAnchor := box.Anchor != nil
	width := box.Width
	if width <= 0 {
		width = 80
	}
	mu.Unlock()
	table := Rows(text, width)
	if len(table) == 0 {
		table = [][2]int{{0, 0}}
	}
	here := rowOf(table, cursor)
	if here+step < 0 || here+step >= len(table) {
		edge := 0
		if step >= 0 {
			edge = runeLen(text)
		}
		if cursor == edge && !hasAnchor {
			mu.Lock()
			recallLocked(box, step)
			c := box.Cursor
			mu.Unlock()
			return c
		}
		return edge
	}
	column := Cells(runeSlice(text, table[here][0], cursor))
	start, end := table[here+step][0], table[here+step][1]
	r := []rune(text)
	if end < len(r) && r[end] != '\n' {
		end--
	}
	position := start
	for position < end && Cells(runeSlice(text, start, position+1)) <= column {
		position++
	}
	return position
}

func recallLocked(box *Box, step int) {
	now := len(box.History)
	if box.Past != nil {
		now = *box.Past
	}
	if now+step < 0 || now+step > len(box.History) {
		return
	}
	if box.draft == nil {
		box.draft = &draftState{text: box.Text, undo: cloneSnapshots(box.Undo), redo: cloneSnapshots(box.Redo)}
	}
	p := now + step
	box.Past = &p
	if p == len(box.History) {
		box.Text = box.draft.text
		box.Undo = cloneSnapshots(box.draft.undo)
		box.Redo = cloneSnapshots(box.draft.redo)
		box.Past = nil
		box.draft = nil
	} else {
		box.Text = box.History[p]
		box.Undo = nil
		box.Redo = nil
	}
	if step < 0 {
		box.Cursor = 0
	} else {
		box.Cursor = runeLen(box.Text)
	}
}
