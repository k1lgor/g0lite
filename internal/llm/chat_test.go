package llm

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
)

type capturedRequest struct {
	Method string
	Path   string
	Header http.Header
	Body   map[string]any
	Raw    []byte
}

func newTestServer(t *testing.T, handler func(n int, req capturedRequest, w http.ResponseWriter)) (*httptest.Server, func() []capturedRequest) {
	t.Helper()
	var mu sync.Mutex
	var requests []capturedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		req := capturedRequest{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Raw: raw}
		if len(raw) > 0 {
			var body map[string]any
			if err := jsonv.Decode(raw, &body); err == nil {
				req.Body = body
			}
		}
		mu.Lock()
		n := len(requests)
		requests = append(requests, req)
		mu.Unlock()
		handler(n, req, w)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []capturedRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]capturedRequest(nil), requests...)
	}
}

func writeSSE(w http.ResponseWriter, events ...any) {
	w.Header().Set("Content-Type", "text/event-stream")
	var b strings.Builder
	for _, event := range events {
		b.WriteString("data: ")
		b.WriteString(jsonv.String(event))
		b.WriteString("\n\n")
	}
	b.WriteString("data: [DONE]\n\n")
	_, _ = io.WriteString(w, b.String())
}

func writeStatus(w http.ResponseWriter, status int, body string) {
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func mustMapSlice(t *testing.T, value any) []map[string]any {
	t.Helper()
	found, ok := toMapSlice(value)
	if !ok {
		t.Fatalf("not a list of maps: %T %#v", value, value)
	}
	return found
}

func TestPlain(t *testing.T) {
	extras := map[string]any{"x": 1}
	messages := []Message{
		{"role": "user", "content": "hi", "_extras": extras},
		{"role": "assistant", "content": "yo"},
	}
	plain := Plain(messages)
	if len(plain) != 2 {
		t.Fatalf("len = %d", len(plain))
	}
	if _, ok := plain[0]["_extras"]; ok {
		t.Fatalf("_extras kept: %#v", plain[0])
	}
	if plain[0]["content"] != "hi" || plain[1]["content"] != "yo" {
		t.Fatalf("plain = %#v", plain)
	}
	if _, ok := messages[0]["_extras"]; !ok {
		t.Fatal("original message mutated")
	}
	plain[0]["content"] = "changed"
	if messages[0]["content"] != "hi" {
		t.Fatal("plain message shares map with original")
	}
	empty := Plain(nil)
	if empty == nil || len(empty) != 0 {
		t.Fatalf("Plain(nil) = %#v", empty)
	}
}

func TestCacheBreakpointsAndOverride(t *testing.T) {
	setup(t)
	provider := &Provider{CacheBreakpoints: []string{"claude-*", "anthropic/*", "~anthropic/*"}}
	for _, tc := range []struct {
		model string
		want  bool
	}{
		{"claude-x", true},
		{"anthropic/claude", true},
		{"~anthropic/alias", true},
		{"other/claude-x", false},
		{"", false},
	} {
		if got := CacheBreakpoints(provider, tc.model); got != tc.want {
			t.Errorf("CacheBreakpoints(%q) = %v, want %v", tc.model, got, tc.want)
		}
	}
	hook.Before("extensions.llm.cache_breakpoints", 0, func(c *hook.Call) { c.SetResult(true) })
	if !CacheBreakpoints(provider, "other") {
		t.Fatal("hook override ignored")
	}
}

func TestMarkCacheMarksToolsAndMessagesOnCopiesOnly(t *testing.T) {
	setup(t)
	provider := &Provider{}
	tools := []map[string]any{{"type": "function"}, {"type": "function"}}
	resultParts := []any{
		map[string]any{"type": "text", "text": "result"},
		map[string]any{"type": "image_url"},
	}
	messages := []map[string]any{
		{"role": "system", "content": "s"},
		{"role": "user", "content": "hi"},
		{"role": "tool", "content": resultParts},
	}
	body := map[string]any{"tools": tools, "messages": messages}
	MarkCache(provider, "claude-x", body)

	markedTools := mustMapSlice(t, body["tools"])
	if _, ok := markedTools[0]["cache_control"]; ok {
		t.Fatal("first tool marked")
	}
	if got := jsonv.String(markedTools[1]["cache_control"]); got != `{"type":"ephemeral"}` {
		t.Fatalf("last tool cache_control = %s", got)
	}
	markedMessages := mustMapSlice(t, body["messages"])
	systemParts := mustMapSlice(t, markedMessages[0]["content"])
	if len(systemParts) != 1 || systemParts[0]["type"] != "text" || systemParts[0]["text"] != "s" ||
		jsonv.String(systemParts[0]["cache_control"]) != `{"type":"ephemeral"}` {
		t.Fatalf("system content = %#v", markedMessages[0]["content"])
	}
	if markedMessages[1]["content"] != "hi" {
		t.Fatalf("user content = %#v", markedMessages[1])
	}
	if _, ok := markedMessages[1]["cache_control"]; ok {
		t.Fatal("user message got a marker instead of its text part")
	}
	markedResult, ok := markedMessages[2]["content"].([]any)
	if !ok {
		t.Fatalf("tool result content kind = %T", markedMessages[2]["content"])
	}
	if got := jsonv.String(markedResult[0].(map[string]any)["cache_control"]); got != `{"type":"ephemeral"}` {
		t.Fatalf("tool text cache_control = %s", got)
	}
	if _, ok := markedResult[1].(map[string]any)["cache_control"]; ok {
		t.Fatal("image part marked")
	}
	if got := strings.Count(jsonv.String(body), "cache_control"); got != 3 {
		t.Fatalf("cache_control count = %d, body = %s", got, jsonv.String(body))
	}
	if original := jsonv.String([]any{messages, tools}); strings.Contains(original, "cache_control") {
		t.Fatalf("original messages or tools mutated: %s", original)
	}
}

func TestMarkCacheSelectsLatestSystemAndConversationAndToolOverrides(t *testing.T) {
	setup(t)
	provider := &Provider{}
	body := map[string]any{
		"tools": []map[string]any{{
			"type":          "function",
			"cache_control": map[string]any{"type": "custom"},
		}},
		"messages": []map[string]any{
			{"role": "system", "content": "first"},
			{"role": "developer", "content": []any{
				map[string]any{"type": "image_url"},
				map[string]any{"type": "text", "text": "dev"},
			}},
			{"role": "user", "content": "older"},
			{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "newer"},
				map[string]any{"type": "text", "text": ""},
			}},
		},
	}
	MarkCache(provider, "claude-x", body)
	markedTools := mustMapSlice(t, body["tools"])
	if got := jsonv.String(markedTools[0]["cache_control"]); got != `{"type":"custom"}` {
		t.Fatalf("tool marker should override: %s", got)
	}
	messages := mustMapSlice(t, body["messages"])
	if messages[0]["content"] != "first" {
		t.Fatalf("earlier system marked: %#v", messages[0])
	}
	dev, ok := messages[1]["content"].([]any)
	if !ok {
		t.Fatalf("developer content kind = %T", messages[1]["content"])
	}
	if got := jsonv.String(dev[1].(map[string]any)["cache_control"]); got != `{"type":"ephemeral"}` {
		t.Fatalf("developer marker = %s", got)
	}
	if messages[2]["content"] != "older" {
		t.Fatalf("earlier user marked: %#v", messages[2])
	}
	newer := messages[3]["content"].([]any)
	if got := jsonv.String(newer[0].(map[string]any)["cache_control"]); got != `{"type":"ephemeral"}` {
		t.Fatalf("latest user marker = %s", got)
	}
	if _, ok := newer[1].(map[string]any)["cache_control"]; ok {
		t.Fatal("empty text part was marked")
	}
	if got := strings.Count(jsonv.String(body), "cache_control"); got != 3 {
		t.Fatalf("cache_control count = %d: %s", got, jsonv.String(body))
	}
}

