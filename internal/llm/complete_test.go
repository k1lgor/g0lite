package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"

	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
)

var callIDPattern = regexp.MustCompile(`^call_[0-9a-f]{8}$`)

func installMock(t *testing.T, api APIFunc) {
	t.Helper()
	saveConfig(t, map[string]any{
		"provider": "mock",
		"model":    "m",
		"providers": map[string]any{"mock": map[string]any{
			"url": "http://unused", "api": "mock", "key": "",
		}},
	})
	APIs["mock"] = api
}

func TestCompleteTextToolsMode(t *testing.T) {
	setup(t)
	installMock(t, nil)
	hook.Before("core.ui.write", 0, func(c *hook.Call) { c.SetResult(nil) })
	var gotMessages []Message
	var gotTools []map[string]any
	var gotModel string
	var gotProvider *Provider
	APIs["mock"] = func(ctx context.Context, p *Provider, model string, messages []Message, onText func(string), tools []map[string]any) (Message, error) {
		gotMessages, gotTools, gotModel, gotProvider = messages, tools, model, p
		for _, piece := range []string{"On it.", "\n<tool_", `call>{"name":"shout","arguments":{"text":"yo"}}`} {
			if onText != nil {
				onText(piece)
			}
		}
		return Message{"role": "assistant", "content": "On it.\n<tool_call>\n{\"name\":\"shout\",\"arguments\":{\"text\":\"yo\"}}\n</tool_call>"}, nil
	}
	saveConfig(t, map[string]any{"tools": "text"})
	calling := 0
	hook.After("extensions.llm.calling", 0, func(c *hook.Call) { calling++ })
	messages := []Message{
		{"role": "system", "content": "sys"},
		{"role": "user", "content": "hi"},
		{"role": "assistant", "content": "on it", "tool_calls": []map[string]any{
			{"id": "c1", "type": "function", "function": map[string]any{"name": "shout", "arguments": `{"text":"hi"}`}},
		}},
		{"role": "tool", "tool_call_id": "c1", "content": "HI"},
	}
	tools := []map[string]any{{"type": "function", "function": map[string]any{
		"name": "shout", "description": "loud", "parameters": map[string]any{"type": "object"},
	}}}
	var shown strings.Builder
	reply, err := Complete(context.Background(), messages, func(text string) { shown.WriteString(text) }, tools)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if gotModel != "m" || gotProvider == nil || gotProvider.Name != "mock" {
		t.Fatalf("api args model=%q provider=%#v", gotModel, gotProvider)
	}
	if gotTools != nil {
		t.Fatalf("text mode should pass nil tools, got %#v", gotTools)
	}
	if len(gotMessages) != 4 {
		t.Fatalf("written messages = %#v", gotMessages)
	}
	system := gotMessages[0]["content"].(string)
	if !strings.Contains(system, "<tools>") || !strings.Contains(system, `"name":"shout"`) {
		t.Fatalf("tools prompt missing: %q", system)
	}
	assistant := gotMessages[2]["content"].(string)
	if !strings.Contains(assistant, "<tool_call>") || gotMessages[2]["tool_calls"] != nil {
		t.Fatalf("assistant call not written as text: %#v", gotMessages[2])
	}
	if gotMessages[3]["role"] != "user" || gotMessages[3]["content"] != "<tool_response>\nHI\n</tool_response>" {
		t.Fatalf("tool result not written as user text: %#v", gotMessages[3])
	}
	if shown.String() != "On it.\n" {
		t.Fatalf("visible text = %q", shown.String())
	}
	if calling != 1 {
		t.Fatalf("calling hook count = %d, want 1", calling)
	}
	if reply["content"] != "On it." {
		t.Fatalf("reply content = %#v", reply["content"])
	}
	calls := mustMapSlice(t, reply["tool_calls"])
	if len(calls) != 1 {
		t.Fatalf("parsed calls = %#v", reply["tool_calls"])
	}
	function := calls[0]["function"].(map[string]any)
	if function["name"] != "shout" || jsonv.String(decodeAny(t, function["arguments"].(string))) != `{"text":"yo"}` {
		t.Fatalf("parsed function = %#v", function)
	}
	if id, _ := calls[0]["id"].(string); !callIDPattern.MatchString(id) {
		t.Fatalf("parsed id = %q", id)
	}
	if _, ok := reply["_extras"]; ok {
		t.Fatalf("unexpected extras in text mode: %#v", reply["_extras"])
	}
}

