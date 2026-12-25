package acp

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/llm"
	"github.com/k1lgor/g0lite/internal/sessionipc"
	"github.com/k1lgor/g0lite/internal/tool"
	"github.com/k1lgor/g0lite/internal/version"
)

func TestInitialize(t *testing.T) {
	got := initialize(map[string]any{})
	if got["protocolVersion"] != VERSION {
		t.Fatalf("protocolVersion = %v, want %v", got["protocolVersion"], VERSION)
	}
	caps, ok := got["agentCapabilities"].(map[string]any)
	if !ok {
		t.Fatalf("agentCapabilities = %T", got["agentCapabilities"])
	}
	if caps["loadSession"] != false {
		t.Fatalf("loadSession = %v, want false", caps["loadSession"])
	}
	sessionCaps, ok := caps["sessionCapabilities"].(map[string]any)
	if !ok {
		t.Fatalf("sessionCapabilities = %T", caps["sessionCapabilities"])
	}
	if _, ok := sessionCaps["resume"].(map[string]any); !ok {
		t.Fatalf("resume = %T, want object", sessionCaps["resume"])
	}
	info, _ := got["agentInfo"].(map[string]any)
	if info["name"] != "g0lite" || info["title"] != "g0lite" || info["version"] != version.Version {
		t.Fatalf("agentInfo = %#v", info)
	}
	auth, ok := got["authMethods"].([]any)
	if !ok || len(auth) != 0 {
		t.Fatalf("authMethods = %#v, want empty array", got["authMethods"])
	}
	encoded, err := jsonv.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	text := string(encoded)
	if !strings.Contains(text, `"authMethods":[]`) || !strings.Contains(text, `"resume":{}`) {
		t.Fatalf("encoded initialize = %s", text)
	}
}

func TestModelOptionFor(t *testing.T) {
	empty := modelOptionFor(map[string]any{})
	if empty["id"] != "model" || empty["name"] != "Model" || empty["category"] != "model" || empty["type"] != "select" {
		t.Fatalf("option = %#v", empty)
	}
	if empty["currentValue"] != "" {
		t.Fatalf("currentValue = %v, want empty", empty["currentValue"])
	}
	choices, ok := empty["options"].([]map[string]any)
	if !ok || len(choices) != 0 {
		t.Fatalf("options = %#v, want empty slice", empty["options"])
	}
	encoded, _ := jsonv.Marshal(empty)
	if !strings.Contains(string(encoded), `"options":[]`) {
		t.Fatalf("encoded option = %s", encoded)
	}

	got := modelOptionFor(map[string]any{"provider": "openrouter", "model": "openai/gpt-5"})
	if got["currentValue"] != "openrouter/openai/gpt-5" {
		t.Fatalf("currentValue = %v", got["currentValue"])
	}
	choices, _ = got["options"].([]map[string]any)
	if len(choices) != 1 || choices[0]["value"] != "openrouter/openai/gpt-5" || choices[0]["name"] != "openrouter/openai/gpt-5" {
		t.Fatalf("options = %#v", choices)
	}
}

func TestParseModelValue(t *testing.T) {
	providers := map[string]*llm.Provider{"b": {}, "a": {}}
	name, model, err := parseModelValue("model", "a/org/model", providers)
	if err != nil || name != "a" || model != "org/model" {
		t.Fatalf("parseModelValue valid = %q, %q, %v", name, model, err)
	}
	want := "The model is set as <provider>/<model id>, with one of the providers a, b"
	for _, tc := range []struct {
		configID, value string
	}{
		{"other", "a/x"},
		{"model", "nobody/x"},
		{"model", "a/"},
		{"model", "no-slash"},
	} {
		_, _, err := parseModelValue(tc.configID, tc.value, providers)
		if err == nil || err.Error() != want {
			t.Fatalf("parseModelValue(%q, %q) error = %v, want %q", tc.configID, tc.value, err, want)
		}
	}
}

func TestDispatchUnknownMethod(t *testing.T) {
	result, err := dispatch(context.Background(), map[string]any{"method": "session/nope", "params": map[string]any{}})
	if result != nil {
		t.Fatalf("result = %v, want nil", result)
	}
	var re *rpcError
	if !errors.As(err, &re) {
		t.Fatalf("error = %T %v, want *rpcError", err, err)
	}
	if re.code != -32601 || re.message != "g0lite has no session/nope" {
		t.Fatalf("rpcError = %#v", re)
	}
}