func TestMarkCacheHookCanSkip(t *testing.T) {
	setup(t)
	called := false
	hook.Before("extensions.llm.mark_cache", 0, func(c *hook.Call) {
		called = true
		c.SetResult(nil)
	})
	body := map[string]any{
		"tools":    []map[string]any{{"type": "function"}},
		"messages": []map[string]any{{"role": "system", "content": "s"}},
	}
	MarkCache(&Provider{}, "m", body)
	if !called || strings.Contains(jsonv.String(body), "cache_control") {
		t.Fatalf("called=%v body=%s", called, jsonv.String(body))
	}
}

func TestAppendDetail(t *testing.T) {
	original := map[string]any{"type": "reasoning.text", "index": 0, "text": "a"}
	details := appendDetail(nil, original)
	details = appendDetail(details, map[string]any{"type": "reasoning.text", "index": 0, "text": "b"})
	details = appendDetail(details, map[string]any{"type": "reasoning.text", "index": 0, "signature": "sig"})
	if len(details) != 1 {
		t.Fatalf("len = %d: %#v", len(details), details)
	}
	if details[0]["text"] != "ab" || details[0]["signature"] != "sig" {
		t.Fatalf("joined detail = %#v", details[0])
	}
	if original["text"] != "a" || original["signature"] != nil {
		t.Fatalf("piece mutated: %#v", original)
	}

	details = appendDetail(details, map[string]any{"type": "reasoning.encrypted", "index": 1, "data": "xyz"})
	if len(details) != 2 || details[1]["data"] != "xyz" {
		t.Fatalf("details = %#v", details)
	}
	details = appendDetail(details, map[string]any{"type": "reasoning.encrypted", "index": 1, "data": "12"})
	if len(details) != 2 || details[1]["data"] != "xyz12" {
		t.Fatalf("concatenated data = %#v", details[1])
	}
	details = appendDetail(details, map[string]any{"type": "reasoning.encrypted", "index": 1, "data": nil})
	if len(details) != 2 || details[1]["data"] != "xyz12" {
		t.Fatalf("nil overwrote data: %#v", details[1])
	}
	details = appendDetail(details, map[string]any{"type": "reasoning.other", "index": 1, "data": "new"})
	if len(details) != 3 || details[2]["type"] != "reasoning.other" || details[2]["data"] != "new" {
		t.Fatalf("type mismatch should append copy: %#v", details)
	}
	details = appendDetail(details, map[string]any{"type": "reasoning.other", "index": 1, "data": "er", "extra": "x"})
	if len(details) != 3 || details[2]["data"] != "newer" || details[2]["extra"] != "x" {
		t.Fatalf("matched new detail: %#v", details[2])
	}

	numeric := appendDetail(nil, map[string]any{"type": "x", "index": 0, "text": "a"})
	numeric = appendDetail(numeric, map[string]any{"type": "x", "index": json.Number("0"), "text": "b"})
	if len(numeric) != 1 || numeric[0]["text"] != "ab" {
		t.Fatalf("numeric index mismatch: %#v", numeric)
	}

	tool := appendDetail(nil, map[string]any{"type": "tool", "id": "a", "text": "x"})
	tool = appendDetail(tool, map[string]any{"type": "tool", "id": "b", "text": "y"})
	if len(tool) != 2 {
		t.Fatalf("id mismatch should append: %#v", tool)
	}
}