func decodeAny(t *testing.T, text string) any {
	t.Helper()
	var value any
	if err := jsonv.Decode([]byte(text), &value); err != nil {
		t.Fatalf("decode %q: %v", text, err)
	}
	return value
}

func TestCompleteNativeToolRejectionFallsBackAndIsRemembered(t *testing.T) {
	setup(t)
	installMock(t, nil)
	type call struct {
		tools    []map[string]any
		messages []Message
	}
	var calls []call
	APIs["mock"] = func(ctx context.Context, p *Provider, model string, messages []Message, onText func(string), tools []map[string]any) (Message, error) {
		calls = append(calls, call{tools: tools, messages: messages})
		if len(calls) == 1 {
			return nil, errors.New("Mock answered 400: TOOLS unsupported")
		}
		return Message{"role": "assistant", "content": `<tool_call>{"name":"shout","arguments":{"text":"yo"}}</tool_call>`}, nil
	}
	tools := []map[string]any{{"type": "function", "function": map[string]any{"name": "shout"}}}
	messages := []Message{{"role": "user", "content": "hi"}}
	reply, err := Complete(context.Background(), messages, func(string) {}, tools)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("api calls = %d, want 2", len(calls))
	}
	if len(calls[0].tools) != 1 || calls[0].tools[0]["type"] != "function" {
		t.Fatalf("first call should be native with tools: %#v", calls[0].tools)
	}
	if calls[1].tools != nil {
		t.Fatalf("fallback should pass nil tools: %#v", calls[1].tools)
	}
	if len(calls[1].messages) != 2 || calls[1].messages[0]["role"] != "system" ||
		!strings.Contains(calls[1].messages[0]["content"].(string), "<tools>") ||
		calls[1].messages[1]["role"] != "user" {
		t.Fatalf("fallback messages = %#v", calls[1].messages)
	}
	if got := mustMapSlice(t, reply["tool_calls"]); len(got) != 1 {
		t.Fatalf("parsed reply = %#v", reply)
	}

	// Remembered for the session, even without tools.
	before := len(calls)
	reply2, err := Complete(context.Background(), messages, func(string) {}, nil)
	if err != nil {
		t.Fatalf("second Complete: %v", err)
	}
	if len(calls) != before+1 {
		t.Fatalf("expected one text-mode call, got %d new", len(calls)-before)
	}
	if calls[len(calls)-1].tools != nil {
		t.Fatal("remembered text mode passed tools")
	}
	if got := mustMapSlice(t, reply2["tool_calls"]); len(got) != 1 {
		t.Fatalf("second reply = %#v", reply2)
	}
}

func TestCompleteToolRejectionWithCacheControlDoesNotFallback(t *testing.T) {
	setup(t)
	installMock(t, nil)
	count := 0
	APIs["mock"] = func(ctx context.Context, p *Provider, model string, messages []Message, onText func(string), tools []map[string]any) (Message, error) {
		count++
		return nil, errors.New("unknown tool cache_control")
	}
	tools := []map[string]any{{"type": "function"}}
	if _, err := Complete(context.Background(), []Message{{"role": "user", "content": "hi"}}, func(string) {}, tools); err == nil {
		t.Fatal("expected error")
	}
	if count != 1 {
		t.Fatalf("calls = %d, want 1", count)
	}
	if _, err := Complete(context.Background(), []Message{{"role": "user", "content": "hi"}}, func(string) {}, tools); err == nil {
		t.Fatal("expected error again")
	}
	if count != 2 {
		t.Fatalf("rejection with cache_control should not be remembered; calls = %d", count)
	}
}

