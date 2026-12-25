package providers

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/llm"
)

func TestAnthropicModelsAndStream(t *testing.T) {
	Register()
	pvSetupConfig(t)

	var limitRequests atomic.Int32
	var calling atomic.Int32
	hook.After("extensions.llm.calling", 0, func(c *hook.Call) { calling.Add(1) })

	rec := &pvRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		switch r.URL.Path {
		case "/models":
			if r.URL.RawQuery != "limit=1000" {
				t.Errorf("models query = %q", r.URL.RawQuery)
			}
			if got := r.Header.Get("Authorization"); got != "Bearer a-key" {
				t.Errorf("Authorization = %q", got)
			}
			if got := r.Header.Get("anthropic-version"); got != "2026-10-21" {
				t.Errorf("anthropic-version = %q", got)
			}
			if got := r.Header.Get("User-Agent"); got != "g0lite" {
				t.Errorf("User-Agent = %q", got)
			}
			_, _ = io.WriteString(w, `{"data":[{"id":"claude-z"},{"id":"claude-a"}]}`)
		case "/models/claude-a":
			limitRequests.Add(1)
			_, _ = io.WriteString(w, `{"max_tokens":1234}`)
		case "/messages":
			pvSSE(w,
				`{"type":"message_start","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":2,"cache_creation_input_tokens":3}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Let me "}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"think"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
				`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"\n\n  Hello"}}`,
				`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":" world"}}`,
				`{"type":"content_block_stop","index":1}`,
				`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"bash","input":{}}}`,
				`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"command\":"}}`,
				`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"ls\"}"}}`,
				`{"type":"content_block_stop","index":2}`,
				`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}}`,
				`{"type":"message_stop"}`,
			)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	provider := &llm.Provider{
		Name:    "test",
		URL:     server.URL,
		Key:     "a-key",
		API:     "anthropic",
		Headers: map[string]string{"anthropic-version": "2026-10-21"},
		Body:    map[string]any{"top_k": 5},
	}

	found, err := llm.Models(context.Background(), provider)
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if strings.Join(found, ",") != "claude-a,claude-z" {
		t.Fatalf("models = %#v", found)
	}

	var pieces []string
	messages := []llm.Message{
		{"role": "system", "content": "sys1"},
		{"role": "system", "content": "sys2"},
		{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "hi"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAAA"}},
		}},
		{"role": "assistant", "content": "previous", "tool_calls": []map[string]any{
			{"id": "call_1", "type": "function", "function": map[string]any{"name": "bash", "arguments": `{"cmd":"pwd"}`}},
		}},
		{"role": "tool", "tool_call_id": "call_1", "content": "res"},
		{"role": "user", "content": "next"},
		{"role": "assistant", "content": "thought", "_extras": map[string]any{
			anthropicKEPT: []any{
				map[string]any{"type": "thinking", "thinking": "old", "signature": "s"},
				map[string]any{"type": "text", "text": "shown"},
			},
		}},
	}
	tools := []map[string]any{{
		"type": "function",
		"function": map[string]any{
			"name":        "bash",
			"description": "run a command",
			"parameters":  map[string]any{"type": "object"},
		},
	}}
	reply, err := llm.APIs["anthropic"](context.Background(), provider, "claude-a", messages, func(text string) {
		pieces = append(pieces, text)
	}, tools)
	if err != nil {
		t.Fatalf("anthropic API: %v", err)
	}

	if calling.Load() != 2 {
		t.Fatalf("calling calls = %d, want 2", calling.Load())
	}
	if reply["role"] != "assistant" || reply["content"] != "Hello world" {
		t.Fatalf("reply = %#v", reply)
	}
	if strings.Join(pieces, "|") != "Hello| world" {
		t.Fatalf("pieces = %#v", pieces)
	}
	callsOut, ok := reply["tool_calls"].([]map[string]any)
	if !ok || len(callsOut) != 1 {
		t.Fatalf("tool_calls = %#v", reply["tool_calls"])
	}
	if callsOut[0]["id"] != "toolu_1" || callsOut[0]["type"] != "function" {
		t.Fatalf("tool call = %#v", callsOut[0])
	}
	fn := callsOut[0]["function"].(map[string]any)
	if fn["name"] != "bash" || fn["arguments"] != `{"command":"ls"}` {
		t.Fatalf("function = %#v", fn)
	}
	extras := reply["_extras"].(map[string]any)
	if extras["llm.reasoning"] != "Let me think" {
		t.Fatalf("reasoning = %#v", extras["llm.reasoning"])
	}
	blocks := mapSlice(extras[anthropicKEPT])
	if len(blocks) != 3 {
		t.Fatalf("kept blocks = %#v", extras[anthropicKEPT])
	}
	if blocks[0]["thinking"] != "Let me think" || blocks[0]["signature"] != "sig" {
		t.Fatalf("thinking block = %#v", blocks[0])
	}
	if blocks[1]["text"] != "\n\n  Hello world" {
		t.Fatalf("text block = %#v", blocks[1])
	}
	pvAssertJSONEqual(t, blocks[2]["input"], `{"command":"ls"}`)

	if got := jsonv.String(llm.Usage["prompt_tokens"]); got != "15" {
		t.Fatalf("prompt_tokens = %#v", llm.Usage["prompt_tokens"])
	}
	if got := jsonv.String(llm.Usage["completion_tokens"]); got != "7" {
		t.Fatalf("completion_tokens = %#v", llm.Usage["completion_tokens"])
	}
	if got := jsonv.String(llm.Usage["total_tokens"]); got != "22" {
		t.Fatalf("total_tokens = %#v", llm.Usage["total_tokens"])
	}
	pvAssertJSONEqual(t, llm.Usage["prompt_tokens_details"], `{"cached_tokens":2}`)

	reqs := rec.all()
	// /models, /models/claude-a, /messages
	if len(reqs) != 3 {
		t.Fatalf("requests = %d", len(reqs))
	}
	if reqs[2].Method != "POST" || reqs[2].Path != "/messages" {
		t.Fatalf("message request = %s %s", reqs[2].Method, reqs[2].Path)
	}
	pvAssertJSONEqual(t, pvJSONBody(t, reqs[2].Body), `{
		"model": "claude-a",
		"max_tokens": 1234,
		"stream": true,
		"system": "sys1\n\nsys2",
		"cache_control": {"type": "ephemeral"},
		"top_k": 5,
		"tools": [{"name":"bash","description":"run a command","input_schema":{"type":"object"}}],
		"messages": [
			{"role":"user","content":[
				{"type":"text","text":"hi"},
				{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}
			]},
			{"role":"assistant","content":[
				{"type":"text","text":"previous"},
				{"type":"tool_use","id":"call_1","name":"bash","input":{"cmd":"pwd"}}
			]},
			{"role":"user","content":[
				{"type":"tool_result","tool_use_id":"call_1","content":[{"type":"text","text":"res"}]},
				{"type":"text","text":"next"}
			]},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"old","signature":"s"},
				{"type":"text","text":"shown"}
			]}
		]
	}`)

	// A second request with the same provider URL and model reuses max_tokens.
	if _, err := llm.APIs["anthropic"](context.Background(), provider, "claude-a", []llm.Message{{"role": "user", "content": "again"}}, nil, nil); err != nil {
		t.Fatalf("second anthropic API: %v", err)
	}
	if got := limitRequests.Load(); got != 1 {
		t.Fatalf("limit lookups = %d, want 1", got)
	}
}