func TestReplayRestoresOnlySameRouteAssistantExtras(t *testing.T) {
	route := "route-1"
	details := []any{map[string]any{"type": "reasoning.text", "text": "t"}}
	messages := []Message{
		{"role": "user", "content": "hi", "_extras": map[string]any{"llm.route": route, "llm.replay": []any{"reasoning", "not assistant"}}},
		{"role": "assistant", "content": "", "_extras": map[string]any{"llm.route": route, "llm.replay": []any{"reasoning", "why"}, "llm.reasoning": "why"}},
		{"role": "assistant", "content": "", "_extras": map[string]any{"llm.route": route, "llm.replay": []any{"reasoning_details", details}}},
		{"role": "assistant", "content": "", "_extras": map[string]any{"llm.route": "other", "llm.replay": []any{"reasoning", "no"}}},
		{"role": "assistant", "content": "", "_extras": map[string]any{"llm.route": route, "llm.replay": []any{"reasoning", nil}, "llm.reasoning": "kept"}},
		{"role": "assistant", "content": "", "_extras": map[string]any{"llm.route": route, "llm.replay": []any{"reasoning", nil}}},
		{"role": "assistant", "content": "", "_extras": map[string]any{"llm.route": route}},
		{"role": "assistant", "content": "", "_extras": "not a map"},
	}
	outgoing := Plain(messages)
	sent := Replay(context.Background(), messages, outgoing, route)
	if !sent["reasoning"] || !sent["reasoning_details"] || len(sent) != 2 {
		t.Fatalf("sent = %#v", sent)
	}
	if outgoing[0]["reasoning"] != nil {
		t.Fatal("replayed into user message")
	}
	if outgoing[1]["reasoning"] != "why" {
		t.Fatalf("outgoing[1] = %#v", outgoing[1])
	}
	if _, ok := outgoing[1]["_extras"]; ok {
		t.Fatal("_extras leaked into outgoing")
	}
	if jsonv.String(outgoing[2]["reasoning_details"]) != jsonv.String(details) {
		t.Fatalf("details = %s", jsonv.String(outgoing[2]["reasoning_details"]))
	}
	if _, ok := outgoing[3]["reasoning"]; ok {
		t.Fatal("replayed into wrong route")
	}
	if outgoing[4]["reasoning"] != "kept" {
		t.Fatalf("nil value fallback = %#v", outgoing[4])
	}
	if _, ok := outgoing[5]["reasoning"]; ok {
		t.Fatal("missing llm.reasoning should skip safely")
	}
	if messages[1]["reasoning"] != nil {
		t.Fatal("original message mutated")
	}
	short := Replay(context.Background(), messages[:2], outgoing[:1], route)
	if len(short) != 0 {
		t.Fatalf("short zip sent = %#v", short)
	}

	resumed := jsonv.DeepCopy(messages)
	outgoing2 := Plain(resumed)
	sent2 := Replay(context.Background(), resumed, outgoing2, route)
	if !sent2["reasoning"] || !sent2["reasoning_details"] {
		t.Fatalf("after roundtrip sent = %#v", sent2)
	}
	if outgoing2[1]["reasoning"] != "why" || jsonv.String(outgoing2[2]["reasoning_details"]) != jsonv.String(details) {
		t.Fatalf("after roundtrip outgoing = %#v", outgoing2)
	}
}

func TestReplayHookOverrides(t *testing.T) {
	setup(t)
	hook.Before("extensions.llm.replay", 0, func(c *hook.Call) {
		c.SetResult(map[string]bool{"custom": true})
	})
	got := Replay(context.Background(), nil, nil, "route")
	if !got["custom"] || len(got) != 1 {
		t.Fatalf("replay hook result = %#v", got)
	}
}

func TestRouteHashMatchesPythonJSONArray(t *testing.T) {
	sum := sha256.Sum256([]byte(`["a", "https://u", "m"]`))
	want := fmt.Sprintf("%x", sum)
	if got := routeHash("a", "https://u", "m"); got != want {
		t.Fatalf("routeHash = %s, want %s", got, want)
	}
	quoted := sha256.Sum256([]byte(`["na\"me", "u", "m"]`))
	if got := routeHash(`na"me`, "u", "m"); got != fmt.Sprintf("%x", quoted) {
		t.Fatalf("escaped routeHash = %s", got)
	}
}

