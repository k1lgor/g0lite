package providers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"sync"
	"testing"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/llm"
)

func pvSetupConfig(t *testing.T) (home, root string) {
	t.Helper()
	home = t.TempDir()
	root = t.TempDir()
	config.SetDirs(home, root)
	config.ResetState()
	clearUsage()
	t.Cleanup(func() {
		config.ResetState()
		config.SetDirs("", "")
		clearUsage()
	})
	return home, root
}

func pvAssertJSONEqual(t *testing.T, got any, want string) {
	t.Helper()
	encoded, err := jsonv.Marshal(got)
	if err != nil {
		t.Fatalf("marshal got: %v", err)
	}
	var g, w any
	if err := jsonv.Decode(encoded, &g); err != nil {
		t.Fatalf("decode got %s: %v", encoded, err)
	}
	if err := jsonv.Decode([]byte(want), &w); err != nil {
		t.Fatalf("decode want: %v", err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Fatalf("JSON mismatch\ngot:  %s\nwant: %s", encoded, want)
	}
}

type pvRecorded struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

type pvRecorder struct {
	mu    sync.Mutex
	items []pvRecorded
}

func (r *pvRecorder) record(req *http.Request) []byte {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	r.items = append(r.items, pvRecorded{
		Method: req.Method,
		Path:   req.URL.RequestURI(),
		Header: req.Header.Clone(),
		Body:   body,
	})
	r.mu.Unlock()
	return body
}

func (r *pvRecorder) all() []pvRecorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]pvRecorded, len(r.items))
	copy(out, r.items)
	return out
}

func pvJSONBody(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := jsonv.Decode(body, &out); err != nil {
		t.Fatalf("request body is not JSON: %v\n%s", err, body)
	}
	return out
}

func pvSSE(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range events {
		_, _ = io.WriteString(w, "data: "+event+"\n\n")
	}
}

func TestPresetsAndRegistration(t *testing.T) {
	Register()
	Register()
	RegisterAnthropic()
	RegisterBedrock()
	RegisterCodex()
	RegisterGemini()

	pvAssertJSONEqual(t, llm.Presets["anthropic"], `{
		"title": "Anthropic API",
		"description": "Claude models, pay-as-you-go API",
		"url": "https://api.anthropic.com/v1",
		"api": "anthropic",
		"headers": {"anthropic-version": "2026-10-21"},
		"reasoning": {"field": "output_config/effort", "levels": ["low", "medium", "high", "xhigh", "max"]}
	}`)
	pvAssertJSONEqual(t, llm.Presets["bedrock"], `{
		"title": "Amazon Bedrock",
		"description": "Set the AWS region in the URL, then enter a Bedrock API key",
		"url": "https://bedrock-runtime.eu-north-1.amazonaws.com/openai/v1",
		"ask": ["url"]
	}`)
	pvAssertJSONEqual(t, llm.Presets["gemini"], `{
		"title": "Google Gemini",
		"description": "Gemini models, Google AI Studio API",
		"url": "https://generativelanguage.googleapis.com/v1beta",
		"api": "gemini",
		"reasoning": {"field": "generationConfig/thinkingConfig/thinkingLevel", "levels": ["minimal", "low", "medium", "high"]}
	}`)
	pvAssertJSONEqual(t, llm.Presets["codex"], `{
		"title": "OpenAI Codex",
		"description": "ChatGPT Plus/Pro subscription",
		"url": "https://chatgpt.com/backend-api/codex",
		"api": "codex",
		"key": "",
		"reasoning": {"field": "reasoning/effort"}
	}`)
	for _, api := range []string{"anthropic", "gemini", "codex"} {
		if llm.APIs[api] == nil {
			t.Fatalf("llm.APIs[%q] not registered", api)
		}
	}
	if llm.APIs["bedrock"] != nil {
		t.Fatal("bedrock must use the built-in chat API")
	}
}

func TestGeminiAuthHook(t *testing.T) {
	Register()
	pvSetupConfig(t)
	t.Setenv("GEMINI_API_KEY", "g-key")
	gem := &llm.Provider{Name: "gem", URL: "http://example", API: "gemini", Key: "$GEMINI_API_KEY"}
	headers := llm.Auth(gem)
	if len(headers) != 1 || headers["x-goog-api-key"] != "g-key" {
		t.Fatalf("gemini auth = %#v", headers)
	}
	chat := &llm.Provider{Name: "other", URL: "http://example", API: "chat", Key: "secret"}
	headers = llm.Auth(chat)
	if len(headers) != 1 || headers["Authorization"] != "Bearer secret" {
		t.Fatalf("chat auth = %#v", headers)
	}
	if headers := llm.Auth(&llm.Provider{Name: "nokey", URL: "http://example", API: "chat"}); len(headers) != 0 {
		t.Fatalf("keyless auth = %#v", headers)
	}
}

func TestBedrockModelsHook(t *testing.T) {
	Register()
	pvSetupConfig(t)
	found, err := llm.Models(context.Background(), &llm.Provider{Name: "bedrock", URL: "http://127.0.0.1:1", API: "chat"})
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	want := []string{"openai.gpt-oss-120b-1:0", "openai.gpt-oss-20b-1:0"}
	if !reflect.DeepEqual(found, want) {
		t.Fatalf("bedrock models = %#v, want %#v", found, want)
	}
}

func TestThoughtAndGiven(t *testing.T) {
	reply := thought(llm.Message{"role": "assistant"}, "  \n ")
	if _, ok := reply["_extras"]; ok {
		t.Fatal("blank thinking must not be kept")
	}
	reply = thought(llm.Message{"role": "assistant"}, "  reason  ")
	extras := reply["_extras"].(map[string]any)
	if extras["llm.reasoning"] != "reason" {
		t.Fatalf("reasoning = %#v", extras)
	}
	if got := given(""); len(got) != 0 {
		t.Fatalf("given empty = %#v", got)
	}
	if got := given(`{"a":1}`); !reflect.DeepEqual(got, map[string]any{"a": json.Number("1")}) {
		t.Fatalf("given object = %#v", got)
	}
	if got := given(`[1]`); len(got) != 0 {
		t.Fatalf("given array = %#v", got)
	}
	if got := given(`not json`); len(got) != 0 {
		t.Fatalf("given invalid = %#v", got)
	}
}
