package inputbox

import (
	"context"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/ui"
)

func typedBox(steps ...string) *Box {
	return typedBoxW(80, steps...)
}

func typedBoxW(width int, steps ...string) *Box {
	box := &Box{Width: width}
	for _, step := range steps {
		if strings.HasPrefix(step, "<") && strings.HasSuffix(step, ">") && len(step) > 2 {
			Press(box, step[1:len(step)-1])
		} else {
			Insert(box, step)
		}
	}
	return box
}

func eq[T any](t *testing.T, got, want T, what string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %#v, want %#v", what, got, want)
	}
}

func TestWrapBreaksAfterSpacesOrInsideLongWords(t *testing.T) {
	eq(t, Wrap("aaaa bbbb cc", 9), []int{0, 5}, "wrap spaces")
	eq(t, Wrap("abcdefghijkl", 5), []int{0, 5, 10}, "wrap word")
	eq(t, Wrap("abcde", 5), []int{0, 5}, "full last row")
	eq(t, Wrap("\x1b[1maaaa\x1b[0m bbbb cc", 9), []int{0, 13}, "color codes")
	eq(t, Wrap("日本語日本語", 5), []int{0, 2, 4}, "wide chars")
	eq(t, Rows("aaaa bbbb cc\n\nx", 9), [][2]int{{0, 5}, {5, 12}, {13, 13}, {14, 15}}, "rows")
}

func TestUpAndDownMoveByRenderedRow(t *testing.T) {
	box := typedBoxW(9, "aaaa bbbb cc", "<left>", "<up>")
	eq(t, box.Cursor, 4, "up same column")
	Press(box, "up")
	eq(t, box.Cursor, 0, "first row to first char")
	Press(box, "down")
	Press(box, "down")
	eq(t, box.Cursor, 12, "last row to last char")
}

func TestSelectionAndWordKeys(t *testing.T) {
	eq(t, typedBox("hello world", "<shift+ctrl+left>", "X").Text, "hello X", "shift ctrl left")
	eq(t, typedBox("one two three", "<ctrl+backspace>").Text, "one two ", "ctrl backspace")
	eq(t, typedBox("one two", "<ctrl+up>", "<ctrl+delete>").Text, " two", "ctrl delete")
	eq(t, typedBox("ab", "<shift+left>", "<backspace>").Text, "a", "selection delete")
	eq(t, typedBox("a\tb\r\nc").Text, "a    b\nc", "paste normalization")
}

func TestEnterSubmitsAndCancelClearsThenEnds(t *testing.T) {
	if typedBox("  ", "<enter>").Done {
		t.Fatal("whitespace-only session text must not submit")
	}
	box := typedBox("hi", "<newline>", "there", "<enter>")
	if !box.Done || box.Result == nil || *box.Result != "hi\nthere" {
		t.Fatalf("submit: done=%v result=%v", box.Done, box.Result)
	}
	box = typedBox("draft", "<cancel>")
	if box.Done || box.Text != "" {
		t.Fatalf("first cancel: done=%v text=%q", box.Done, box.Text)
	}
	Press(box, "cancel")
	if !box.Done || box.Result != nil {
		t.Fatalf("second cancel: done=%v result=%v", box.Done, box.Result)
	}
}

func TestUndoRedoGroupsWordsAndRestoresSelection(t *testing.T) {
	undo := KEYS["\x1a"]
	redo := KEYS["\x19"]
	var steps []string
	for _, r := range "one two" {
		steps = append(steps, string(r))
	}
	box := typedBox(steps...)
	Press(box, undo)
	eq(t, box.Text, "one ", "undo text")
	eq(t, box.Cursor, 4, "undo cursor")
	eq(t, Hints(box), []string{"↵ Send", "⇧↵ Line", "^Z Undo", "^Y Redo"}, "hints")
	Press(box, redo)
	Press(box, "shift+ctrl+left")
	Insert(box, "paste\ntext")
	Press(box, undo)
	eq(t, box.Text, "one two", "undo selection text")
	eq(t, box.Cursor, 4, "undo selection cursor")
	if box.Anchor == nil || *box.Anchor != 7 {
		t.Fatalf("undo selection anchor: %v", box.Anchor)
	}
	Press(box, KEYS["\x1b[122;6u"])
	eq(t, box.Text, "one paste\ntext", "redo kitty text")
	eq(t, box.Cursor, 14, "redo kitty cursor")
	if box.Anchor != nil {
		t.Fatalf("redo should clear anchor, got %v", *box.Anchor)
	}
	Press(box, "cancel")
	Press(box, undo)
	eq(t, box.Text, "one paste\ntext", "undo clear")
	Insert(box, "!")
	Press(box, redo)
	eq(t, box.Text, "one paste\ntext!", "redo dropped")
}

