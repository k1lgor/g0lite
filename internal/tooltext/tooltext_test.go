package tooltext

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/jsonv"
)

func setupConfig(t *testing.T) {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "assets", "files"))
	if err != nil {
		t.Fatal(err)
	}
	config.SetDirs(t.TempDir(), root)
	config.ResetState()
	t.Cleanup(func() {
		config.ResetState()
		config.SetDirs("", "")
	})
}

func decodeJSON(t *testing.T, text string) any {
	t.Helper()
	var value any
	if err := jsonv.Decode([]byte(text), &value); err != nil {
		t.Fatalf("decode %q: %v", text, err)
	}
	return value
}

func TestPromptFillsToolsWithoutHTMLEscaping(t *testing.T) {
	setupConfig(t)
	tools := []map[string]any{
		{"type": "function", "function": map[string]any{
			"name": "shout", "description": "Say <hi> & then \"bye\"", "parameters": map[string]any{"type": "object"},
		}},
		{"type": "function", "function": map[string]any{"name": "echo"}},
	}
	got, err := Prompt(tools)
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if strings.Contains(got, "{tools}") {
		t.Fatalf("placeholder not replaced: %q", got)
	}
	if strings.Contains(got, `\u003c`) || strings.Contains(got, `\u0026`) {
		t.Fatalf("HTML escaped: %q", got)
	}
	first, _ := jsonv.Marshal(tools[0]["function"])
	second, _ := jsonv.Marshal(tools[1]["function"])
	for _, line := range []string{string(first), string(second)} {
		if !strings.Contains(got, line) {
			t.Fatalf("missing JSON line %q in %q", line, got)
		}
	}
	if strings.Count(got, "\n") < 2 {
		t.Fatalf("expected one line per tool, more than one line besides template: %q", got)
	}
}

func TestPromptMissingTemplateErrors(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	config.SetDirs(home, root)
	config.ResetState()
	t.Cleanup(func() {
		config.ResetState()
		config.SetDirs("", "")
	})
	if _, err := Prompt(nil); err == nil {
		t.Fatal("expected an error when prompts/tools.md is missing")
	}
}

func TestWritePlainMessagesAndTextToolCalls(t *testing.T) {
	setupConfig(t)
	tools := []map[string]any{
		{"type": "function", "function": map[string]any{"name": "shout", "description": "Say it loud"}},
	}
	prompt, err := Prompt(tools)
	if err != nil {
		t.Fatal(err)
	}
	messages := []map[string]any{
		{"role": "system", "content": "be brief"},
		{"role": "user", "content": "hi"},
		{"role": "assistant", "content": "on it", "tool_calls": []any{
			map[string]any{"id": "c1", "type": "function", "function": map[string]any{
				"name": "shout", "arguments": `{"text":"<hi>"}`,
			}},
		}},
		{"role": "tool", "tool_call_id": "c1", "content": "HI"},
		{"role": "tool", "tool_call_id": "c1", "content": "2"},
	}
	got := Write(messages, tools)
	if len(got) != 4 {
		t.Fatalf("got %d messages: %#v", len(got), got)
	}
	wantSystem := "be brief\n\n<tools>\n" + prompt + "\n</tools>"
	if got[0]["role"] != "system" || got[0]["content"] != wantSystem {
		t.Fatalf("system = %#v, want content %q", got[0], wantSystem)
	}
	if got[1]["role"] != "user" || got[1]["content"] != "hi" {
		t.Fatalf("user = %#v", got[1])
	}
	wantAssistant := "on it\n<tool_call>\n" +
		`{"name":"shout","arguments":{"text":"<hi>"}}` +
		"\n</tool_call>"
	if got[2]["role"] != "assistant" || got[2]["content"] != wantAssistant {
		t.Fatalf("assistant = %#v\nwant %q", got[2], wantAssistant)
	}
	wantResult := "<tool_response>\nHI\n</tool_response>\n\n<tool_response>\n2\n</tool_response>"
	if got[3]["role"] != "user" || got[3]["content"] != wantResult {
		t.Fatalf("result = %#v\nwant %q", got[3], wantResult)
	}
}

func TestWriteEmptySystemDroppedAndAssistantsNotMerged(t *testing.T) {
	setupConfig(t)
	got := Write([]map[string]any{{"role": "user", "content": "hi"}}, nil)
	if len(got) != 1 || got[0]["role"] != "user" || got[0]["content"] != "hi" {
		t.Fatalf("got %#v", got)
	}
	if len(Write(nil, nil)) != 0 {
		t.Fatal("empty conversation should yield no messages")
	}
	got = Write([]map[string]any{
		{"role": "assistant", "content": "one"},
		{"role": "assistant", "content": "two"},
	}, nil)
	if len(got) != 2 || got[0]["content"] != "one" || got[1]["content"] != "two" {
		t.Fatalf("assistant messages merged: %#v", got)
	}
}

func TestWriteMalformedArgumentsStayText(t *testing.T) {
	setupConfig(t)
	got := Write([]map[string]any{
		{"role": "assistant", "tool_calls": []map[string]any{
			{"function": map[string]any{"name": "a", "arguments": "not json"}},
			{"function": map[string]any{"name": "b", "arguments": ""}},
		}},
	}, nil)
	content := got[0]["content"].(string)
	if !strings.Contains(content, `{"name":"a","arguments":"not json"}`) {
		t.Fatalf("invalid arguments not kept as string: %q", content)
	}
	if !strings.Contains(content, `{"name":"b","arguments":{}}`) {
		t.Fatalf("empty arguments not empty object: %q", content)
	}
}