func TestChatCompletionsAssemblesSSEAndSendsRequest(t *testing.T) {
	setup(t)
	t.Setenv("TEST_API_KEY", "secret")
	t.Setenv("SESSION_VAR", "sess-1")
	srv, requests := newTestServer(t, func(n int, req capturedRequest, w http.ResponseWriter) {
		idx := json.Number("0")
		writeSSE(w,
			map[string]any{"usage": map[string]any{
				"prompt_tokens": 10, "completion_tokens": 4, "total_tokens": 14,
				"prompt_tokens_details": map[string]any{"cached_tokens": 3},
			}},
			map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": "\n\n hel"}}}},
			map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": "lo"}}}},
			map[string]any{"choices": []any{map[string]any{"delta": map[string]any{
				"reasoning_content": " a",
				"reasoning_opaque":  "op",
				"reasoning_details": []any{map[string]any{"type": "reasoning.text", "index": idx, "text": "a"}},
			}}}},
			map[string]any{"choices": []any{map[string]any{"delta": map[string]any{
				"reasoning_content": "b ",
				"reasoning_details": []any{
					map[string]any{"type": "reasoning.text", "index": idx, "text": "b"},
					map[string]any{"type": "reasoning.encrypted", "index": json.Number("1"), "data": "xyz"},
				},
			}}}},
			map[string]any{"choices": []any{map[string]any{"delta": map[string]any{
				"reasoning_details": []any{map[string]any{"type": "reasoning.text", "index": idx, "signature": "sig"}},
			}}}},
			map[string]any{"choices": []any{map[string]any{"delta": map[string]any{
				"tool_calls": []any{map[string]any{"index": idx, "id": "call_a", "function": map[string]any{"name": "term", "arguments": `{"command":`}}},
			}}}},
			map[string]any{"choices": []any{map[string]any{"delta": map[string]any{
				"tool_calls": []any{map[string]any{"index": idx, "function": map[string]any{"arguments": ` "ls"}`}}},
			}}}},
			map[string]any{"choices": []any{map[string]any{"delta": map[string]any{
				"tool_calls": []any{map[string]any{"index": json.Number("1"), "function": map[string]any{"name": "shout", "arguments": `{"text":"hi"}`}}},
			}}}},
			map[string]any{"choices": []any{map[string]any{"delta": map[string]any{
				"tool_calls": []any{map[string]any{"function": map[string]any{"name": "whole", "arguments": "{}"}}},
			}}}},
		)
	})
	provider := &Provider{
		Name: "test", URL: srv.URL + "/v1/", Key: "$TEST_API_KEY", API: "chat",
		Body:    map[string]any{"temperature": 0.5, "extra": map[string]any{"k": "v"}},
		Headers: map[string]string{"X-Session": "$SESSION_VAR", "X-Title": "custom"},
	}
	var shown []string
	calling := 0
	hook.After("extensions.llm.calling", 0, func(c *hook.Call) { calling++ })
	messages := []Message{{"role": "user", "content": "a <b> & c", "_extras": map[string]any{"secret": true}}}
	tools := []map[string]any{{"type": "function", "function": map[string]any{"name": "term"}}}
	reply, err := ChatCompletions(context.Background(), provider, "m1", messages, func(text string) { shown = append(shown, text) }, tools)
	if err != nil {
		t.Fatalf("ChatCompletions: %v", err)
	}
	if reply["role"] != "assistant" || reply["content"] != "hello" {
		t.Fatalf("reply = %#v", reply)
	}
	if len(shown) != 2 || shown[0] != "hel" || shown[1] != "lo" {
		t.Fatalf("shown = %#v", shown)
	}
	if calling != 4 {
		t.Fatalf("calling = %d, want 4", calling)
	}
	calls := mustMapSlice(t, reply["tool_calls"])
	if len(calls) != 3 {
		t.Fatalf("calls = %#v", calls)
	}
	if calls[0]["id"] != "call_a" || calls[0]["type"] != "function" {
		t.Fatalf("call0 = %#v", calls[0])
	}
	fn0 := calls[0]["function"].(map[string]any)
	if fn0["name"] != "term" || fn0["arguments"] != `{"command": "ls"}` {
		t.Fatalf("call0 function = %#v", fn0)
	}
	if calls[1]["id"] != "call_2" || calls[1]["function"].(map[string]any)["name"] != "shout" {
		t.Fatalf("call1 = %#v", calls[1])
	}
	if calls[2]["id"] != "call_3" || calls[2]["function"].(map[string]any)["name"] != "whole" {
		t.Fatalf("call2 = %#v", calls[2])
	}

	extras, ok := reply["_extras"].(map[string]any)
	if !ok {
		t.Fatalf("extras = %#v", reply["_extras"])
	}
	if extras["llm.route"] != routeHash("test", srv.URL+"/v1/", "m1") {
		t.Fatalf("route = %#v", extras["llm.route"])
	}
	if extras["llm.reasoning"] != " ab " {
		t.Fatalf("reasoning = %#v", extras["llm.reasoning"])
	}
	pair, ok := extras["llm.replay"].([]any)
	if !ok || len(pair) != 2 || pair[0] != "reasoning_details" {
		t.Fatalf("replay pair = %#v", extras["llm.replay"])
	}
	details := mustMapSlice(t, pair[1])
	if len(details) != 2 {
		t.Fatalf("details = %#v", details)
	}
	if details[0]["type"] != "reasoning.text" || details[0]["text"] != "ab" || details[0]["signature"] != "sig" {
		t.Fatalf("detail0 = %#v", details[0])
	}
	if details[1]["type"] != "reasoning.encrypted" || details[1]["data"] != "xyz" {
		t.Fatalf("detail1 = %#v", details[1])
	}
	wantUsage := `{"completion_tokens":4,"prompt_tokens":10,"prompt_tokens_details":{"cached_tokens":3},"total_tokens":14}`
	if got := jsonv.String(Usage); got != wantUsage {
		t.Fatalf("usage = %s, want %s", got, wantUsage)
	}

	reqs := requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d", len(reqs))
	}
	req := reqs[0]
	if req.Method != "POST" || req.Path != "/v1/chat/completions" {
		t.Fatalf("request line = %s %s", req.Method, req.Path)
	}
	if req.Header.Get("Content-Type") != "application/json" || req.Header.Get("User-Agent") != "g0lite" ||
		req.Header.Get("Authorization") != "Bearer secret" || req.Header.Get("X-Session") != "sess-1" ||
		req.Header.Get("X-Title") != "custom" {
		t.Fatalf("headers = %#v", req.Header)
	}
	if strings.Contains(string(req.Raw), `\u003c`) || strings.Contains(string(req.Raw), `\u0026`) {
		t.Fatalf("request JSON HTML-escaped: %s", req.Raw)
	}
	if !strings.Contains(string(req.Raw), `a <b> & c`) {
		t.Fatalf("request raw = %s", req.Raw)
	}
	if req.Body["model"] != "m1" || req.Body["stream"] != true || jsonv.String(req.Body["temperature"]) != "0.5" {
		t.Fatalf("request body = %s", jsonv.String(req.Body))
	}
	if jsonv.String(req.Body["stream_options"]) != `{"include_usage":true}` {
		t.Fatalf("stream_options = %s", jsonv.String(req.Body["stream_options"]))
	}
	if jsonv.String(req.Body["extra"]) != `{"k":"v"}` {
		t.Fatalf("extra body not merged: %s", jsonv.String(req.Body))
	}
	if len(mustMapSlice(t, req.Body["tools"])) != 1 {
		t.Fatalf("tools not sent: %s", jsonv.String(req.Body))
	}
	sentMessages := mustMapSlice(t, req.Body["messages"])
	if len(sentMessages) != 1 || sentMessages[0]["content"] != "a <b> & c" {
		t.Fatalf("messages = %#v", sentMessages)
	}
	if _, ok := sentMessages[0]["_extras"]; ok {
		t.Fatalf("_extras sent: %#v", sentMessages[0])
	}
}