func TestUndoIsBoundedAndSkipsSecrets(t *testing.T) {
	box := &Box{Width: 80}
	for i := 0; i < 101; i++ {
		Insert(box, "ab")
	}
	for i := 0; i < 101; i++ {
		Press(box, "undo")
	}
	eq(t, box.Text, "ab", "bounded undo")
	secret := &Box{Label: "Key", Secret: true, Width: 80}
	Insert(secret, "private")
	Press(secret, "cancel")
	Press(secret, "undo")
	eq(t, secret.Text, "", "secret text")
	if len(secret.Undo) != 0 {
		t.Fatalf("secret undo stack not empty: %v", secret.Undo)
	}
	eq(t, Hints(secret), []string{}, "secret hints")
}

func TestPasteAndCursorMovesBreakAWord(t *testing.T) {
	var steps []string
	for _, r := range "abc" {
		steps = append(steps, string(r))
	}
	steps = append(steps, "<left>", "X")
	box := typedBox(steps...)
	Insert(box, "Y", true)
	Insert(box, "Z")
	for _, want := range []string{"abXYc", "abXc", "abc", ""} {
		Press(box, "undo")
		eq(t, box.Text, want, "undo sequence")
	}
}

func TestHistoryIsReachedFromTheEdges(t *testing.T) {
	eq(t, Hints(&Box{}), []string{"/ Commands"}, "empty hints")
	box := typedBox("draft", "<ctrl+up>")
	box.History = []string{"first", "second"}
	Press(box, "up")
	eq(t, box.Text, "second", "up history")
	Press(box, "undo")
	eq(t, box.Text, "second", "no undo on recalled")
	Press(box, "up")
	eq(t, box.Text, "first", "older history")
	for i := 0; i < 4; i++ {
		Press(box, "down")
	}
	eq(t, box.Text, "draft", "back to draft")
	Press(box, "undo")
	eq(t, box.Text, "", "undo draft")
	eq(t, Hints(box), []string{"/ Commands", "↑ Previous", "^Y Redo"}, "hints after undo")
	Press(box, "redo")
	eq(t, box.Text, "draft", "redo draft")
	eq(t, Hints(box), []string{"↵ Send", "⇧↵ Line", "^Z Undo"}, "hints after redo")
}

func TestMenuFiltersPicksAndCompletes(t *testing.T) {
	command.Reset()
	defer command.Reset()
	command.Register(command.Command{Name: "hello", Description: "Say hello", Aliases: []string{"hi"}, Run: func(string) (int, error) { return 0, nil }})
	command.Register(command.Command{Name: "help", Description: "List commands", Run: func(string) (int, error) { return 0, nil }})
	eq(t, Completions(&Box{Text: "/he"}), []Choice{{"/hello", "Say hello"}, {"/help", "List commands"}}, "/he")
	eq(t, Completions(&Box{Text: "/hi"}), []Choice{{"/hi", "Say hello"}}, "/hi alias")
	eq(t, typedBox("/he", "<tab>").Text, "/hello", "tab complete")
	eq(t, typedBox("/he", "<tab>", "<undo>").Text, "/he", "tab complete undo")
	res := typedBox("/he", "<down>", "<down>", "<enter>").Result
	if res == nil || *res != "/help" {
		t.Fatalf("down down enter: %v", res)
	}
	res = typedBox("/he", "<up>", "<enter>").Result
	if res == nil || *res != "/help" {
		t.Fatalf("up enter: %v", res)
	}
	command.Register(command.Command{Name: "goal", Description: "Set a goal", Aliases: []string{"aim"}, Options: map[string]string{"pause": "Rest", "pick": "Choose", "resume": "Go on"}, Run: func(string) (int, error) { return 0, nil }})
	eq(t, Completions(&Box{Text: "/goal"}), []Choice{{"/goal", "Set a goal"}}, "/goal")
	eq(t, Completions(&Box{Text: "/aim p"}), []Choice{{"pause", "Rest"}, {"pick", "Choose"}}, "/aim p")
	eq(t, Completions(&Box{Text: "/goal fix this"}), []Choice{}, "no options")
	eq(t, Completions(&Box{Text: "/help "}), []Choice{}, "no options help")
	eq(t, typedBox("/goal r", "<tab>").Text, "/goal resume", "complete option")
	res = typedBox("/goal ", "<down>", "<down>", "<enter>").Result
	if res == nil || *res != "/goal pick" {
		t.Fatalf("option pick: %v", res)
	}
	res = typedBox("/goal ", "<enter>").Result
	if res == nil || *res != "/goal " {
		t.Fatalf("no pick enter: %v", res)
	}
}

