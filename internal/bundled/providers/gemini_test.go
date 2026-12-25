package providers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/llm"
)

func TestGeminiModelsAndStream(t *testing.T) {
	Register()
	pvSetupConfig(t)
	t.Setenv("GEMINI_API_KEY", "g-key")

	rec := &pvRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		switch {
		case r.URL.Path == "/models":
			if r.URL.RawQuery != "pageSize=1000" {
				t.Errorf("models query = %q", r.URL.RawQuery)
			}
			if got := r.Header.Get("x-goog-api-key"); got != "g-key" {
				t.Errorf("x-goog-api-key = %q", got)
			}
			if got := r.Header.Get("Authorization"); got != "" {
				t.Errorf("Authorization must not be sent, got %q", got)
			}
			_, _ = io.WriteString(w, `{"models":[
				{"name":"models/gemini-b","supportedGenerationMethods":["generateContent"]},
				{"name":"models/embedding-1","supportedGenerationMethods":["embedContent"]},
				{"name":"models/gemini-a","supportedGenerationMethods":["generateContent","countTokens"]}
			]}`)
		case r.URL.Path == "/models/gemini-a:streamGenerateContent":
			if r.URL.RawQuery != "alt=sse" {
				t.Errorf("stream query = %q", r.URL.RawQuery)
			}
			pvSSE(w,
				`{"usageMetadata":{"promptTokenCount":5,"totalTokenCount":12,"cachedContentTokenCount":1}}`,
				`{"candidates":[{"content":{"parts":[{"text":"Think","thought":true}]}}]}`,
				`{"candidates":[{"content":{"parts":[{"text":"\n Hi"},{"text":"!"}]}}]}`,
				`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"bash","args":{"command":"ls"}},"thoughtSignature":"sig"}]}}]}`,
				`{"candidates":[{"content":{"parts":[{"functionCall":{"id":"given","name":"echo","args":{}}}]}}]}`,
				`{"usageMetadata":{"promptTokenCount":5,"totalTokenCount":12,"cachedContentTokenCount":1}}`,
			)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	provider := &llm.Provider{
		Name: "test",
		URL:  server.URL,
		Key:  "$GEMINI_API_KEY",
		API:  "gemini",
		Body: map[string]any{"generationConfig": map[string]any{"temperature": 0.2}},
	}

	found, err := llm.Models(context.Background(), provider)
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if strings.Join(found, ",") != "gemini-a,gemini-b" {
		t.Fatalf("models = %#v", found)
	}

	messages := []llm.Message{
		{"role": "system", "content": "sys"},
		{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "look"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/jpeg;base64,BBBB"}},
		}},
		{
			"role":    "assistant",
			"content": "calling",
			"tool_calls": []map[string]any{
				{"id": "t1", "type": "function", "function": map[string]any{"name": "bash", "arguments": `{"command":"pwd"}`}},
			},
			"_extras": map[string]any{
				geminiKEPT: []any{
					map[string]any{
						"functionCall":     map[string]any{"name": "bash", "id": "t1", "args": map[string]any{"command": "pwd"}},
						"thoughtSignature": "old",
					},
				},
			},
		},
		{"role": "tool", "tool_call_id": "t1", "content": "ok"},
		{"role": "user", "content": "more"},
	}
	tools := []map[string]any{{
		"type": "function",
		"function": map[string]any{
			"name":        "bash",
			"description": "run a command",
			"parameters":  map[string]any{"type": "object"},
		},
	}}
	var pieces []string
	reply, err := llm.APIs["gemini"](context.Background(), provider, "gemini-a", messages, func(text string) {
		pieces = append(pieces, text)
	}, tools)
	if err != nil {
		t.Fatalf("gemini API: %v", err)
	}
	if reply["role"] != "assistant" || reply["content"] != "Hi!" {
		t.Fatalf("reply = %#v", reply)
	}
	if strings.Join(pieces, "|") != "Hi|!" {
		t.Fatalf("pieces = %#v", pieces)
	}
	callsOut, ok := reply["tool_calls"].([]map[string]any)
	if !ok || len(callsOut) != 2 {
		t.Fatalf("tool_calls = %#v", reply["tool_calls"])
	}
	if callsOut[0]["id"] != "call_1" || callsOut[1]["id"] != "given" {
		t.Fatalf("tool ids = %#v", callsOut)
	}
	fn0 := callsOut[0]["function"].(map[string]any)
	fn1 := callsOut[1]["function"].(map[string]any)
	if fn0["name"] != "bash" || fn0["arguments"] != `{"command":"ls"}` {
		t.Fatalf("function 0 = %#v", fn0)
	}
	if fn1["name"] != "echo" || fn1["arguments"] != `{}` {
		t.Fatalf("function 1 = %#v", fn1)
	}
	extras := reply["_extras"].(map[string]any)
	if extras["llm.reasoning"] != "Think" {
		t.Fatalf("reasoning = %#v", extras["llm.reasoning"])
	}
	pvAssertJSONEqual(t, extras[geminiKEPT], `[
		{"text":"\n Hi!"},
		{"functionCall":{"name":"bash","args":{"command":"ls"}},"thoughtSignature":"sig"},
		{"functionCall":{"id":"given","name":"echo","args":{}}}
	]`)
	if got := jsonv.String(llm.Usage["prompt_tokens"]); got != "5" {
		t.Fatalf("prompt_tokens = %#v", llm.Usage["prompt_tokens"])
	}
	if got := jsonv.String(llm.Usage["completion_tokens"]); got != "7" {
		t.Fatalf("completion_tokens = %#v", llm.Usage["completion_tokens"])
	}
	if got := jsonv.String(llm.Usage["total_tokens"]); got != "12" {
		t.Fatalf("total_tokens = %#v", llm.Usage["total_tokens"])
	}
	pvAssertJSONEqual(t, llm.Usage["prompt_tokens_details"], `{"cached_tokens":1}`)

	reqs := rec.all()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d", len(reqs))
	}
	body := pvJSONBody(t, reqs[1].Body)
	pvAssertJSONEqual(t, body, `{
		"contents": [
			{"role":"user","parts":[
				{"text":"look"},
				{"inlineData":{"mimeType":"image/jpeg","data":"BBBB"}}
			]},
			{"role":"model","parts":[
				{"functionCall":{"name":"bash","id":"t1","args":{"command":"pwd"}},"thoughtSignature":"old"}
			]},
			{"role":"user","parts":[
				{"functionResponse":{"name":"bash","id":"t1","response":{"output":"ok"}}},
				{"text":"more"}
			]}
		],
		"systemInstruction": {"parts":[{"text":"sys"}]},
		"tools": [{"functionDeclarations":[
			{"name":"bash","description":"run a command","parametersJsonSchema":{"type":"object"}}
		]}],
		"generationConfig": {"temperature":0.2}
	}`)
}