func TestChatCompletionsReasoningReplayChoices(t *testing.T) {
	setup(t)
	delta := func(fields map[string]any) Message {
		return map[string]any{"choices": []any{map[string]any{"delta": fields}}}
	}
	srv, _ := newTestServer(t, func(n int, req capturedRequest, w http.ResponseWriter) {
		switch n {
		case 0:
			writeSSE(w, delta(map[string]any{"reasoning_opaque": "opq"}))
		case 1:
			writeSSE(w, delta(map[string]any{"reasoning_text": "why"}))
		case 2:
			writeSSE(w, delta(map[string]any{"reasoning": " a "}), delta(map[string]any{"reasoning": "b "}))
		case 3:
			writeSSE(w, delta(map[string]any{"reasoning_text": "t", "reasoning": "r"}))
		case 4:
			writeSSE(w, delta(map[string]any{"content": "hi"}))
		case 5:
			writeSSE(w, delta(map[string]any{
				"reasoning": "r", "reasoning_opaque": "o",
				"reasoning_details": []any{map[string]any{"type": "reasoning.text", "index": json.Number("0"), "text": "t"}},
			}))
		default:
			writeSSE(w, delta(map[string]any{"content": "ok"}))
		}
	})
	provider := &Provider{Name: "test", URL: srv.URL, API: "chat"}
	ask := func() Message {
		reply, err := ChatCompletions(context.Background(), provider, "m", nil, nil, nil)
		if err != nil {
			t.Fatalf("ChatCompletions: %v", err)
		}
		return reply
	}

	opaque := ask()
	extras := opaque["_extras"].(map[string]any)
	pair := extras["llm.replay"].([]any)
	if pair[0] != "reasoning_opaque" || pair[1] != "opq" {
		t.Fatalf("opaque pair = %#v", pair)
	}
	if _, ok := extras["llm.reasoning"]; ok {
		t.Fatalf("opaque added reasoning: %#v", extras)
	}

	textField := ask()
	extras = textField["_extras"].(map[string]any)
	pair = extras["llm.replay"].([]any)
	if pair[0] != "reasoning_text" || pair[1] != nil || extras["llm.reasoning"] != "why" {
		t.Fatalf("reasoning_text extras = %#v", extras)
	}

	accumulated := ask()
	extras = accumulated["_extras"].(map[string]any)
	pair = extras["llm.replay"].([]any)
	if pair[0] != "reasoning" || pair[1] != nil || extras["llm.reasoning"] != " a b " {
		t.Fatalf("accumulated extras = %#v", extras)
	}
	if extras["llm.reasoning"] != " a b " {
		t.Fatalf("reasoning should accumulate untrimmed: %#v", extras["llm.reasoning"])
	}

	priority := ask()
	extras = priority["_extras"].(map[string]any)
	pair = extras["llm.replay"].([]any)
	if pair[0] != "reasoning" || pair[1] != nil || extras["llm.reasoning"] != "r" {
		t.Fatalf("priority extras = %#v", extras)
	}

	plainReply := ask()
	if _, ok := plainReply["_extras"]; ok || plainReply["content"] != "hi" {
		t.Fatalf("plain reply = %#v", plainReply)
	}

	preferred := ask()
	extras = preferred["_extras"].(map[string]any)
	pair = extras["llm.replay"].([]any)
	if pair[0] != "reasoning_details" || extras["llm.reasoning"] != "r" {
		t.Fatalf("precedence extras = %#v", extras)
	}
}

func TestChatCompletionsErrors(t *testing.T) {
	setup(t)
	providerFor := func(t *testing.T, handler func(http.ResponseWriter, *http.Request)) *Provider {
		srv := httptest.NewServer(http.HandlerFunc(handler))
		t.Cleanup(srv.Close)
		return &Provider{Name: "test", URL: srv.URL, API: "chat"}
	}
	ask := func(t *testing.T, p *Provider) error {
		_, err := ChatCompletions(context.Background(), p, "m", []Message{{"role": "user", "content": "hi"}}, nil, nil)
		return err
	}

	err := ask(t, providerFor(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, map[string]any{"error": "bad input"})
	}))
	if err == nil || err.Error() != "test: bad input" || IsUnavailable(err) {
		t.Fatalf("string stream error = %v unavailable=%v", err, IsUnavailable(err))
	}

	err = ask(t, providerFor(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, map[string]any{"error": map[string]any{"message": "busy", "code": 503}})
	}))
	if err == nil || !IsUnavailable(err) || !strings.HasPrefix(err.Error(), "test: ") || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("503 stream error = %v unavailable=%v", err, IsUnavailable(err))
	}

	err = ask(t, providerFor(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, map[string]any{"error": map[string]any{"message": "bad", "code": 400}})
	}))
	if err == nil || IsUnavailable(err) || !strings.Contains(err.Error(), "bad") {
		t.Fatalf("400 stream error = %v unavailable=%v", err, IsUnavailable(err))
	}

	for _, tc := range []struct {
		code    int
		body    string
		wantUn  bool
		wantMsg string
	}{
		{400, "bad request", false, "test answered 400: bad request"},
		{401, "wrong key", false, "test answered 401: wrong key"},
		{408, "timeout", true, "test answered 408: timeout"},
		{429, "slow down", true, "test answered 429: slow down"},
		{503, "overloaded", true, "test answered 503: overloaded"},
	} {
		code, body := tc.code, tc.body
		err := ask(t, providerFor(t, func(w http.ResponseWriter, r *http.Request) {
			writeStatus(w, code, body)
		}))
		if err == nil || err.Error() != tc.wantMsg || IsUnavailable(err) != tc.wantUn {
			t.Errorf("HTTP %d: err=%v unavailable=%v", code, err, IsUnavailable(err))
		}
	}

	err = ask(t, providerFor(t, func(w http.ResponseWriter, r *http.Request) {
		writeStatus(w, 400, strings.Repeat("x", 600)+"  \n")
	}))
	prefix := "test answered 400: "
	if err == nil || err.Error() != prefix+strings.Repeat("x", 500) {
		t.Fatalf("truncated body error = %q", err)
	}

	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closed.URL
	closed.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = ChatCompletions(ctx, &Provider{Name: "test", URL: closedURL, API: "chat"}, "m", []Message{{"role": "user", "content": "hi"}}, nil, nil)
	if err == nil || !IsUnavailable(err) || !strings.Contains(err.Error(), "cannot be reached at "+closedURL) {
		t.Fatalf("connection error = %v unavailable=%v", err, IsUnavailable(err))
	}

	canceledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	_, err = ChatCompletions(canceledCtx, &Provider{Name: "test", URL: closedURL + "/unused", API: "chat"}, "m", []Message{{"role": "user", "content": "hi"}}, nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context error = %v", err)
	}
}