func TestDialogTakesKeysBeforeTheBox(t *testing.T) {
	var seen []string
	box := &Box{Label: "List", Choices: []Choice{{"a", ""}, {"b", ""}}, OnKey: func(box *Box, key string) bool {
		seen = append(seen, key)
		return key != "down"
	}, Width: 80}
	for _, key := range []string{"left", "down"} {
		Press(box, key)
	}
	Insert(box, " ")
	eq(t, seen, []string{"left", "down", " "}, "seen keys")
	if box.Pick == nil || *box.Pick != 1 {
		t.Fatalf("pick: %v", box.Pick)
	}
	eq(t, box.Text, "", "text")
}

func TestDialogPicksOneOfItsChoices(t *testing.T) {
	choices := []Choice{{"apple", "red"}, {"banana", "yellow"}, {"cherry", "red"}}
	box := &Box{Label: "Fruit", Choices: choices, Width: 80}
	eq(t, Completions(box), choices, "all choices")
	Press(box, "enter")
	if box.Result == nil || *box.Result != "apple" {
		t.Fatalf("first choice: %v", box.Result)
	}
	box = &Box{Label: "Fruit", Choices: choices, Width: 80}
	Insert(box, "RED ch")
	eq(t, Completions(box), []Choice{{"cherry", "red"}}, "filter all words")
	Insert(box, "x")
	Press(box, "enter")
	if box.Done {
		t.Fatal("nothing matches, must not submit")
	}
	Press(box, "escape")
	if !box.Done || box.Result != nil {
		t.Fatalf("escape leaves: done=%v result=%v", box.Done, box.Result)
	}
}

func stripRow(text string) string {
	s := CODE.ReplaceAllString(text, "")
	s = strings.TrimRight(s, "│┃")
	return strings.TrimRightFunc(s, unicode.IsSpace)
}

func TestListingHighlightedEntryShowsDescriptionInFull(t *testing.T) {
	long := "one two three four five six seven eight nine ten eleven twelve"
	choices := make([]Choice, 12)
	for i := range choices {
		desc := "short"
		if i%2 == 1 {
			desc = long
		}
		choices[i] = Choice{"n" + itoa(i), desc}
	}
	box := &Box{Label: "List", Choices: choices, Width: 80}
	shown := func(height, columns int) []string {
		var out []string
		for _, r := range Listing(box, columns, height) {
			out = append(out, stripRow(r.Text))
		}
		return out
	}
	cut := " n1   one two three four fiv…"
	eq(t, shown(6, 31)[:3], []string{" n0   short", cut, " n2   short"}, "before pick")
	Press(box, "down")
	full := []string{" n1   one two three four", "      five six seven eight", "      nine ten eleven twelve"}
	eq(t, shown(6, 31), []string{" n0   short", full[0], full[1], full[2], " n2   short", " n3   one two three four fiv…"}, "after pick")
	for i := 0; i < 11; i++ {
		Press(box, "down")
	}
	for i := 0; i < 12; i++ {
		Press(box, "up")
	}
	eq(t, shown(6, 31)[1], cut, "back at start")
	box.Pick = intPtr(11)
	got := shown(6, 31)
	eq(t, got[len(got)-4:], []string{" n10  short", " n11  one two three four", full[1], full[2]}, "last entry")
	box.Pick = intPtr(1)
	eq(t, shown(2, 31), []string{" n1   one two three four", full[1]}, "height 2")
	eq(t, shown(6, 21)[:2], []string{" n0   short", " n1   one two thre…"}, "narrow")
	box.Choices = box.Choices[:2]
	eq(t, shown(20, 31), []string{" n0  short", " n1  one two three four five", "     six seven eight nine", "     ten eleven twelve"}, "short list grows")
	if strings.Contains(strings.Join(rawListing(box, 30, 20), ""), "│") {
		t.Fatal("no scrollbar when all entries are in view")
	}
	box = &Box{Label: "List", Choices: make([]Choice, 12), Width: 80}
	for i := range box.Choices {
		box.Choices[i] = Choice{"n" + itoa(i), ""}
	}
	thumb := Style("thumb")
	bars := func() string {
		var sb strings.Builder
		for _, r := range Listing(box, 30, 6) {
			idx := strings.LastIndex(r.Text, "\x1b[")
			if idx >= 0 && strings.Contains(r.Text[idx:], thumb) {
				sb.WriteString("#")
			} else {
				sb.WriteString(".")
			}
		}
		return sb.String()
	}
	seen := []string{bars()}
	for i := 0; i < 11; i++ {
		Press(box, "down")
		seen = append(seen, bars())
	}
	if seen[0] != "###..." || seen[5] != "###..." || seen[8] != ".###.." || seen[11] != "...###" {
		t.Fatalf("scrollbar positions: %v", seen)
	}
	for _, r := range Listing(box, 30, 6) {
		plain := CODE.ReplaceAllString(r.Text, "")
		if r.Used != 30 || (!strings.HasSuffix(plain, " │") && !strings.HasSuffix(plain, " ┃")) {
			t.Fatalf("scrollbar row: used=%d text=%q", r.Used, r.Text)
		}
	}
}

