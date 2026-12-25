package transcript

import (
	"bytes"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/k1lgor/g0lite/internal/agent"
	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/ui"
)

func fresh(t *testing.T) {
	t.Helper()
	hook.Reset()
	command.Reset()
	agent.Reset()
	chat.Reset()
	config.ResetState()
	Reset()
	oldLocal := agent.IsLocal
	config.SetDirs(t.TempDir(), "")
	t.Cleanup(func() {
		hook.Reset()
		command.Reset()
		agent.Reset()
		chat.Reset()
		config.ResetState()
		Reset()
		agent.IsLocal = oldLocal
	})
}

// forcePlain makes ui.Paint return text plain, whatever stdout is.
func forcePlain(t *testing.T) {
	t.Helper()
	hook.Before("core.ui.paint", 0, func(c *hook.Call) {
		c.SetResult(c.Args[0])
	})
}

func TestTextShowsEveryPartInPlainWords(t *testing.T) {
	fresh(t)
	forcePlain(t)
	Register()
	call := map[string]any{
		"id":   "c1",
		"type": "function",
		"function": map[string]any{
			"name":      "terminal",
			"arguments": `{"command": "ls", "input": "\u0003"}`,
		},
	}
	messages := []map[string]any{
		{"role": "system", "content": "hidden"},
		{"role": "user", "content": "list"},
		{"role": "assistant", "content": "", "tool_calls": []any{call}, "_extras": map[string]any{"llm.reasoning": "which files?"}},
		{"role": "tool", "tool_call_id": "c1", "content": "a\nb\r\x1b[2J\u009b"},
		{"role": "assistant", "content": "Two files."},
	}
	for _, message := range messages {
		if err := agent.Keep(message); err != nil {
			t.Fatal(err)
		}
		if extras, ok := message["_extras"].(map[string]any); ok {
			delete(extras, "transcript.time")
		}
	}
	shown := "User\nlist\n\nThinking\nwhich files?\n\nTool call: terminal\ncommand: ls\ninput: ^C\n\nTool result\na\nb^M^[[2J\\x9b\n\nAssistant\nTwo files."
	if got := Text(); got != shown {
		t.Fatalf("Text():\n%q\nwant:\n%q", got, shown)
	}
}

func TestPartControlsAndTrimsBodyNewlines(t *testing.T) {
	fresh(t)
	forcePlain(t)
	got := Part("Ti\x1btle", "\nline\tone\r\nline2\n", "primary", "")
	want := "Ti^[tle\nline\tone^M\nline2"
	if got != want {
		t.Fatalf("Part: %q, want %q", got, want)
	}
	stamp := time.Unix(1700000000, 0).Local().Format("2006-01-02 15:04:05")
	if got := Part("User", "hi", "primary", stamp); got != "User "+stamp+"\nhi" {
		t.Fatalf("Part with stamp: %q", got)
	}
	if got := Part("User", "hi", "primary", ""); got != "User\nhi" {
		t.Fatalf("Part without stamp: %q", got)
	}
}

func TestPartsContentPartsThinkingAndStamps(t *testing.T) {
	fresh(t)
	forcePlain(t)
	stampTime := 1700000000.0
	stamp := time.Unix(1700000000, 0).Local().Format("2006-01-02 15:04:05")

	message := map[string]any{
		"role": "assistant",
		"content": []any{
			map[string]any{"type": "text", "text": "look"},
			map[string]any{"type": "image_url"},
			map[string]any{},
		},
		"_extras": map[string]any{"transcript.time": stampTime},
	}
	want := []string{Part("Assistant", "look\n[image_url]\n[None]", "highlight", stamp)}
	if got := Parts(message); !reflect.DeepEqual(got, want) {
		t.Fatalf("parts with content parts:\n%#v\nwant:\n%#v", got, want)
	}

	message = map[string]any{
		"role":    "assistant",
		"content": "answer",
		"tool_calls": []any{
			map[string]any{"function": map[string]any{
				"name":      "f",
				"arguments": `{"a": 1, "b": true, "c": null, "d": "x"}`,
			}},
		},
		"_extras": map[string]any{"transcript.time": stampTime, "llm.reasoning": "think"},
	}
	want = []string{
		Part("Thinking", "think", "muted", stamp),
		Part("Assistant", "answer", "highlight", ""),
		Part("Tool call: f", "a: 1\nb: True\nc: None\nd: x", "muted", ""),
	}
	if got := Parts(message); !reflect.DeepEqual(got, want) {
		t.Fatalf("parts with thinking and call:\n%#v\nwant:\n%#v", got, want)
	}

	message = map[string]any{
		"role":    "assistant",
		"content": "",
		"tool_calls": []any{
			map[string]any{"function": map[string]any{"name": "f", "arguments": `{"a": 1}`}},
			map[string]any{"function": map[string]any{"name": "g", "arguments": `not json`}},
		},
		"_extras": map[string]any{"transcript.time": stampTime},
	}
	want = []string{
		Part("Tool call: f", "a: 1", "muted", stamp),
		Part("Tool call: g", "not json", "muted", ""),
	}
	if got := Parts(message); !reflect.DeepEqual(got, want) {
		t.Fatalf("parts with calls:\n%#v\nwant:\n%#v", got, want)
	}

	message = map[string]any{
		"role":    "user",
		"content": []map[string]any{{"type": "text", "text": "hello"}},
	}
	want = []string{Part("User", "hello", "primary", "")}
	if got := Parts(message); !reflect.DeepEqual(got, want) {
		t.Fatalf("parts with map slice:\n%#v\nwant:\n%#v", got, want)
	}
}