func TestModels(t *testing.T) {
	setup(t)
	t.Setenv("SESSION_VAR", "one")
	srv, requests := newTestServer(t, func(n int, req capturedRequest, w http.ResponseWriter) {
		if req.Path != "/v1/models" {
			writeStatus(w, 404, "not found")
			return
		}
		switch n {
		case 0, 1:
			writeStatus(w, 200, `{"data":[{"id":"b"},{"id":"a"},{"id":"c"}]}`)
		case 2:
			writeStatus(w, 200, `{"other":1}`)
		case 3:
			writeStatus(w, 200, `{"data":[{"name":"x"}]}`)
		default:
			writeStatus(w, 200, `not json`)
		}
	})
	provider := &Provider{Name: "test", URL: srv.URL + "/v1", Key: "$TEST_API_KEY", Headers: map[string]string{"X-Session": "$SESSION_VAR", "X-Title": "custom"}}
	t.Setenv("TEST_API_KEY", "secret")
	models, err := Models(context.Background(), provider)
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if len(models) != 3 || models[0] != "a" || models[1] != "b" || models[2] != "c" {
		t.Fatalf("models = %#v", models)
	}
	req := requests()[0]
	if req.Method != "GET" || req.Path != "/v1/models" {
		t.Fatalf("request = %s %s", req.Method, req.Path)
	}
	if req.Header.Get("Authorization") != "Bearer secret" || req.Header.Get("User-Agent") != "g0lite" ||
		req.Header.Get("X-Session") != "one" || req.Header.Get("X-Title") != "custom" {
		t.Fatalf("headers = %#v", req.Header)
	}
	if len(req.Raw) != 0 {
		t.Fatalf("GET sent a body: %q", req.Raw)
	}

	if err := os.Setenv("SESSION_VAR", "two"); err != nil {
		t.Fatal(err)
	}
	if _, err := Models(context.Background(), provider); err != nil {
		t.Fatal(err)
	}
	if got := requests()[1].Header.Get("X-Session"); got != "two" {
		t.Fatalf("session header not resolved per request: %q", got)
	}

	// Invalid responses error.
	if _, err := Models(context.Background(), provider); err == nil || !strings.Contains(err.Error(), "data") {
		t.Fatalf("missing data error = %v", err)
	}
	if _, err := Models(context.Background(), provider); err == nil || !strings.Contains(err.Error(), "id") {
		t.Fatalf("missing id error = %v", err)
	}
	if _, err := Models(context.Background(), provider); err == nil {
		t.Fatal("invalid JSON should error")
	}
}

func TestModelsHookAndAuthHook(t *testing.T) {
	setup(t)
	hook.Before("extensions.llm.models", 0, func(c *hook.Call) {
		provider := c.Args[0].(*Provider)
		if provider.Name == "bedrock" {
			c.SetResult([]string{"suggested"})
		}
	})
	models, err := Models(context.Background(), &Provider{Name: "bedrock", URL: "http://127.0.0.1:1/v1"})
	if err != nil || len(models) != 1 || models[0] != "suggested" {
		t.Fatalf("hooked models = %#v, %v", models, err)
	}

	hook.Reset()
	t.Setenv("TEST_API_KEY", "secret")
	hook.Before("extensions.llm.auth", 0, func(c *hook.Call) {
		provider := c.Args[0].(*Provider)
		if provider.API == "gemini" {
			c.SetResult(map[string]string{"x-goog-api-key": "google-key"})
		}
	})
	srv, requests := newTestServer(t, func(n int, req capturedRequest, w http.ResponseWriter) {
		writeStatus(w, 200, `{"data":[{"id":"a"}]}`)
	})
	provider := &Provider{Name: "gemini", URL: srv.URL, Key: "$TEST_API_KEY", API: "gemini"}
	if _, err := Models(context.Background(), provider); err != nil {
		t.Fatalf("Models: %v", err)
	}
	header := requests()[0].Header
	if header.Get("x-goog-api-key") != "google-key" || header.Get("Authorization") != "" {
		t.Fatalf("gemini headers = %#v", header)
	}
}