func rawListing(box *Box, columns, height int) []string {
	var out []string
	for _, r := range Listing(box, columns, height) {
		out = append(out, r.Text)
	}
	return out
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

func TestOutputIsLaidOutForTheWindowWrappedOrCut(t *testing.T) {
	cut := ui.CUT
	eq(t, Layout("aaaa bbbb cc\n\nx", 9, ""), []string{"aaaa ", "bbbb cc", "", "x"}, "wrapped")
	eq(t, Layout("aaaa bbbb cc"+cut+" 9s\nshort"+cut, 9, ""), []string{"aaaa …" + RESET + " 9s", "short"}, "cut")
	eq(t, Layout("\x1b[2maaaa bbbb\x1b[0m"+cut, 6, ""), []string{"\x1b[2maaaa …" + RESET}, "cut with colors")
	eq(t, Layout("aaaa bbbb cc", 9, "mine"), []string{"aaaa ", "bbbb cc"}, "unowned mark")
	hook.Before("extensions.input.layout", 0, func(c *hook.Call) {
		if len(c.Args) > 2 && c.Args[2] == "mine" {
			c.SetResult([]string{strings.ToUpper(c.Args[0].(string))})
		}
	})
	eq(t, Layout("aaaa bbbb cc", 9, "mine"), []string{"AAAA BBBB CC"}, "owned mark")
}

func TestKeyTablesAndScanner(t *testing.T) {
	for raw, name := range map[string]string{
		"\x1b[A": "up", "\x1b[1;5C": "ctrl+right", "\x1b[1;2D": "shift+left",
		"\x1b[1;6H": "shift+ctrl+home", "\x1b[3~": "delete", "\x7f": "backspace",
		"\x08": "ctrl+backspace", "\x1b\x7f": "ctrl+backspace",
		"\x1b[27;2;13~": "newline", "\x1b[13;2u": "newline",
		"\x1b[122;6u": "redo", "\x1bOQ": "f2", "\x1b[17~": "f6", "\x1b[24~": "f12",
		"\x1b[1~": "home", "\x1b[4~": "end",
	} {
		if got := KEYS[raw]; got != name {
			t.Errorf("KEYS[%q] = %q, want %q", raw, got, name)
		}
	}
	toks, rest, wait := scanTokens("ab\x1b[A\x1b[200~hi\tthere\x1b[201~")
	if wait != waitNone || rest != "" || len(toks) != 4 {
		t.Fatalf("tokens: %+v rest=%q wait=%d", toks, rest, wait)
	}
	if toks[0].raw != "a" || toks[1].raw != "b" || toks[2].raw != "\x1b[A" || !toks[3].paste || toks[3].content != "hi\tthere" {
		t.Fatalf("tokens content: %+v", toks)
	}
	toks, rest, wait = scanTokens("x\x1b[")
	if len(toks) != 1 || rest != "\x1b[" || wait != waitTimed {
		t.Fatalf("partial CSI: %+v rest=%q wait=%d", toks, rest, wait)
	}
	toks, rest, wait = scanTokens("x\x1b[200~abc")
	if len(toks) != 1 || rest != "\x1b[200~abc" || wait != waitPaste {
		t.Fatalf("partial paste: %+v rest=%q wait=%d", toks, rest, wait)
	}
	toks, rest, wait = scanTokens("\x1b")
	if len(toks) != 0 || rest != "\x1b" || wait != waitTimed {
		t.Fatalf("lone ESC: %+v rest=%q wait=%d", toks, rest, wait)
	}
	toks, rest, wait = scanTokens("\x1b\x1b")
	if len(toks) != 1 || toks[0].raw != "\x1b" || rest != "\x1b" || wait != waitTimed {
		t.Fatalf("double ESC: %+v rest=%q wait=%d", toks, rest, wait)
	}
	toks, rest, wait = scanTokens("\x1b\x1b\x1b")
	if len(toks) != 2 || toks[0].raw != "\x1b" || toks[1].raw != "\x1b" || rest != "\x1b" || wait != waitTimed {
		t.Fatalf("triple ESC: %+v rest=%q wait=%d", toks, rest, wait)
	}
	found := false
	for _, k := range Keys() {
		if k == "f6" {
			found = true
		}
	}
	if !found {
		t.Fatal("Keys() missing f6")
	}
}

type blockReader struct {
	ch   chan []byte
	done chan struct{}
}

func (r *blockReader) Read(p []byte) (int, error) {
	select {
	case data := <-r.ch:
		if data == nil {
			return 0, io.EOF
		}
		n := copy(p, data)
		if n < len(data) {
			r.ch <- data[n:]
		}
		return n, nil
	case <-r.done:
		return 0, io.EOF
	}
}

func resetForTest() {
	hook.Reset()
	boxes = nil
	restore = nil
	stopResize = nil
	readerRunning = false
	pending = ""
	pendingRaw = nil
	pendingTimer = nil
	pendingGen++
	lineOut = ""
	spaced = true
	stale = 0
	typed = ""
	Live = nil
	recorderFn = nil
	recPending = map[string]string{}
	screenActive = false
	screenInstalled = false
	askingForced = nil
	interruptFn = nil
	windowCols, windowLines, hasWindow = 0, 0, false
	SizeFunc = nil
	History = nil
	inputReader = os.Stdin
	takeRaw = nativeTakeRaw
	startResizeWatcher = nativeResizeWatcher
	ui.Terminal = os.Stdout
	// restore package init hooks and base key handlers
	handlers = map[string][]func(*Box, string) bool{}
	On("escape", leaveHandler)
	On("cancel", cancelHandler)
	hook.After("core.ui.clear", 0, clearedHook)
	hook.Before("extensions.commands.shutdown", 0, func(c *hook.Call) { Close() })
	hook.Before("core.ui.read", 0, readHook)
	hook.After("core.kernel.answered", 0, func(c *hook.Call) { Refresh() })
}

func TestDrawShrinkClearsWithoutClearDisplay(t *testing.T) {
	resetForTest()
	defer resetForTest()
	var out strings.Builder
	ui.Terminal = &out
	SizeFunc = func() (int, int) { return 80, 24 }
	takeRaw = func() (func(), error) { return func() {}, nil }
	startResizeWatcher = func() func() { return func() {} }
	choices := make([]Choice, 0, 12)
	for i := 0; i < 12; i++ {
		choices = append(choices, Choice{Text: "/cmd" + itoa(i), Description: "command"})
	}
	box := &Box{Text: "/", Choices: choices}
	Draw(box)
	out.Reset()
	box.Text = ""
	box.Choices = nil
	Draw(box)
	got := out.String()
	if strings.Contains(got, CLEAR_DOWN) {
		t.Fatalf("shrinking draw emitted clear-display: %q", got)
	}
	if !strings.Contains(got, "\x1b7") || !strings.Contains(got, "\x1b8") {
		t.Fatalf("shrinking draw did not clear rows with saved cursor: %q", got)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timeout waiting for condition")
}

func TestRunDialogAndPromptFlow(t *testing.T) {
	resetForTest()
	defer resetForTest()
	var out strings.Builder
	ui.Terminal = &out
	SizeFunc = func() (int, int) { return 80, 24 }
	takeRaw = func() (func(), error) { return func() {}, nil }
	startResizeWatcher = func() func() { return func() {} }

	// Run a dialog over a fed stream: "abc", enter, then another dialog for Esc.
	r := &blockReader{ch: make(chan []byte, 8), done: make(chan struct{})}
	inputReader = r
	ctx := context.Background()
	type dialogResult struct {
		s  string
		ok bool
		e  error
	}
	runDialog := func(box *Box, keys string) dialogResult {
		t.Helper()
		ch := make(chan dialogResult, 1)
		go func() {
			s, ok, e := Run(ctx, box)
			ch <- dialogResult{s, ok, e}
		}()
		waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(boxes) == 1 })
		r.ch <- []byte(keys)
		select {
		case got := <-ch:
			return got
		case <-time.After(2 * time.Second):
			t.Fatal("Run timeout")
			return dialogResult{}
		}
	}

	got := runDialog(&Box{Label: "Name"}, "abc\r")
	if got.e != nil || !got.ok || got.s != "abc" {
		t.Fatalf("Run dialog: %+v out=%q", got, out.String())
	}
	got = runDialog(&Box{Label: "Leave"}, "\x1b")
	if got.e != nil || got.ok || got.s != "" {
		t.Fatalf("Run escape: %+v", got)
	}

	// Prompt: submit "hello", then end with Ctrl+C on an empty box.
	var hist []string
	first := make(chan dialogResult, 1)
	go func() {
		s, ok, e := Prompt(ctx, &hist)
		first <- dialogResult{s, ok, e}
	}()
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(boxes) == 1 })
	r.ch <- []byte("hello\r")
	select {
	case got := <-first:
		if got.e != nil || !got.ok || got.s != "hello" {
			t.Fatalf("Prompt first: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Prompt first timeout")
	}
	eq(t, hist, []string{"hello"}, "history after prompt")
	second := make(chan dialogResult, 1)
	go func() {
		s, ok, e := Prompt(ctx, &hist)
		second <- dialogResult{s, ok, e}
	}()
	// the first Prompt already opened the next session box
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(boxes) == 1 })
	r.ch <- []byte("\x03")
	select {
	case got := <-second:
		if got.e != nil || got.ok || got.s != "" {
			t.Fatalf("Prompt second: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Prompt second timeout")
	}
	close(r.done)
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return !readerRunning })
	if !strings.Contains(out.String(), "hello") {
		t.Fatalf("echo not written: %q", out.String())
	}
}