func TestAnthropicThinkingRetry(t *testing.T) {
	Register()
	pvSetupConfig(t)

	var posts atomic.Int32
	rec := &pvRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		switch r.URL.Path {
		case "/models/claude-retry":
			_, _ = io.WriteString(w, `{"max_tokens":100}`)
		case "/messages":
			if posts.Add(1) == 1 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":{"message":"messages.3.content.0: `+"`thinking` block"+` cannot be modified"}}`)
				return
			}
			pvSSE(w,
				`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`,
				`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":1,"output_tokens":1}}`,
			)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	provider := &llm.Provider{Name: "test", URL: server.URL, API: "anthropic"}
	assistant := llm.Message{
		"role":    "assistant",
		"content": "kept?",
		"_extras": map[string]any{
			anthropicKEPT: []any{map[string]any{"type": "thinking", "thinking": "old", "signature": "sig"}},
		},
	}
	messages := []llm.Message{
		{"role": "user", "content": "hi"},
		assistant,
	}
	reply, err := llm.APIs["anthropic"](context.Background(), provider, "claude-retry", messages, nil, nil)
	if err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	if reply["content"] != "ok" {
		t.Fatalf("reply = %#v", reply)
	}
	if posts.Load() != 2 {
		t.Fatalf("posts = %d", posts.Load())
	}
	if _, still := assistant["_extras"].(map[string]any)[anthropicKEPT]; still {
		t.Fatal("kept thinking was not dropped from messages")
	}
	reqs := rec.all()
	first := pvJSONBody(t, reqs[1].Body)
	second := pvJSONBody(t, reqs[2].Body)
	firstMsgs := mapSlice(first["messages"])
	secondMsgs := mapSlice(second["messages"])
	if got := mapSlice(firstMsgs[1]["content"])[0]["type"]; got != "thinking" {
		t.Fatalf("first request content = %#v", firstMsgs[1]["content"])
	}
	if got := mapSlice(secondMsgs[1]["content"])[0]["type"]; got != "text" {
		t.Fatalf("second request content = %#v", secondMsgs[1]["content"])
	}
}