func TestChatEventsCacheRejectionRetriedAndRemembered(t *testing.T) {
	setup(t)
	success := map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"reasoning": "why", "content": "yes"}}}}
	srv, requests := newTestServer(t, func(n int, req capturedRequest, w http.ResponseWriter) {
		switch n {
		case 0, 2, 3:
			writeSSE(w, success)
		case 1:
			writeStatus(w, 400, "Unknown field tools.0.cache_control")
		default:
			writeStatus(w, 500, "unexpected")
		}
	})
	saveConfig(t, map[string]any{
		"provider": "test",
		"model":    "claude-x",
		"providers": map[string]any{"test": map[string]any{
			"url": srv.URL, "key": "", "cache_breakpoints": []any{"claude-*"},
		}},
	})
	tools := []map[string]any{{"type": "function", "function": map[string]any{"name": "test"}}}
	messages := []Message{{"role": "user", "content": "go"}}
	reply, err := Complete(context.Background(), messages, func(string) {}, nil)
	if err != nil {
		t.Fatalf("first Complete: %v", err)
	}
	messages = append(messages, reply, Message{"role": "user", "content": "again"})
	for i := 0; i < 2; i++ {
		if _, err := Complete(context.Background(), messages, func(string) {}, tools); err != nil {
			t.Fatalf("Complete %d: %v", i, err)
		}
	}
	reqs := requests()
	if len(reqs) != 4 {
		t.Fatalf("requests = %d, want 4", len(reqs))
	}
	first := reqs[1].Body
	retry := reqs[2].Body
	later := reqs[3].Body
	if !strings.Contains(jsonv.String(first["tools"]), "cache_control") {
		t.Fatalf("first attempt missing tool cache marker: %s", jsonv.String(first["tools"]))
	}
	if strings.Contains(jsonv.String(retry), "cache_control") {
		t.Fatalf("retry still has cache_control: %s", jsonv.String(retry))
	}
	if jsonv.String(retry["tools"]) != jsonv.String(tools) {
		t.Fatalf("retry tools = %s, want %s", jsonv.String(retry["tools"]), jsonv.String(tools))
	}
	retryMessages := mustMapSlice(t, retry["messages"])
	if len(retryMessages) != 3 || retryMessages[1]["reasoning"] != "why" {
		t.Fatalf("replay was lost on retry: %#v", retryMessages)
	}
	if retryMessages[2]["content"] != "again" {
		t.Fatalf("retry last message = %#v", retryMessages[2])
	}
	if jsonv.String(retry) != jsonv.String(later) {
		t.Fatalf("later request differs from retry:\n%s\n%s", jsonv.String(retry), jsonv.String(later))
	}
	if strings.Contains(jsonv.String([]any{messages, tools}), "cache_control") {
		t.Fatal("original messages or tools mutated")
	}
	if strings.Contains(string(reqs[1].Raw), "cache_control") == false {
		t.Fatal("first attempt request raw should contain marker")
	}
}

func TestChatEventsReplayRejectionRetriedAndRemembered(t *testing.T) {
	setup(t)
	success := map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"reasoning_content": "why", "content": "yes"}}}}
	srv, requests := newTestServer(t, func(n int, req capturedRequest, w http.ResponseWriter) {
		switch n {
		case 0, 3, 4:
			writeSSE(w, success)
		case 1:
			writeStatus(w, 400, "reasoning_content is required")
		case 2:
			writeStatus(w, 422, "unknown field reasoning_content")
		default:
			writeStatus(w, 500, "unexpected")
		}
	})
	saveConfig(t, map[string]any{
		"provider": "deepseek",
		"model":    "m",
		"providers": map[string]any{"deepseek": map[string]any{
			"url": srv.URL, "key": "",
		}},
	})
	history := []Message{}
	reply, err := Complete(context.Background(), history, func(string) {}, nil)
	if err != nil {
		t.Fatalf("first Complete: %v", err)
	}
	history = append(history, reply)
	_, err = Complete(context.Background(), history, func(string) {}, nil)
	if err == nil || !strings.Contains(err.Error(), "required") {
		t.Fatalf("required error = %v", err)
	}
	if _, err := Complete(context.Background(), history, func(string) {}, nil); err != nil {
		t.Fatalf("rejected replay fallback: %v", err)
	}
	if _, err := Complete(context.Background(), history, func(string) {}, nil); err != nil {
		t.Fatalf("remembered rejection: %v", err)
	}
	reqs := requests()
	if len(reqs) != 5 {
		t.Fatalf("requests = %d, want 5", len(reqs))
	}
	for _, idx := range []int{1, 2} {
		msgs := mustMapSlice(t, reqs[idx].Body["messages"])
		if len(msgs) != 1 || msgs[0]["reasoning_content"] != "why" {
			t.Fatalf("request %d messages = %#v", idx, msgs)
		}
	}
	plain := jsonv.String(Plain(history))
	for _, idx := range []int{3, 4} {
		if got := jsonv.String(reqs[idx].Body["messages"]); got != plain {
			t.Fatalf("request %d messages = %s, want %s", idx, got, plain)
		}
	}
}

func TestChatEventsUnrelatedRejectionNotRetried(t *testing.T) {
	setup(t)
	srv, requests := newTestServer(t, func(n int, req capturedRequest, w http.ResponseWriter) {
		writeStatus(w, 400, "bad model")
	})
	saveConfig(t, map[string]any{
		"provider": "test",
		"model":    "claude-x",
		"providers": map[string]any{"test": map[string]any{
			"url": srv.URL, "key": "", "cache_breakpoints": []any{"claude-*"},
		}},
	})
	_, err := Complete(context.Background(), []Message{{"role": "user", "content": "hi"}}, func(string) {}, nil)
	if err == nil || err.Error() != "test answered 400: bad model" || IsUnavailable(err) {
		t.Fatalf("error = %v unavailable=%v", err, IsUnavailable(err))
	}
	if len(requests()) != 1 {
		t.Fatalf("requests = %d, want 1", len(requests()))
	}
}

func TestChatEventsCacheRejectionWithoutCacheNotRetried(t *testing.T) {
	setup(t)
	srv, requests := newTestServer(t, func(n int, req capturedRequest, w http.ResponseWriter) {
		writeStatus(w, 400, "unknown field cache_control")
	})
	saveConfig(t, map[string]any{
		"provider": "test",
		"model":    "m",
		"providers": map[string]any{"test": map[string]any{
			"url": srv.URL, "key": "",
		}},
	})
	_, err := Complete(context.Background(), []Message{{"role": "user", "content": "hi"}}, func(string) {}, nil)
	if err == nil || !strings.Contains(err.Error(), "cache_control") {
		t.Fatalf("error = %v", err)
	}
	if len(requests()) != 1 {
		t.Fatalf("requests = %d, want 1", len(requests()))
	}
}