func TestStampKeepsTimesOnKeepAndRestart(t *testing.T) {
	fresh(t)
	Register()
	before := float64(time.Now().Add(-time.Second).UnixNano()) / 1e9
	message := map[string]any{"role": "user", "content": "hi"}
	if err := agent.Keep(message); err != nil {
		t.Fatal(err)
	}
	extras, ok := message["_extras"].(map[string]any)
	if !ok {
		t.Fatal("Keep did not add _extras")
	}
	kept, ok := jsonv.AsFloat(extras["transcript.time"])
	after := float64(time.Now().Add(time.Second).UnixNano()) / 1e9
	if !ok || kept < before || kept > after {
		t.Fatalf("transcript.time = %v, want between %v and %v", extras["transcript.time"], before, after)
	}

	fixed := map[string]any{
		"role":    "user",
		"content": "again",
		"_extras": map[string]any{"transcript.time": float64(1700000000)},
	}
	if err := agent.Keep(fixed); err != nil {
		t.Fatal(err)
	}
	if v, _ := jsonv.AsFloat(fixed["_extras"].(map[string]any)["transcript.time"]); v != 1700000000 {
		t.Fatalf("existing timestamp changed: %v", v)
	}

	a := map[string]any{"role": "system", "content": "sys"}
	b := map[string]any{
		"role":    "user",
		"content": "start",
		"_extras": map[string]any{"transcript.time": float64(1700000001)},
	}
	if err := agent.Restart([]map[string]any{a, b}); err != nil {
		t.Fatal(err)
	}
	if _, ok := a["_extras"].(map[string]any)["transcript.time"]; !ok {
		t.Fatal("Restart did not stamp a message")
	}
	if v, _ := jsonv.AsFloat(b["_extras"].(map[string]any)["transcript.time"]); v != 1700000001 {
		t.Fatalf("existing restart timestamp changed: %v", v)
	}
}

func TestOpenTranscriptGrowsWithKeptMessages(t *testing.T) {
	fresh(t)
	forcePlain(t)
	Register()
	var shown []string
	hook.Before("extensions.input.show", 5, func(c *hook.Call) {
		text, _ := c.Args[0].(string)
		shown = append(shown, text)
		c.SetResult(nil)
	})
	viewing.Store(true)
	if err := agent.Keep(map[string]any{"role": "user", "content": "more"}); err != nil {
		t.Fatal(err)
	}
	if len(shown) != 1 {
		t.Fatalf("shown = %#v, want one piece", shown)
	}
	pattern := regexp.MustCompile(`^\nUser \d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}\nmore\n$`)
	if !pattern.MatchString(shown[0]) {
		t.Fatalf("grown piece = %q", shown[0])
	}
	if !viewing.Load() {
		t.Fatal("viewing must stay true after show")
	}
	viewing.Store(false)
	if err := agent.Keep(map[string]any{"role": "user", "content": "quiet"}); err != nil {
		t.Fatal(err)
	}
	if len(shown) != 1 {
		t.Fatalf("message kept while not viewing was shown: %#v", shown)
	}
}

