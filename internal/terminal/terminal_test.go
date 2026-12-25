package terminal

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/k1lgor/g0lite/internal/termtext"
	"github.com/k1lgor/g0lite/internal/tool"
	"github.com/k1lgor/g0lite/internal/ui"
)

func TestClean(t *testing.T) {
	cases := []struct{ in, want string }{
		{"plain", "plain"},
		{"\x1b[31mred\x1b[0m", "red"},
		{"x\x1b[2J\x1b[?25hy", "xy"},
		{"a\x1b]0;title\x07b", "ab"},
		{"a\x1b]0;title\x1b\\b", "ab"},
		{"abc\rdef", "def"},
		{"abc\rdef\r\nghi", "def\nghi"},
		{"a\r\rb", "b"},
		{"a\r", "a"},
		{"a\nb\r\nc\rd", "a\nb\nd"},
		{"tab\there\x00\x07\x08\x0b\x0c\x7f", "tab\there"},
		{"line1\nline2\n", "line1\nline2\n"},
		{"", ""},
	}
	for _, c := range cases {
		if got := clean(c.in); got != c.want {
			t.Errorf("clean(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestKeystrokes(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", "\n"},
		{"hello", "hello\n"},
		{`hello\n`, "hello\n"},
		{"y", "y\n"},
		{`\u0003`, "\x03"},
		{`\u0003abc`, "\x03abc"},
		{`\u001b[A`, "\x1b[A"},
		{`\U007F`, "\x7f"},
		{`\u0020`, `\u0020` + "\n"},
		{"\x03", "\x03"},
		{"\x1b[A", "\x1b[A"},
		{"line1\nline2", "line1\nline2"},
	}
	for _, c := range cases {
		if got := keystrokes(c.in); got != c.want {
			t.Errorf("keystrokes(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSpanAndListingRow(t *testing.T) {
	if span(0) != "0s" || span(59*time.Second) != "59s" || span(60*time.Second) != "1m 0s" || span(125*time.Second) != "2m 5s" {
		t.Fatalf("span values wrong: %q %q %q %q", span(0), span(59*time.Second), span(60*time.Second), span(125*time.Second))
	}
	row := listingRow(0, true, 65*time.Second, "echo\n a\tb", false)
	want := "0   Y   1m 5s     echo a b"
	if row != want {
		t.Fatalf("listingRow = %q, want %q", row, want)
	}
	row = listingRow(12, false, 9*time.Second, "echo a b", false)
	want = "12  N   9s        echo a b"
	if row != want {
		t.Fatalf("listingRow = %q, want %q", row, want)
	}
	long := strings.Repeat("é", 120)
	row = listingRow(1, false, 0, long, false)
	prefix := "1   N   0s        "
	if !strings.HasPrefix(row, prefix) {
		t.Fatalf("long row prefix = %q", row)
	}
	tail := strings.TrimPrefix(row, prefix)
	if !strings.HasSuffix(tail, "…") || len([]rune(tail)) != shown+1 {
		t.Fatalf("long row tail length = %d runes, want %d + ellipsis", len([]rune(tail)), shown)
	}
	wantTail := strings.Repeat("é", shown) + "…"
	if tail != wantTail {
		t.Fatalf("long row tail mismatch")
	}
	screen := listingRow(0, false, 5*time.Second, "echo hi", true)
	if !strings.HasSuffix(screen, ui.CUT) {
		t.Fatalf("screen row = %q, want ui.CUT suffix", screen)
	}
	if got := termtext.Strip(strings.TrimSuffix(screen, ui.CUT)); !strings.Contains(got, "echo hi") || !strings.Contains(got, "0   N   5s") {
		t.Fatalf("screen row plain = %q", got)
	}
}

func TestColoredPreservesText(t *testing.T) {
	texts := []string{
		"echo hello",
		"ls -la | grep 'a b' && echo \"x\\\"y\"",
		"FOO=1 bar --opt=3; baz",
		"",
	}
	for _, text := range texts {
		got := colored(text)
		if plain := termtext.Strip(got); plain != text {
			t.Errorf("colored(%q) plain = %q", text, plain)
		}
	}
}

func TestParseSessionAndWait(t *testing.T) {
	okCases := []struct {
		v    any
		want int
	}{
		{nil, 0},
		{"3", 3},
		{" -4 ", -4},
		{json.Number("5"), 5},
		{json.Number("6.9"), 6},
		{int(7), 7},
		{int64(8), 8},
		{float64(9.7), 9},
	}
	for _, c := range okCases {
		got, err := parseSession(c.v)
		if err != nil || got != c.want {
			t.Errorf("parseSession(%#v) = %d, %v; want %d", c.v, got, err, c.want)
		}
	}
	if _, err := parseSession("abc"); err == nil || !strings.Contains(err.Error(), "invalid literal for int()") {
		t.Errorf("parseSession(abc) err = %v", err)
	}
	for _, bad := range []any{"", "3.5", true, []any{1}} {
		if _, err := parseSession(bad); err == nil {
			t.Errorf("parseSession(%#v) should fail", bad)
		}
	}

	if w, err := parseWait(map[string]any{}); err != nil || w != nil {
		t.Errorf("missing wait = %v, %v", w, err)
	}
	if w, err := parseWait(map[string]any{"wait": nil}); err != nil || w != nil {
		t.Errorf("nil wait = %v, %v", w, err)
	}
	for _, zero := range []any{0, json.Number("0"), json.Number("0.0"), float64(0)} {
		if w, err := parseWait(map[string]any{"wait": zero}); err != nil || w != nil {
			t.Errorf("zero wait %#v = %v, %v; want nil", zero, w, err)
		}
	}
	if w, err := parseWait(map[string]any{"wait": -3}); err != nil || w == nil || *w != 1 {
		t.Errorf("negative wait = %v, %v; want 1", w, err)
	}
	if w, err := parseWait(map[string]any{"wait": 7}); err != nil || w == nil || *w != 7 {
		t.Errorf("wait 7 = %v, %v", w, err)
	}
	if w, err := parseWait(map[string]any{"wait": "4"}); err != nil || w == nil || *w != 4 {
		t.Errorf("wait \"4\" = %v, %v", w, err)
	}
	if w, err := parseWait(map[string]any{"wait": json.Number("2")}); err != nil || w == nil || *w != 2 {
		t.Errorf("wait json 2 = %v, %v", w, err)
	}
	if _, err := parseWait(map[string]any{"wait": "x"}); err == nil {
		t.Error("wait x should fail")
	}
}

func TestBoolFlagAndTruthy(t *testing.T) {
	for _, v := range []any{true, "true", "TRUE", "True"} {
		if !boolFlag(v) {
			t.Errorf("boolFlag(%#v) = false", v)
		}
	}
	for _, v := range []any{nil, false, "false", "1", "yes", 1, json.Number("1"), "true "} {
		if boolFlag(v) {
			t.Errorf("boolFlag(%#v) = true", v)
		}
	}
	if pyTruthy("") || pyTruthy(nil) || pyTruthy(false) || pyTruthy(json.Number("0")) || pyTruthy(0.0) {
		t.Error("pyTruthy falsy values reported true")
	}
	if !pyTruthy("0") || !pyTruthy(true) || !pyTruthy(json.Number("1")) || !pyTruthy([]any{1}) {
		t.Error("pyTruthy truthy values reported false")
	}
}

func newTestShell(marker string) *Shell {
	return &Shell{
		marker: marker,
		prompt: regexp.MustCompile(regexp.QuoteMeta(marker) + `([0-9]+)\]$`),
		busy:   true,
		status: "0",
	}
}

func TestAbsorbMarkerAndOutput(t *testing.T) {
	marker := "[a0:deadbeef:"
	sh := newTestShell(marker)
	sh.appendRaw([]byte("hi\n"))
	if !sh.absorb() {
		t.Fatal("absorb should report data came")
	}
	sh.mu.Lock()
	text, pending, busy := sh.text, sh.pending, sh.busy
	var status string
	sh.mu.Unlock()
	if text != "hi\n" || pending != "" || !busy {
		t.Fatalf("after hi: text=%q pending=%q busy=%v", text, pending, busy)
	}
	// Split marker across reads.
	sh.appendRaw([]byte("[a0:dead"))
	sh.absorb()
	sh.mu.Lock()
	busy, pending = sh.busy, sh.pending
	sh.mu.Unlock()
	if !busy || pending != "[a0:dead" {
		t.Fatalf("partial marker: busy=%v pending=%q", busy, pending)
	}
	sh.appendRaw([]byte("beef:3]"))
	sh.absorb()
	sh.mu.Lock()
	busy, status, pending = sh.busy, sh.status, sh.pending
	sh.mu.Unlock()
	if busy || status != "3" || pending != "" {
		t.Fatalf("after marker: busy=%v status=%q pending=%q", busy, status, pending)
	}
	result, busyAfter, statusAfter := sh.takeOutput()
	if result != "hi" || busyAfter || statusAfter != "3" {
		t.Fatalf("takeOutput = %q, %v, %q", result, busyAfter, statusAfter)
	}
	sh.mu.Lock()
	if sh.text != "" || sh.pending != "" {
		t.Fatalf("takeOutput did not clear: %q %q", sh.text, sh.pending)
	}
	sh.mu.Unlock()
}

func TestAbsorbPromptOnSameLineAndAnchored(t *testing.T) {
	sh := newTestShell("[a0:cafebabe:")
	sh.appendRaw([]byte("out[a0:cafebabe:0]"))
	sh.absorb()
	sh.mu.Lock()
	busy, status, pending := sh.busy, sh.status, sh.pending
	sh.mu.Unlock()
	if busy || status != "0" || pending != "out" {
		t.Fatalf("same line prompt: busy=%v status=%q pending=%q", busy, status, pending)
	}
	if got, _, _ := sh.takeOutput(); got != "out" {
		t.Fatalf("same line output = %q", got)
	}

	// A marker with text after it is no prompt at all.
	sh2 := newTestShell("[a0:cafebabe:")
	sh2.appendRaw([]byte("[a0:cafebabe:0] extra"))
	sh2.absorb()
	sh2.mu.Lock()
	busy, pending = sh2.busy, sh2.pending
	sh2.mu.Unlock()
	if !busy || pending != "[a0:cafebabe:0] extra" {
		t.Fatalf("marker with trailing text: busy=%v pending=%q", busy, pending)
	}
}

func TestAbsorbCleansAndShortensPending(t *testing.T) {
	sh := newTestShell("[a0:00000001:")
	sh.appendRaw([]byte("a\x1b[31mred\x1b[0m\rOLD\rNEW\r\n"))
	sh.absorb()
	sh.mu.Lock()
	text := sh.text
	sh.mu.Unlock()
	if text != "NEW\n" {
		t.Fatalf("cleaned line = %q, want NEW", text)
	}

	// A very long pending line keeps its tail, so a marker split there is found.
	sh2 := newTestShell("[a0:00000002:")
	huge := strings.Repeat("x", tool.LIMIT+5000) + "[a0:0000"
	sh2.appendRaw([]byte(huge))
	sh2.absorb()
	sh2.mu.Lock()
	pending := sh2.pending
	sh2.mu.Unlock()
	if !strings.Contains(pending, "[... output shortened ...]") {
		t.Fatalf("pending not shortened: %d runes", len([]rune(pending)))
	}
	if !strings.HasSuffix(pending, "[a0:0000") {
		t.Fatalf("pending tail lost: %q", pending[len(pending)-20:])
	}
	sh2.appendRaw([]byte("0002:7]"))
	sh2.absorb()
	sh2.mu.Lock()
	busy, status := sh2.busy, sh2.status
	sh2.mu.Unlock()
	if busy || status != "7" {
		t.Fatalf("split marker in shortened pending: busy=%v status=%q", busy, status)
	}
}

func TestAbsorbUTF8SplitAndInvalid(t *testing.T) {
	sh := newTestShell("[a0:ffffffff:")
	// U+4F60 (你) is E4 BD A0, split across reads.
	sh.appendRaw([]byte{0xe4})
	sh.appendRaw([]byte{0xbd, 0xa0})
	sh.appendRaw([]byte(" ok\n"))
	sh.absorb()
	sh.mu.Lock()
	text := sh.text
	sh.mu.Unlock()
	if text != "你 ok\n" {
		t.Fatalf("split utf8 text = %q", text)
	}
	// Invalid byte becomes the replacement character.
	sh2 := newTestShell("[a0:fffffff0:")
	sh2.appendRaw([]byte{'a', 0xff, 'b', '\n'})
	sh2.absorb()
	sh2.mu.Lock()
	text = sh2.text
	sh2.mu.Unlock()
	if text != "a\ufffdb\n" {
		t.Fatalf("invalid utf8 text = %q", text)
	}
}

func TestTerminalToolRegisteredAndSchema(t *testing.T) {
	def, ok := tool.List()["terminal"]
	if !ok {
		t.Fatal("terminal tool not registered")
	}
	if def.Name != "terminal" || def.Description == "" || def.Run == nil {
		t.Fatalf("terminal tool = %#v", def)
	}
	if def.Parameters["type"] != "object" {
		t.Fatalf("parameters type = %v", def.Parameters["type"])
	}
	props, ok := def.Parameters["properties"].(map[string]any)
	if !ok {
		t.Fatalf("parameters properties = %#v", def.Parameters["properties"])
	}
	wantTypes := map[string]string{
		"command": "string", "input": "string", "reset": "boolean",
		"session": "integer", "wait": "integer", "background": "boolean",
	}
	if len(props) != len(wantTypes) {
		t.Fatalf("property count = %d, want %d", len(props), len(wantTypes))
	}
	for name, typ := range wantTypes {
		p, ok := props[name].(map[string]any)
		if !ok || p["type"] != typ {
			t.Errorf("property %s = %#v, want type %s", name, props[name], typ)
		}
	}
	wait := props["wait"].(map[string]any)
	if wait["description"] != "seconds to wait. 0 adaptive - preferred" {
		t.Errorf("wait description = %q", wait["description"])
	}
}

func TestTerminalTitleHook(t *testing.T) {
	cases := []struct {
		args map[string]any
		want string
	}{
		{map[string]any{}, "Waiting for session 0"},
		{map[string]any{"session": json.Number("2")}, "Waiting for session 2"},
		{map[string]any{"reset": true, "session": 1}, "Reset session 1"},
		{map[string]any{"background": true}, "Background session 0"},
		{map[string]any{"reset": true, "background": true, "session": 3}, "Reset session 3"},
		{map[string]any{"reset": false, "session": 4}, "Waiting for session 4"},
		{map[string]any{"command": "echo hi", "session": 1}, "echo hi"},
		{map[string]any{"input": "y"}, "y"},
		{map[string]any{"command": "", "input": "", "session": 5}, "Waiting for session 5"},
	}
	for _, c := range cases {
		if got := tool.Title("terminal", c.args); got != c.want {
			t.Errorf("Title(terminal, %v) = %q, want %q", c.args, got, c.want)
		}
	}
	// Other tools keep the default title.
	if got := tool.Title("other", map[string]any{"command": "echo hi"}); got != "echo hi" {
		t.Errorf("Title(other) = %q", got)
	}
}

func TestEmptySessionRegistry(t *testing.T) {
	// No shells have been spawned by these tests.
	if lines := Listing(false); len(lines) != 0 {
		t.Fatalf("Listing(false) = %v, want empty", lines)
	}
	if lines := Listing(true); len(lines) != 0 {
		t.Fatalf("Listing(true) = %v, want empty", lines)
	}
	if RunningCount() != 0 || HasBackground() {
		t.Fatalf("RunningCount=%d HasBackground=%v, want 0/false", RunningCount(), HasBackground())
	}
	if ok, err := Kill(42); ok || err != nil {
		t.Fatalf("Kill(42) = %v, %v; want false, nil", ok, err)
	}
	if got := KillAll(); got != nil {
		t.Fatalf("KillAll() = %v, want nil", got)
	}
	if msgs := Ended(); len(msgs) != 0 {
		t.Fatalf("Ended() = %v, want empty", msgs)
	}
	CloseAll()
}