func TestTraceEchoesTypedCommandOnFirstOutput(t *testing.T) {
	resetForTest()
	defer resetForTest()
	var out strings.Builder
	ui.Terminal = &out
	SizeFunc = func() (int, int) { return 80, 24 }
	SetTyped("/help")
	Show("its output\n")
	if Typed() != "" {
		t.Fatalf("typed not cleared: %q", Typed())
	}
	s := out.String()
	if i, j := strings.Index(s, "/help"), strings.Index(s, "its output"); i < 0 || j < 0 || i > j {
		t.Fatalf("echo not before output: %q", s)
	}
	// a second output must not echo the command again
	Show("more\n")
	if strings.Count(out.String(), "/help") != 1 {
		t.Fatalf("command echoed twice: %q", out.String())
	}
}

func TestScreenRecordsWholeLinesAndEchoesTypedCommand(t *testing.T) {
	resetForTest()
	defer resetForTest()
	var out strings.Builder
	ui.Terminal = &out
	SizeFunc = func() (int, int) { return 80, 24 }
	InstallScreen()
	var events []string
	SetRecorder(func(kind, text string) { events = append(events, kind+":"+text) })
	ui.Write("one", false, "", "")
	ui.Write("\n", false, "", "")
	ui.Write("two\nthr", false, "", "")
	eq(t, events, []string{"out:one\n", "out:two\n"}, "recorded whole lines")
	if !ui.Midline {
		t.Fatal("expected midline after partial line")
	}
	ui.Write("ee\n", false, "", "")
	eq(t, events, []string{"out:one\n", "out:two\n", "out:three\n"}, "completed line")
	if ui.Midline {
		t.Fatal("expected not midline after newline")
	}
}
