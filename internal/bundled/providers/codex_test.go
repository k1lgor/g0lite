package providers

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/llm"
)

func pvMakeJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := jsonv.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	body := base64.RawURLEncoding.EncodeToString(payload)
	return header + "." + body + ".sig"
}

func pvTestClaims(exp int64) map[string]any {
	return map[string]any{
		"exp": exp,
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct-1",
		},
	}
}

func pvSetupTokens(t *testing.T, access, refresh string) (home, root, local string) {
	t.Helper()
	home, root = pvSetupConfig(t)
	local = t.TempDir()
	config.SetLocal(local)
	if access != "" || refresh != "" {
		var lines []string
		if access != "" {
			lines = append(lines, codexAccess+"="+access)
		}
		if refresh != "" {
			lines = append(lines, codexRefresh+"="+refresh)
		}
		if err := os.WriteFile(filepath.Join(local, ".env"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(codexAccess, "")
	t.Setenv(codexRefresh, "")
	return home, root, local
}

func TestCodexSignAndModels(t *testing.T) {
	Register()
	access := pvMakeJWT(t, pvTestClaims(time.Now().Add(time.Hour).Unix()))
	pvSetupTokens(t, access, "refresh-1")

	rec := &pvRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if r.URL.Path != "/models" || r.URL.RawQuery != "client_version=1.0.0" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+access {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("chatgpt-account-id"); got != "acct-1" {
			t.Errorf("chatgpt-account-id = %q", got)
		}
		if got := r.Header.Get("session-id"); got != "g0lite" {
			t.Errorf("session-id = %q", got)
		}
		_, _ = io.WriteString(w, `{"models":[{"slug":"gpt-b"},{"slug":"gpt-a"}]}`)
	}))
	defer server.Close()

	provider := &llm.Provider{Name: "codex", URL: server.URL, API: "codex", Key: ""}
	found, err := llm.Models(context.Background(), provider)
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if strings.Join(found, ",") != "gpt-a,gpt-b" {
		t.Fatalf("models = %#v", found)
	}
	if provider.Headers["Authorization"] != "Bearer "+access ||
		provider.Headers["chatgpt-account-id"] != "acct-1" ||
		provider.Headers["session-id"] != "g0lite" {
		t.Fatalf("provider headers = %#v", provider.Headers)
	}
	if len(rec.all()) != 1 {
		t.Fatalf("requests = %d", len(rec.all()))
	}
}

func TestCodexRefresh(t *testing.T) {
	Register()
	expired := pvMakeJWT(t, pvTestClaims(time.Now().Add(-time.Minute).Unix()))
	fresh := pvMakeJWT(t, pvTestClaims(time.Now().Add(time.Hour).Unix()))
	home, root, local := pvSetupTokens(t, expired, "old-refresh")
	_ = home
	_ = root
	_ = local

	rec := &pvRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := rec.record(r)
		switch r.URL.Path {
		case "/oauth/token":
			values, err := url.ParseQuery(string(body))
			if err != nil {
				t.Errorf("form body: %v", err)
			}
			if values.Get("client_id") != codexClient || values.Get("grant_type") != "refresh_token" || values.Get("refresh_token") != "old-refresh" {
				t.Errorf("token form = %#v", values)
			}
			_, _ = io.WriteString(w, `{"refresh_token":"new-refresh","access_token":"`+fresh+`"}`)
		case "/models":
			if got := r.Header.Get("Authorization"); got != "Bearer "+fresh {
				t.Errorf("Authorization = %q", got)
			}
			_, _ = io.WriteString(w, `{"models":[{"slug":"gpt-a"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	oldAuth := codexAuth
	codexAuth = server.URL
	t.Cleanup(func() { codexAuth = oldAuth })

	provider := &llm.Provider{Name: "codex", URL: server.URL, API: "codex", Key: ""}
	found, err := llm.Models(context.Background(), provider)
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if len(found) != 1 || found[0] != "gpt-a" {
		t.Fatalf("models = %#v", found)
	}
	reqs := rec.all()
	if len(reqs) != 2 || reqs[0].Path != "/oauth/token" || reqs[1].Path != "/models?client_version=1.0.0" {
		t.Fatalf("requests = %#v", reqs)
	}
	env, err := config.Env()
	if err != nil {
		t.Fatal(err)
	}
	if env[codexAccess] != fresh || env[codexRefresh] != "new-refresh" {
		t.Fatalf("saved env = %#v", env)
	}
	if os.Getenv(codexAccess) != fresh || os.Getenv(codexRefresh) != "new-refresh" {
		t.Fatalf("process env = %q %q", os.Getenv(codexAccess), os.Getenv(codexRefresh))
	}
}

func TestCodexSignErrors(t *testing.T) {
	Register()
	t.Run("missing access", func(t *testing.T) {
		pvSetupTokens(t, "", "refresh-1")
		provider := &llm.Provider{Name: "codex", URL: "http://127.0.0.1:1", API: "codex"}
		_, err := llm.Models(context.Background(), provider)
		if err == nil || err.Error() != codexSignInMessage {
			t.Fatalf("error = %v", err)
		}
		if llm.IsUnavailable(err) {
			t.Fatal("sign-in error must not be unavailable")
		}
	})
	t.Run("refresh refused", func(t *testing.T) {
		expired := pvMakeJWT(t, pvTestClaims(time.Now().Add(-time.Minute).Unix()))
		pvSetupTokens(t, expired, "old-refresh")
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
		}))
		defer server.Close()
		oldAuth := codexAuth
		codexAuth = server.URL
		t.Cleanup(func() { codexAuth = oldAuth })
		provider := &llm.Provider{Name: "codex", URL: "http://127.0.0.1:1", API: "codex"}
		_, err := llm.Models(context.Background(), provider)
		if err == nil || err.Error() != codexSignInMessage {
			t.Fatalf("error = %v", err)
		}
	})
}

func TestCodexResponses(t *testing.T) {
	Register()
	access := pvMakeJWT(t, pvTestClaims(time.Now().Add(time.Hour).Unix()))
	pvSetupTokens(t, access, "refresh-1")
	var calling atomic.Int32
	hook.After("extensions.llm.calling", 0, func(c *hook.Call) { calling.Add(1) })

	rec := &pvRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if r.URL.Path != "/responses" {
			http.NotFound(w, r)
			return
		}
		pvSSE(w,
			`{"type":"response.output_text.delta","delta":"\n Hello"}`,
			`{"type":"response.output_text.delta","delta":" world"}`,
			`{"type":"response.output_item.added","item":{"type":"function_call"}}`,
			`{"type":"response.output_item.done","item":{"type":"reasoning","summary":[{"type":"summary_text","text":"Why"}],"encrypted_content":"enc"}}`,
			`{"type":"response.output_item.done","item":{"type":"function_call","call_id":"call_x","name":"bash","arguments":"{\"command\":\"ls\"}"}}`,
			`{"type":"response.completed","response":{"usage":{"input_tokens":10,"output_tokens":4,"total_tokens":14,"input_tokens_details":{"cached_tokens":3}}}}`,
		)
	}))
	defer server.Close()

	provider := &llm.Provider{Name: "codex", URL: server.URL, API: "codex", Key: ""}
	messages := []llm.Message{
		{"role": "system", "content": "sys"},
		{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "hi"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AA"}},
		}},
		{
			"role":    "assistant",
			"content": "prev",
			"_extras": map[string]any{
				codexKEPT: []any{map[string]any{"type": "reasoning", "encrypted_content": "old"}},
			},
			"tool_calls": []map[string]any{
				{"id": "t1", "type": "function", "function": map[string]any{"name": "bash", "arguments": `{"command":"pwd"}`}},
			},
		},
		{"role": "tool", "tool_call_id": "t1", "content": "ok"},
	}
	tools := []map[string]any{{
		"type": "function",
		"function": map[string]any{
			"name":        "bash",
			"description": "run",
			"parameters":  map[string]any{"type": "object"},
		},
	}}
	var pieces []string
	reply, err := llm.APIs["codex"](context.Background(), provider, "gpt-5", messages, func(text string) {
		pieces = append(pieces, text)
	}, tools)
	if err != nil {
		t.Fatalf("codex API: %v", err)
	}
	if calling.Load() != 1 {
		t.Fatalf("calling calls = %d, want 1", calling.Load())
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
	if callsOut[0]["id"] != "call_x" || callsOut[0]["type"] != "function" {
		t.Fatalf("tool call = %#v", callsOut[0])
	}
	fn := callsOut[0]["function"].(map[string]any)
	if fn["name"] != "bash" || fn["arguments"] != `{"command":"ls"}` {
		t.Fatalf("function = %#v", fn)
	}
	extras := reply["_extras"].(map[string]any)
	if extras["llm.reasoning"] != "Why" {
		t.Fatalf("reasoning = %#v", extras["llm.reasoning"])
	}
	pvAssertJSONEqual(t, extras[codexKEPT], `[{"type":"reasoning","summary":[{"type":"summary_text","text":"Why"}],"encrypted_content":"enc"}]`)
	if got := jsonv.String(llm.Usage["prompt_tokens"]); got != "10" {
		t.Fatalf("prompt_tokens = %#v", llm.Usage["prompt_tokens"])
	}
	if got := jsonv.String(llm.Usage["completion_tokens"]); got != "4" {
		t.Fatalf("completion_tokens = %#v", llm.Usage["completion_tokens"])
	}
	if got := jsonv.String(llm.Usage["total_tokens"]); got != "14" {
		t.Fatalf("total_tokens = %#v", llm.Usage["total_tokens"])
	}
	pvAssertJSONEqual(t, llm.Usage["prompt_tokens_details"], `{"cached_tokens":3}`)

	reqs := rec.all()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d", len(reqs))
	}
	if reqs[0].Header.Get("Authorization") != "Bearer "+access {
		t.Fatalf("Authorization = %q", reqs[0].Header.Get("Authorization"))
	}
	pvAssertJSONEqual(t, pvJSONBody(t, reqs[0].Body), `{
		"model": "gpt-5",
		"stream": true,
		"store": false,
		"include": ["reasoning.encrypted_content"],
		"reasoning": {"summary": "auto"},
		"input": [
			{"role": "developer", "content": "sys"},
			{"role": "user", "content": [
				{"type": "input_text", "text": "hi"},
				{"type": "input_image", "image_url": "data:image/png;base64,AA"}
			]},
			{"type": "reasoning", "encrypted_content": "old"},
			{"role": "assistant", "content": [{"type": "output_text", "text": "prev"}]},
			{"type": "function_call", "call_id": "t1", "name": "bash", "arguments": "{\"command\":\"pwd\"}"},
			{"type": "function_call_output", "call_id": "t1", "output": "ok"}
		],
		"tools": [{"type": "function", "strict": false, "name": "bash", "description": "run", "parameters": {"type": "object"}}]
	}`)
}

func TestCodexProviderBodyMergedLast(t *testing.T) {
	Register()
	access := pvMakeJWT(t, pvTestClaims(time.Now().Add(time.Hour).Unix()))
	pvSetupTokens(t, access, "refresh-1")
	rec := &pvRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		pvSSE(w, `{"type":"response.output_text.delta","delta":"\nok"}`)
	}))
	defer server.Close()
	provider := &llm.Provider{
		Name: "codex",
		URL:  server.URL,
		API:  "codex",
		Key:  "",
		Body: map[string]any{
			"instructions": "be brief",
			"reasoning":    map[string]any{"effort": "high"},
			"store":        true,
			"include":      []any{"custom"},
			"temperature":  0.5,
		},
	}
	reply, err := llm.APIs["codex"](context.Background(), provider, "gpt-6", []llm.Message{
		{"role": "system", "content": "sys"},
		{"role": "user", "content": "hi"},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if reply["content"] != "ok" {
		t.Fatalf("reply = %#v", reply)
	}
	if _, has := reply["_extras"]; has {
		t.Fatalf("reply has extras: %#v", reply["_extras"])
	}
	pvAssertJSONEqual(t, pvJSONBody(t, rec.all()[0].Body), `{
		"model": "gpt-6",
		"stream": true,
		"store": true,
		"include": ["custom"],
		"instructions": "be brief",
		"reasoning": {"summary": "auto", "effort": "high"},
		"temperature": 0.5,
		"input": [{"role": "user", "content": [{"type": "input_text", "text": "hi"}]}]
	}`)
}

func TestCodexErrors(t *testing.T) {
	Register()
	access := pvMakeJWT(t, pvTestClaims(time.Now().Add(time.Hour).Unix()))
	pvSetupTokens(t, access, "refresh-1")
	cases := []struct {
		name    string
		event   string
		want    string
		unavail bool
	}{
		{"error busy", `{"type":"error","error":{"type":"server_error","message":"Busy"}}`, "codex: Busy", true},
		{"error plain", `{"type":"error","error":{"type":"invalid_request_error","message":"Bad"}}`, "codex: Bad", false},
		{"failed busy", `{"type":"response.failed","response":{"error":{"code":"service_unavailable_error","message":"Down"}}}`, "codex: Down", true},
		{"failed plain", `{"type":"response.failed","response":{"error":{"type":"rate_limit_exceeded","message":"Wait"}}}`, "codex: Wait", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				pvSSE(w, tc.event)
			}))
			defer server.Close()
			provider := &llm.Provider{Name: "codex", URL: server.URL, API: "codex", Key: ""}
			_, err := llm.APIs["codex"](context.Background(), provider, "gpt-5", []llm.Message{{"role": "user", "content": "hi"}}, nil, nil)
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

func TestCodexLogin(t *testing.T) {
	Register()
	pvSetupConfig(t)
	local := t.TempDir()
	config.SetLocal(local)
	t.Setenv(codexAccess, "")
	t.Setenv(codexRefresh, "")

	var tokenCalls atomic.Int32
	rec := &pvRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := rec.record(r)
		switch r.URL.Path {
		case "/api/accounts/deviceauth/usercode":
			payload := pvJSONBody(t, body)
			if payload["client_id"] != codexClient {
				t.Errorf("usercode client_id = %#v", payload["client_id"])
			}
			_, _ = io.WriteString(w, `{"device_auth_id":"dev-1","user_code":"CODE-123","interval":0}`)
		case "/api/accounts/deviceauth/token":
			if tokenCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			payload := pvJSONBody(t, body)
			if payload["device_auth_id"] != "dev-1" || payload["user_code"] != "CODE-123" {
				t.Errorf("token payload = %#v", payload)
			}
			_, _ = io.WriteString(w, `{"authorization_code":"auth-1","code_verifier":"ver-1"}`)
		case "/oauth/token":
			values, err := url.ParseQuery(string(body))
			if err != nil {
				t.Errorf("form body: %v", err)
			}
			want := map[string]string{
				"client_id":     codexClient,
				"grant_type":    "authorization_code",
				"redirect_uri":  "http://" + r.Host + "/deviceauth/callback",
				"code":          "auth-1",
				"code_verifier": "ver-1",
			}
			for key, value := range want {
				if values.Get(key) != value {
					t.Errorf("form %s = %q, want %q", key, values.Get(key), value)
				}
			}
			_, _ = io.WriteString(w, `{"refresh_token":"refresh-new","access_token":"access-new"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	oldAuth := codexAuth
	codexAuth = server.URL
	t.Cleanup(func() { codexAuth = oldAuth })

	var shownURL, shownCode string
	ok, err := Login(context.Background(), func(address, code string) bool {
		shownURL, shownCode = address, code
		return true
	})
	if err != nil || !ok {
		t.Fatalf("Login = %v, %v", ok, err)
	}
	if shownURL != server.URL+"/codex/device" || shownCode != "CODE-123" {
		t.Fatalf("shown = %q %q", shownURL, shownCode)
	}
	if tokenCalls.Load() != 2 {
		t.Fatalf("token calls = %d, want 2", tokenCalls.Load())
	}
	env, err := config.Env()
	if err != nil {
		t.Fatal(err)
	}
	if env[codexRefresh] != "refresh-new" || env[codexAccess] != "access-new" {
		t.Fatalf("saved env = %#v", env)
	}
	if os.Getenv(codexRefresh) != "refresh-new" || os.Getenv(codexAccess) != "access-new" {
		t.Fatalf("process env = %q %q", os.Getenv(codexRefresh), os.Getenv(codexAccess))
	}
	tokenCount := tokenCalls.Load()
	_ = tokenCount

	// Returning false from show leaves the sign-in as not done and polls nothing.
	var deviceCalls atomic.Int32
	quiet := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/accounts/deviceauth/usercode":
			deviceCalls.Add(1)
			_, _ = io.WriteString(w, `{"device_auth_id":"dev-1","user_code":"CODE-123","interval":10}`)
		default:
			t.Errorf("unexpected request after show declined: %s", r.URL.Path)
		}
	}))
	defer quiet.Close()
	codexAuth = quiet.URL
	ok, err = Login(context.Background(), func(address, code string) bool { return false })
	if err != nil || ok {
		t.Fatalf("declined Login = %v, %v", ok, err)
	}
	if deviceCalls.Load() != 1 {
		t.Fatalf("device calls = %d", deviceCalls.Load())
	}
}