func TestCompleteToolMentionWithoutToolsDoesNotFallback(t *testing.T) {
	setup(t)
	installMock(t, nil)
	count := 0
	APIs["mock"] = func(ctx context.Context, p *Provider, model string, messages []Message, onText func(string), tools []map[string]any) (Message, error) {
		count++
		return nil, errors.New("tool server down")
	}
	if _, err := Complete(context.Background(), []Message{{"role": "user", "content": "hi"}}, func(string) {}, nil); err == nil {
		t.Fatal("expected error")
	}
	if count != 1 {
		t.Fatalf("calls = %d, want 1", count)
	}
}

func TestCompletePatientRetriesUnavailableAndWaitsOnce(t *testing.T) {
	setup(t)
	installMock(t, nil)
	calls := 0
	APIs["mock"] = func(ctx context.Context, p *Provider, model string, messages []Message, onText func(string), tools []map[string]any) (Message, error) {
		calls++
		if calls <= 2 {
			return nil, &UnavailableError{Message: fmt.Sprintf("mock answered 503: overloaded %d", calls)}
		}
		return Message{"role": "assistant", "content": "ok"}, nil
	}
	type paceCall struct {
		tries int
		since float64
	}
	var paces []paceCall
	var waits []string
	hook.Before("extensions.llm.pace", 0, func(c *hook.Call) {
		tries, _ := c.Args[1].(int)
		since, _ := c.Args[2].(float64)
		paces = append(paces, paceCall{tries: tries, since: since})
		c.SetResult(0.0)
	})
	hook.Before("extensions.llm.waiting", 0, func(c *hook.Call) {
		waits = append(waits, c.Args[0].(error).Error())
		c.SetResult(nil)
	})
	reply, err := Complete(context.Background(), []Message{{"role": "user", "content": "hi"}}, func(string) {}, nil)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if reply["content"] != "ok" || calls != 3 {
		t.Fatalf("reply=%#v calls=%d", reply, calls)
	}
	if len(paces) != 2 || paces[0].tries != 1 || paces[1].tries != 2 {
		t.Fatalf("pace calls = %#v", paces)
	}
	if paces[0].since < 0 || paces[1].since < paces[0].since {
		t.Fatalf("since not monotonic: %#v", paces)
	}
	if len(waits) != 1 || waits[0] != "mock answered 503: overloaded 2" {
		t.Fatalf("waiting called = %#v", waits)
	}
}

func TestCompletePatientRetriesNetworkError(t *testing.T) {
	setup(t)
	installMock(t, nil)
	calls := 0
	APIs["mock"] = func(ctx context.Context, p *Provider, model string, messages []Message, onText func(string), tools []map[string]any) (Message, error) {
		calls++
		if calls == 1 {
			return nil, io.ErrUnexpectedEOF
		}
		return Message{"role": "assistant", "content": "ok"}, nil
	}
	hook.Before("extensions.llm.pace", 0, func(c *hook.Call) { c.SetResult(0.0) })
	reply, err := Complete(context.Background(), []Message{{"role": "user", "content": "hi"}}, func(string) {}, nil)
	if err != nil || reply["content"] != "ok" || calls != 2 {
		t.Fatalf("reply=%#v err=%v calls=%d", reply, err, calls)
	}
}

func TestCompletePatientStopsAfterReplyArrived(t *testing.T) {
	setup(t)
	installMock(t, nil)
	calls := 0
	APIs["mock"] = func(ctx context.Context, p *Provider, model string, messages []Message, onText func(string), tools []map[string]any) (Message, error) {
		calls++
		if onText != nil {
			onText("half")
		}
		return nil, &UnavailableError{Message: "lost"}
	}
	paceCalled := false
	hook.Before("extensions.llm.pace", 0, func(c *hook.Call) {
		paceCalled = true
		c.SetResult(0.0)
	})
	var shown strings.Builder
	reply, err := Complete(context.Background(), []Message{{"role": "user", "content": "hi"}}, func(s string) { shown.WriteString(s) }, nil)
	if err == nil || !IsUnavailable(err) {
		t.Fatalf("error = %v", err)
	}
	if reply != nil || calls != 1 || paceCalled || shown.String() != "half" {
		t.Fatalf("reply=%#v calls=%d pace=%v shown=%q", reply, calls, paceCalled, shown.String())
	}
}