var callIDRe = regexp.MustCompile(`^call_[0-9a-f]{8}$`)

func TestReadToolCalls(t *testing.T) {
	reply := map[string]any{
		"role":    "assistant",
		"content": "before\n<tool_call>\n{\"name\":\"a\",\"arguments\":\"{\\\"x\\\":1}\"}\n</tool_call>\n<tool_call>{\"name\":\"b\",\"parameters\":{\"y\":2}}</tool_call>\nafter",
		"keep":    "me",
	}
	got := Read(reply)
	if got["role"] != "assistant" || got["keep"] != "me" {
		t.Fatalf("reply fields lost: %#v", got)
	}
	if got["content"] != "before\n\n\nafter" {
		t.Fatalf("content = %q", got["content"])
	}
	calls, ok := got["tool_calls"].([]map[string]any)
	if !ok || len(calls) != 2 {
		t.Fatalf("calls = %#v", got["tool_calls"])
	}
	for _, call := range calls {
		if id, _ := call["id"].(string); !callIDRe.MatchString(id) {
			t.Fatalf("bad call id %q", id)
		}
		if call["type"] != "function" {
			t.Fatalf("type = %#v", call["type"])
		}
	}
	first := calls[0]["function"].(map[string]any)
	if first["name"] != "a" || first["arguments"] != `{"x":1}` {
		t.Fatalf("first = %#v", first)
	}
	second := calls[1]["function"].(map[string]any)
	if second["name"] != "b" {
		t.Fatalf("second = %#v", second)
	}
	if jsonv.String(decodeJSON(t, second["arguments"].(string))) != `{"y":2}` {
		t.Fatalf("second arguments = %q", second["arguments"])
	}
	if _, mutated := reply["tool_calls"]; mutated {
		t.Fatal("Read mutated the original reply")
	}
	if !strings.Contains(reply["content"].(string), "<tool_call>") {
		t.Fatal("Read mutated the original content")
	}
}

func TestReadLooseAndInvalidCalls(t *testing.T) {
	got := Read(map[string]any{"content": `<tool_call>{"name": "shout", "text": "hi"}</tool_call>`})
	calls := got["tool_calls"].([]map[string]any)
	function := calls[0]["function"].(map[string]any)
	if function["name"] != "shout" || function["arguments"] != `{"text":"hi"}` {
		t.Fatalf("loose call = %#v", function)
	}
	if got["content"] != "" {
		t.Fatalf("content = %q", got["content"])
	}

	for _, block := range []string{`{bad}`, `{"arguments":{"a":1}}`, `[1,2]`} {
		out := Read(map[string]any{"content": "<tool_call>" + block + "</tool_call>"})
		call := out["tool_calls"].([]map[string]any)[0]["function"].(map[string]any)
		if call["name"] != "" || call["arguments"] != "{}" {
			t.Fatalf("block %q read as %#v", block, call)
		}
	}

	out := Read(map[string]any{"content": `<tool_call>{"name":"n","arguments":null}</tool_call>`})
	call := out["tool_calls"].([]map[string]any)[0]["function"].(map[string]any)
	if call["arguments"] != "null" {
		t.Fatalf("null arguments = %q", call["arguments"])
	}

	out = Read(map[string]any{"content": `<tool_call>{"name":"n","arguments":[1,2]}</tool_call>`})
	call = out["tool_calls"].([]map[string]any)[0]["function"].(map[string]any)
	if call["arguments"] != "[1,2]" {
		t.Fatalf("numeric arguments = %q", call["arguments"])
	}
}

func TestReadUnclosedBlockAndTrimmingAndNoCalls(t *testing.T) {
	out := Read(map[string]any{"content": "hi\n<tool_call>{\n \"name\":\"a\",\n \"arguments\":\"{}\"\n}"})
	if out["content"] != "hi" {
		t.Fatalf("content = %q", out["content"])
	}
	calls := out["tool_calls"].([]map[string]any)
	if len(calls) != 1 || calls[0]["function"].(map[string]any)["name"] != "a" {
		t.Fatalf("calls = %#v", calls)
	}
	stripped := Read(map[string]any{"content": "  hello  "})
	if stripped["content"] != "hello" {
		t.Fatalf("content = %q", stripped["content"])
	}
	if _, ok := stripped["tool_calls"]; ok {
		t.Fatal("tool_calls added when there were none")
	}
	if stripped["role"] != nil {
		t.Fatalf("unexpected role: %#v", stripped)
	}
}

func TestVisibleHoldsPartialTagAndHidesCalls(t *testing.T) {
	var shown strings.Builder
	calls := 0
	receive := Visible(func(text string) { shown.WriteString(text) }, func() { calls++ })
	for _, piece := range []string{"he", "llo", " <", "to", "ol_", "call>", `{"name":"x"}`} {
		receive(piece)
	}
	if shown.String() != "hello " {
		t.Fatalf("shown = %q", shown.String())
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2 (once TAG is seen, every piece tells on_call)", calls)
	}

	shown.Reset()
	calls = 0
	receive = Visible(func(text string) { shown.WriteString(text) }, func() { calls++ })
	receive("a <")
	receive("b")
	if shown.String() != "a <b" || calls != 0 {
		t.Fatalf("shown = %q, calls = %d", shown.String(), calls)
	}

	calls = 0
	receive = Visible(func(string) {}, func() { calls++ })
	receive("<tool_call>")
	if calls != 1 {
		t.Fatalf("calls = %d", calls)
	}

	plain := Visible(nil, nil)
	plain("anything <tool_call> hidden")
}