func TestCodexLoginCancellation(t *testing.T) {
	Register()
	pvSetupConfig(t)
	t.Setenv(codexAccess, "")
	t.Setenv(codexRefresh, "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/accounts/deviceauth/usercode":
			_, _ = io.WriteString(w, `{"device_auth_id":"dev-1","user_code":"CODE-123","interval":10}`)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer server.Close()
	oldAuth := codexAuth
	codexAuth = server.URL
	t.Cleanup(func() { codexAuth = oldAuth })
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	ok, err := Login(ctx, func(address, code string) bool { return true })
	if ok || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled Login = %v, %v", ok, err)
	}
}

func TestNeedsLoginAndChooseProviderHook(t *testing.T) {
	Register()
	t.Run("needs login", func(t *testing.T) {
		pvSetupTokens(t, "", "")
		if !NeedsLogin("codex") {
			t.Fatal("codex without tokens should need login")
		}
		if NeedsLogin("anthropic") {
			t.Fatal("anthropic must not need codex login")
		}
		if NeedsLogin("missing") {
			t.Fatal("unknown provider must not need login")
		}
	})
	t.Run("signed in", func(t *testing.T) {
		pvSetupTokens(t, "access", "refresh")
		if NeedsLogin("codex") {
			t.Fatal("codex with refresh token should not need login")
		}
	})
	t.Run("choose provider hook leaves others alone", func(t *testing.T) {
		pvSetupConfig(t)
		res, err := hook.Do("extensions.model.choose_provider", nil, func(c *hook.Call) error {
			c.SetResult("anthropic")
			return nil
		})
		if err != nil || res != "anthropic" {
			t.Fatalf("choose_provider = %#v, %v", res, err)
		}
		res, err = hook.Do("extensions.model.choose_provider", nil, func(c *hook.Call) error {
			c.SetResult(nil)
			return nil
		})
		if err != nil || res != nil {
			t.Fatalf("choose_provider nil = %#v, %v", res, err)
		}
	})
}

var _ = inputbox.Asking