func TestDispatchMissingMethod(t *testing.T) {
	_, err := dispatch(context.Background(), map[string]any{})
	if err == nil || err.Error() != "'method'" {
		t.Fatalf("error = %v, want 'method'", err)
	}
}

func TestDispatchCancelIdle(t *testing.T) {
	result, err := dispatch(context.Background(), map[string]any{"method": "session/cancel", "params": map[string]any{}})
	if err != nil || result != nil {
		t.Fatalf("cancel = %v, %v, want nil, nil", result, err)
	}
}

func TestRouteInitialize(t *testing.T) {
	var mu sync.Mutex
	var lines []string
	out := emitter(func(line []byte) {
		mu.Lock()
		lines = append(lines, string(line))
		mu.Unlock()
	})
	route(context.Background(), sessionipc.Message{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": 1},
	}, out)
	if len(lines) != 1 || !strings.HasSuffix(lines[0], "\n") {
		t.Fatalf("lines = %#v", lines)
	}
	msg, err := jsonv.ParseObject(strings.TrimSpace(lines[0]), "route")
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := jsonv.AsInt(msg["id"]); id != 1 {
		t.Fatalf("id = %v, want 1", msg["id"])
	}
	result, _ := msg["result"].(map[string]any)
	if result == nil || result["protocolVersion"] == nil {
		t.Fatalf("result = %#v", msg["result"])
	}
	if _, hasError := msg["error"]; hasError {
		t.Fatalf("unexpected error: %#v", msg)
	}
}

func TestRouteNoSession(t *testing.T) {
	Reset()
	defer Reset()
	var lines []string
	out := emitter(func(line []byte) { lines = append(lines, string(line)) })
	route(context.Background(), sessionipc.Message{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "session/prompt",
		"params":  map[string]any{"sessionId": "nobody", "prompt": []any{}},
	}, out)
	if len(lines) != 1 {
		t.Fatalf("lines = %#v", lines)
	}
	msg, err := jsonv.ParseObject(strings.TrimSpace(lines[0]), "route")
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := jsonv.AsInt(msg["id"]); id != 2 {
		t.Fatalf("id = %v, want 2", msg["id"])
	}
	rpcErr, _ := msg["error"].(map[string]any)
	if rpcErr == nil {
		t.Fatalf("error = %#v", msg["error"])
	}
	if code, _ := jsonv.AsInt(rpcErr["code"]); code != -32603 {
		t.Fatalf("code = %v, want -32603", rpcErr["code"])
	}
	if rpcErr["message"] != "No session for session/prompt" {
		t.Fatalf("message = %v", rpcErr["message"])
	}
}

func TestRouteInvalidSessionID(t *testing.T) {
	Reset()
	defer Reset()
	var lines []string
	out := emitter(func(line []byte) { lines = append(lines, string(line)) })
	route(context.Background(), sessionipc.Message{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "session/resume",
		"params":  map[string]any{"sessionId": "bad-id!", "cwd": ""},
	}, out)
	if len(lines) != 1 {
		t.Fatalf("lines = %#v", lines)
	}
	msg, err := jsonv.ParseObject(strings.TrimSpace(lines[0]), "route")
	if err != nil {
		t.Fatal(err)
	}
	rpcErr, _ := msg["error"].(map[string]any)
	if rpcErr == nil || rpcErr["message"] != "Invalid session id" {
		t.Fatalf("error = %#v", msg["error"])
	}
	if code, _ := jsonv.AsInt(rpcErr["code"]); code != -32603 {
		t.Fatalf("code = %v", rpcErr["code"])
	}
}

func TestRouteErrorWithoutID(t *testing.T) {
	Reset()
	defer Reset()
	called := false
	out := emitter(func(line []byte) { called = true })
	route(context.Background(), sessionipc.Message{
		"jsonrpc": "2.0",
		"method":  "session/prompt",
		"params":  map[string]any{"sessionId": "nobody"},
	}, out)
	if called {
		t.Fatal("a notification must not be answered")
	}
}