func collectChat(ctx context.Context, p *Provider, messages []Message, body map[string]any, route string) ([]Message, error) {
	events, errs := ChatEvents(ctx, p, messages, body, route)
	var out []Message
	for event := range events {
		out = append(out, event)
	}
	return out, <-errs
}

func TestChatEventsBodyOverridesSkipAutomaticChanges(t *testing.T) {
	setup(t)
	srv, requests := newTestServer(t, func(n int, req capturedRequest, w http.ResponseWriter) {
		writeSSE(w, map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": "ok"}}}})
	})
	provider := &Provider{Name: "test", URL: srv.URL, API: "chat", CacheBreakpoints: []string{"claude-*"}}
	overrideMessages := []map[string]any{{"role": "user", "content": "override"}}
	tools := []map[string]any{{"type": "function", "function": map[string]any{"name": "test"}}}
	body := map[string]any{"model": "claude-x", "messages": overrideMessages, "tools": tools}
	events, err := collectChat(context.Background(), provider, []Message{
		{"role": "assistant", "content": "", "_extras": map[string]any{"llm.route": "x", "llm.replay": []any{"reasoning", "no"}}},
	}, body, "x")
	if err != nil || len(events) != 1 {
		t.Fatalf("events = %#v err = %v", events, err)
	}
	req := requests()[0].Body
	if strings.Contains(jsonv.String(req), "cache_control") {
		t.Fatalf("body.messages override was marked: %s", jsonv.String(req))
	}
	if jsonv.String(req["messages"]) != jsonv.String(overrideMessages) {
		t.Fatalf("override messages changed: %s", jsonv.String(req["messages"]))
	}

	body2 := map[string]any{
		"model":          "claude-x",
		"cache_control":  map[string]any{"type": "ephemeral"},
		"tools":          tools,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	events, err = collectChat(context.Background(), provider, []Message{
		{"role": "system", "content": "s"},
		{"role": "user", "content": "hi"},
	}, body2, "y")
	if err != nil || len(events) != 1 {
		t.Fatalf("events = %#v err = %v", events, err)
	}
	req = requests()[1].Body
	if jsonv.String(req["cache_control"]) != `{"type":"ephemeral"}` {
		t.Fatalf("top-level cache_control lost: %s", jsonv.String(req))
	}
	if got := strings.Count(jsonv.String(req), "cache_control"); got != 1 {
		t.Fatalf("automatic markers added despite top-level cache_control: %s", jsonv.String(req))
	}
}

func TestEventsStreamsAndErrors(t *testing.T) {
	setup(t)
	srv, requests := newTestServer(t, func(n int, req capturedRequest, w http.ResponseWriter) {
		if req.Method == "GET" && req.Path == "/models" {
			writeStatus(w, 200, `{"data":[{"id":"z"}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch n {
		case 0:
			_, _ = io.WriteString(w, "ignored line\ndata: {\"a\":1}\n\ndata: [DONE]\n\n")
		case 1:
			_, _ = io.WriteString(w, "data: {\"a\":2}\n\ndata: {bad}\n\ndata: [DONE]\n\n")
		default:
			writeStatus(w, 400, "bad events")
		}
	})
	provider := &Provider{Name: "test", URL: srv.URL, API: "chat"}
	events, errs := Events(context.Background(), provider, "/chat/completions", map[string]any{"model": "m"})
	var got []Message
	for event := range events {
		got = append(got, event)
	}
	if err := <-errs; err != nil {
		t.Fatalf("Events error: %v", err)
	}
	if len(got) != 1 || jsonv.String(got[0]["a"]) != "1" {
		t.Fatalf("events = %#v", got)
	}
	if req := requests()[0]; req.Method != "POST" || req.Path != "/chat/completions" || jsonv.String(req.Body["model"]) != `"m"` {
		t.Fatalf("request = %#v", req)
	}

	events, errs = Events(context.Background(), provider, "/chat/completions", map[string]any{"model": "m"})
	got = nil
	for event := range events {
		got = append(got, event)
	}
	if err := <-errs; err == nil {
		t.Fatal("malformed SSE should error")
	}
	if len(got) != 1 {
		t.Fatalf("events before error = %#v", got)
	}

	events, errs = Events(context.Background(), provider, "/chat/completions", map[string]any{"model": "m"})
	for range events {
	}
	if err := <-errs; err == nil || err.Error() != "test answered 400: bad events" {
		t.Fatalf("http error = %v", err)
	}

	// GET when body is empty, and connection break mid-stream wrapped as unavailable.
	hook.Before("extensions.llm.fetch", 0, func(c *hook.Call) {
		pr, pw := io.Pipe()
		go func() {
			_, _ = io.WriteString(pw, "data: {\"a\":3}\n\n")
			_ = pw.CloseWithError(errors.New("boom"))
		}()
		c.SetResult(&http.Response{StatusCode: 200, Body: pr, Header: http.Header{}})
	})
	events, errs = Events(context.Background(), provider, "/chat/completions", nil)
	got = nil
	for event := range events {
		got = append(got, event)
	}
	err := <-errs
	if err == nil || !IsUnavailable(err) || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("mid-stream error = %v unavailable=%v", err, IsUnavailable(err))
	}
	if len(got) != 1 || jsonv.String(got[0]["a"]) != "3" {
		t.Fatalf("events before break = %#v", got)
	}

	hook.Reset()
	if _, err := Models(context.Background(), provider); err != nil {
		t.Fatalf("Models GET path failed: %v", err)
	}
	req := requests()[len(requests())-1]
	if req.Method != "GET" || req.Path != "/models" || len(req.Raw) != 0 {
		t.Fatalf("GET request = %s %s body=%q", req.Method, req.Path, req.Raw)
	}
}

func TestEventsCanceledContext(t *testing.T) {
	setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	events, errs := Events(ctx, &Provider{Name: "test", URL: "http://127.0.0.1:1", API: "chat"}, "/chat/completions", map[string]any{"model": "m"})
	for range events {
	}
	if err := <-errs; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled error = %v", err)
	}
}