func TestAnthropicErrors(t *testing.T) {
	Register()
	pvSetupConfig(t)

	cases := []struct {
		name    string
		event   string
		want    string
		unavail bool
	}{
		{"overloaded", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, "test: Overloaded", true},
		{"rate limit", `{"type":"error","error":{"type":"rate_limit_error","message":"Slow down"}}`, "test: Slow down", true},
		{"bad request", `{"type":"error","error":{"type":"invalid_request_error","message":"Nope"}}`, "test: Nope", false},
		{"refusal", `{"type":"message_delta","delta":{"stop_reason":"refusal"}}`, "test: the model declined to answer", false},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasPrefix(r.URL.Path, "/models/"):
					_, _ = io.WriteString(w, `{"max_tokens":10}`)
				case r.URL.Path == "/messages":
					pvSSE(w, tc.event)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			provider := &llm.Provider{Name: "test", URL: server.URL, API: "anthropic"}
			model := fmt.Sprintf("claude-err-%d", i)
			_, err := llm.APIs["anthropic"](context.Background(), provider, model, []llm.Message{{"role": "user", "content": "hi"}}, nil, nil)
			if err == nil {
				t.Fatal("expected an error")
			}
			if err.Error() != tc.want {
				t.Fatalf("error = %q, want %q", err.Error(), tc.want)
			}
			if got := llm.IsUnavailable(err); got != tc.unavail {
				t.Fatalf("unavailable = %v, want %v (%v)", got, tc.unavail, err)
			}
		})
	}
}

func TestAnthropicEmptyToolInputAndImageWithoutBase64(t *testing.T) {
	Register()
	pvSetupConfig(t)
	rec := &pvRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		switch {
		case strings.HasPrefix(r.URL.Path, "/models/"):
			_, _ = io.WriteString(w, `{"max_tokens":10}`)
		case r.URL.Path == "/messages":
			pvSSE(w,
				`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tu","name":"noop","input":{}}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"bad json"}}`,
				`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"input_tokens":1,"output_tokens":1}}`,
			)
		}
	}))
	defer server.Close()
	provider := &llm.Provider{Name: "test", URL: server.URL, API: "anthropic"}
	reply, err := llm.APIs["anthropic"](context.Background(), provider, "empty-input", []llm.Message{
		{"role": "user", "content": []any{
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png,raw"}},
			map[string]any{"type": "text", "text": "x"},
		}},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	callsOut := reply["tool_calls"].([]map[string]any)
	fn := callsOut[0]["function"].(map[string]any)
	if fn["arguments"] != "bad json" {
		t.Fatalf("arguments = %#v", fn["arguments"])
	}
	if _, has := reply["_extras"]; has {
		t.Fatalf("reply without thinking has extras: %#v", reply["_extras"])
	}
	body := pvJSONBody(t, rec.all()[1].Body)
	msgs := mapSlice(body["messages"])
	parts := mapSlice(msgs[0]["content"])
	source := asMap(parts[0]["source"])
	if source["media_type"] != "image/png,raw" || source["data"] != "" {
		t.Fatalf("image source = %#v", source)
	}
}