func TestReceiveUnknownMethod(t *testing.T) {
	Reset()
	defer Reset()
	setWorking(true)
	var replies []sessionipc.Message
	reply := func(m sessionipc.Message) error {
		replies = append(replies, m)
		return nil
	}
	c := &hook.Call{
		Args: []any{
			sessionipc.Message{"type": "acp", "message": map[string]any{
				"jsonrpc": "2.0",
				"id":      7,
				"method":  "session/nope",
			}},
			reply,
		},
		Extras: map[string]any{},
	}
	receive(c)
	if !c.HasResult || c.Result != nil {
		t.Fatalf("receive did not mark the message handled: %#v", c)
	}
	if len(replies) != 1 {
		t.Fatalf("replies = %#v", replies)
	}
	answer := replies[0]
	if answer["jsonrpc"] != "2.0" {
		t.Fatalf("jsonrpc = %v", answer["jsonrpc"])
	}
	if id, _ := jsonv.AsInt(answer["id"]); id != 7 {
		t.Fatalf("id = %v", answer["id"])
	}
	rpcErr, _ := answer["error"].(map[string]any)
	if rpcErr == nil {
		t.Fatalf("error = %#v", answer["error"])
	}
	if code, _ := jsonv.AsInt(rpcErr["code"]); code != -32601 {
		t.Fatalf("code = %v", rpcErr["code"])
	}
	if rpcErr["message"] != "g0lite has no session/nope" {
		t.Fatalf("message = %v", rpcErr["message"])
	}
	if getClient() == nil {
		t.Fatal("client was not set")
	}
}

func TestReceiveIgnoresOtherMessages(t *testing.T) {
	Reset()
	defer Reset()
	setWorking(true)
	called := false
	reply := func(m sessionipc.Message) error { called = true; return nil }
	c := &hook.Call{
		Args:   []any{sessionipc.Message{"command": "/x"}, reply},
		Extras: map[string]any{},
	}
	receive(c)
	if c.HasResult || called {
		t.Fatalf("receive handled a non-acp message: %#v", c)
	}
	if getClient() != nil {
		t.Fatal("client set for a non-acp message")
	}
}

func TestReceiveNotificationNoReply(t *testing.T) {
	Reset()
	defer Reset()
	setWorking(true)
	replies := 0
	reply := func(m sessionipc.Message) error { replies++; return nil }
	c := &hook.Call{
		Args: []any{
			sessionipc.Message{"type": "acp", "message": map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/cancel",
				"params":  map[string]any{},
			}},
			reply,
		},
		Extras: map[string]any{},
	}
	receive(c)
	if !c.HasResult {
		t.Fatal("notification was not handled")
	}
	if replies != 0 {
		t.Fatalf("replies = %d, want 0", replies)
	}
}

func TestWorkerUpdates(t *testing.T) {
	Reset()
	defer Reset()
	var updates []sessionipc.Message
	setClient(func(m sessionipc.Message) error {
		updates = append(updates, m)
		return nil
	})
	streamed(&hook.Call{Args: []any{"hello"}})
	step := &tool.Step{Text: "echo hi", Extras: map[string]any{}}
	started(&hook.Call{Result: step})
	if step.Extras["acp.id"] != "1" {
		t.Fatalf("acp.id = %v, want 1", step.Extras["acp.id"])
	}
	finished(&hook.Call{Args: []any{step, tool.BoolPtr(false)}})
	finished(&hook.Call{Args: []any{step, tool.BoolPtr(true)}})
	if len(updates) != 4 {
		t.Fatalf("updates = %d, want 4", len(updates))
	}
	kindOf := func(m sessionipc.Message) map[string]any {
		params, _ := m["params"].(map[string]any)
		update, _ := params["update"].(map[string]any)
		return update
	}
	if got := kindOf(updates[0])["sessionUpdate"]; got != "agent_message_chunk" {
		t.Fatalf("first update = %#v", kindOf(updates[0]))
	}
	content, _ := kindOf(updates[0])["content"].(map[string]any)
	if content["type"] != "text" || content["text"] != "hello" {
		t.Fatalf("content = %#v", content)
	}
	call := kindOf(updates[1])
	if call["sessionUpdate"] != "tool_call" || call["toolCallId"] != "1" || call["title"] != "echo hi" || call["status"] != "in_progress" {
		t.Fatalf("tool_call = %#v", call)
	}
	failed := kindOf(updates[2])
	if failed["sessionUpdate"] != "tool_call_update" || failed["toolCallId"] != "1" || failed["status"] != "failed" {
		t.Fatalf("tool_call_update failed = %#v", failed)
	}
	done := kindOf(updates[3])
	if done["status"] != "completed" {
		t.Fatalf("tool_call_update completed = %#v", done)
	}
}

func TestUnseenSuppressesProgress(t *testing.T) {
	Reset()
	defer Reset()
	c := &hook.Call{}
	unseen(c)
	if c.HasResult {
		t.Fatal("unseen suppressed progress without a client")
	}
	setClient(func(sessionipc.Message) error { return nil })
	c = &hook.Call{}
	unseen(c)
	if !c.HasResult || c.Result != nil {
		t.Fatal("unseen did not suppress progress with a client")
	}
}