func TestHoldStillAndResizedWhileViewing(t *testing.T) {
	fresh(t)
	forcePlain(t)
	Register()
	viewing.Store(true)
	ran := false
	res, err := hook.Do("extensions.input.show", []any{"held"}, func(c *hook.Call) error {
		ran = true
		c.SetResult("orig")
		return nil
	})
	if err != nil || ran || res != nil {
		t.Fatalf("show while viewing: ran=%v res=%v err=%v", ran, res, err)
	}
	ran = false
	_, _ = hook.Do("extensions.input.echo", []any{"held"}, func(c *hook.Call) error {
		ran = true
		return nil
	})
	if ran {
		t.Fatal("echo while viewing was not held")
	}
	rows, err := hook.Do("extensions.progress.rows", nil, func(c *hook.Call) error {
		c.SetResult([]string{"row"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rows, []string{}) {
		t.Fatalf("rows while viewing: %#v", rows)
	}

	oldTerminal := ui.Terminal
	var buf bytes.Buffer
	ui.Terminal = &buf
	t.Cleanup(func() { ui.Terminal = oldTerminal })
	viewing.Store(false)
	message := map[string]any{
		"role":    "user",
		"content": "hello",
		"_extras": map[string]any{"transcript.time": float64(1700000000)},
	}
	if err := agent.Keep(message); err != nil {
		t.Fatal(err)
	}
	var shown []string
	hook.Before("extensions.input.show", 5, func(c *hook.Call) {
		text, _ := c.Args[0].(string)
		shown = append(shown, text)
		c.SetResult(nil)
	})
	refreshes := 0
	hook.After("extensions.input.refresh", 0, func(c *hook.Call) { refreshes++ })
	viewing.Store(true)
	if _, err := hook.Do("extensions.input.resized", nil, func(c *hook.Call) error {
		c.SetResult(nil)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "\x1b[2J\x1b[3J\x1b[H") {
		t.Fatal("resized did not clear the screen")
	}
	if len(shown) != 1 || shown[0] != Text()+"\n" {
		t.Fatalf("resized replay = %#v, want transcript", shown)
	}
	if refreshes != 1 {
		t.Fatalf("refresh count = %d, want 1", refreshes)
	}
	if !viewing.Load() {
		t.Fatal("viewing must be true after replay")
	}
}

func TestAnyKeyLeavesTranscriptDialog(t *testing.T) {
	fresh(t)
	Register()
	box := &inputbox.Box{Label: "Press any key to exit", KeysOnly: true, OnKey: leave}
	inputbox.Press(box, "enter")
	if !box.Done || box.Result != nil {
		t.Fatalf("enter: done=%v result=%v", box.Done, box.Result)
	}
	box = &inputbox.Box{Label: "Press any key to exit", KeysOnly: true, OnKey: leave}
	inputbox.Press(box, "escape")
	if !box.Done {
		t.Fatal("escape did not leave")
	}
	box = &inputbox.Box{Label: "Press any key to exit", KeysOnly: true, OnKey: leave}
	inputbox.Insert(box, "x")
	if !box.Done || box.Text != "" {
		t.Fatalf("typed key: done=%v text=%q", box.Done, box.Text)
	}
}

func TestTranscriptCommandOutputsAndLeavesTranscript(t *testing.T) {
	fresh(t)
	forcePlain(t)
	Register()
	var written []string
	hook.Before("core.ui.write", 0, func(c *hook.Call) {
		text, _ := c.Args[0].(string)
		written = append(written, text)
		c.SetResult(nil)
	})
	if code, err := transcriptCommand(""); code != 0 || err != nil {
		t.Fatalf("empty transcript: code=%d err=%v", code, err)
	}
	if !reflect.DeepEqual(written, []string{"There is no conversation yet"}) {
		t.Fatalf("empty transcript wrote %#v", written)
	}

	if err := agent.Keep(map[string]any{
		"role":    "user",
		"content": "hello",
		"_extras": map[string]any{"transcript.time": float64(1700000000)},
	}); err != nil {
		t.Fatal(err)
	}
	shownText := Text()
	agent.IsLocal = func() bool { return false }
	written = nil
	if code, err := transcriptCommand(""); code != 0 || err != nil {
		t.Fatalf("outside transcript: code=%d err=%v", code, err)
	}
	if !reflect.DeepEqual(written, []string{shownText}) {
		t.Fatalf("outside transcript wrote %#v", written)
	}

	agent.IsLocal = func() bool { return true }
	oldTerminal := ui.Terminal
	var buf bytes.Buffer
	ui.Terminal = &buf
	t.Cleanup(func() { ui.Terminal = oldTerminal })
	var shown []string
	hook.Before("extensions.input.show", 50, func(c *hook.Call) {
		text, _ := c.Args[0].(string)
		shown = append(shown, text)
		c.SetResult(nil)
	})
	var dialog *inputbox.Box
	hook.Before("extensions.input.run", 0, func(c *hook.Call) {
		dialog, _ = c.Args[0].(*inputbox.Box)
		c.SetResult(nil)
	})
	refreshes := 0
	hook.After("extensions.input.refresh", 0, func(c *hook.Call) { refreshes++ })
	written = nil
	if code, err := transcriptCommand(""); code != 0 || err != nil {
		t.Fatalf("local transcript: code=%d err=%v", code, err)
	}
	if len(written) != 0 {
		t.Fatalf("local transcript wrote %#v", written)
	}
	if dialog == nil || dialog.Label != "Press any key to exit" || !dialog.KeysOnly || dialog.OnKey == nil {
		t.Fatalf("dialog = %#v", dialog)
	}
	if !reflect.DeepEqual(shown, []string{shownText + "\n"}) {
		t.Fatalf("shown = %#v, want transcript", shown)
	}
	if viewing.Load() {
		t.Fatal("viewing must be false after leaving the transcript")
	}
	if !strings.Contains(buf.String(), "\x1b[2J\x1b[3J\x1b[H") {
		t.Fatal("transcript did not clear the screen")
	}
	if refreshes != 1 {
		t.Fatalf("refresh count = %d, want 1", refreshes)
	}
	cmd, ok := command.Find("transcript")
	if !ok || cmd.Description == "" {
		t.Fatalf("transcript command missing: %#v %v", cmd, ok)
	}
}