func TestGeminiErrors(t *testing.T) {
	Register()
	pvSetupConfig(t)

	cases := []struct {
		name    string
		event   string
		want    string
		unavail bool
	}{
		{"blocked", `{"promptFeedback":{"blockReason":"SAFETY"}}`, "test turned the request down: SAFETY", false},
		{"unavailable", `{"error":{"code":503,"message":"Overloaded"}}`, "test: Overloaded", true},
		{"plain", `{"error":{"code":400,"message":"Bad"}}`, "test: Bad", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				pvSSE(w, tc.event)
			}))
			defer server.Close()
			provider := &llm.Provider{Name: "test", URL: server.URL, API: "gemini"}
			_, err := llm.APIs["gemini"](context.Background(), provider, "gemini-x", []llm.Message{{"role": "user", "content": "hi"}}, nil, nil)
			if err == nil {
				t.Fatal("expected an error")
			}
			if err.Error() != tc.want {
				t.Fatalf("error = %q, want %q", err.Error(), tc.want)
			}
			if got := llm.IsUnavailable(err); got != tc.unavail {
				t.Fatalf("unavailable = %v, want %v", got, tc.unavail)
			}
		})
	}
}

func TestGeminiInvalidToolArguments(t *testing.T) {
	Register()
	pvSetupConfig(t)
	provider := &llm.Provider{Name: "test", URL: "http://127.0.0.1:1", API: "gemini"}
	_, err := geminiContents([]llm.Message{
		{"role": "assistant", "tool_calls": []map[string]any{
			{"id": "t1", "function": map[string]any{"name": "bash", "arguments": "not json"}},
		}},
	})
	if err == nil {
		t.Fatal("expected invalid arguments error")
	}
	_ = provider
}