func TestCompletePatientContextCancelStopsRetrying(t *testing.T) {
	setup(t)
	installMock(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	APIs["mock"] = func(ctx context.Context, p *Provider, model string, messages []Message, onText func(string), tools []map[string]any) (Message, error) {
		calls++
		cancel()
		return nil, &UnavailableError{Message: "503"}
	}
	paceCalled := false
	hook.Before("extensions.llm.pace", 0, func(c *hook.Call) {
		paceCalled = true
		c.SetResult(0.0)
	})
	_, err := Complete(ctx, []Message{{"role": "user", "content": "hi"}}, func(string) {}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
	if calls != 1 || paceCalled {
		t.Fatalf("calls=%d paceCalled=%v", calls, paceCalled)
	}
}

func TestCompletePatientPaceHookErrorGivesUp(t *testing.T) {
	setup(t)
	installMock(t, nil)
	calls := 0
	APIs["mock"] = func(ctx context.Context, p *Provider, model string, messages []Message, onText func(string), tools []map[string]any) (Message, error) {
		calls++
		return nil, &UnavailableError{Message: "503"}
	}
	giveUp := errors.New("give up")
	hook.Before("extensions.llm.pace", 0, func(c *hook.Call) { c.SetError(giveUp) })
	waited := false
	hook.Before("extensions.llm.waiting", 0, func(c *hook.Call) { waited = true; c.SetResult(nil) })
	_, err := Complete(context.Background(), []Message{{"role": "user", "content": "hi"}}, func(string) {}, nil)
	if !errors.Is(err, giveUp) {
		t.Fatalf("error = %v", err)
	}
	if calls != 1 || waited {
		t.Fatalf("calls=%d waited=%v", calls, waited)
	}
}

func TestCompleteHooksAndDefaultStream(t *testing.T) {
	setup(t)
	installMock(t, nil)
	calls := 0
	APIs["mock"] = func(ctx context.Context, p *Provider, model string, messages []Message, onText func(string), tools []map[string]any) (Message, error) {
		calls++
		if onText != nil {
			onText("hi")
		}
		return Message{"role": "assistant", "content": "orig"}, nil
	}
	var streamed []string
	hook.Before("extensions.llm.stream", 0, func(c *hook.Call) {
		streamed = append(streamed, c.Args[0].(string))
		c.SetResult(nil)
	})
	reply, err := Complete(context.Background(), []Message{{"role": "user", "content": "hello"}}, nil, nil)
	if err != nil || reply["content"] != "orig" {
		t.Fatalf("Complete nil onText = %#v, %v", reply, err)
	}
	if len(streamed) != 1 || streamed[0] != "hi" {
		t.Fatalf("default stream not used: %#v", streamed)
	}

	hook.After("extensions.llm.complete", 0, func(c *hook.Call) {
		model := c.Result.(Message)
		model["content"] = "changed"
	})
	reply, err = Complete(context.Background(), []Message{{"role": "user", "content": "hello"}}, func(string) {}, nil)
	if err != nil || reply["content"] != "changed" {
		t.Fatalf("after hook reply = %#v, %v", reply, err)
	}

	hook.Before("extensions.llm.complete", 0, func(c *hook.Call) {
		c.SetResult(Message{"role": "assistant", "content": "override"})
	})
	beforeCalls := calls
	reply, err = Complete(context.Background(), []Message{{"role": "user", "content": "hello"}}, func(string) {}, nil)
	// The after hook registered above still runs after the before hook's result.
	if err != nil || reply["content"] != "changed" {
		t.Fatalf("before hook reply = %#v, %v", reply, err)
	}
	if calls != beforeCalls {
		t.Fatalf("before hook did not skip original; calls %d -> %d", beforeCalls, calls)
	}
}
