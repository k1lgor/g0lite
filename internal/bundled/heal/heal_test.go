package heal

import (
	"errors"
	"testing"

	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/llm"
)

func setup(t *testing.T) {
	t.Helper()
	hook.Reset()
	t.Cleanup(func() {
		hook.Reset()
	})
}

func complete(messages []llm.Message, fn func(*hook.Call) error) (any, error) {
	return hook.Do("extensions.llm.complete", []any{messages, nil, nil}, fn)
}

func TestEmptyReplyAskedAgainAsItWas(t *testing.T) {
	setup(t)
	Register()
	replies := []llm.Message{
		{"role": "assistant", "content": ""},
		{"role": "assistant", "content": "hello"},
	}
	calls := 0
	var lengths []int
	messages := []llm.Message{{"role": "user", "content": "hi"}}
	got, err := complete(messages, func(c *hook.Call) error {
		calls++
		msgs := c.Args[0].([]llm.Message)
		lengths = append(lengths, len(msgs))
		c.SetResult(replies[calls-1])
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	if reply := got.(llm.Message); reply["content"] != "hello" {
		t.Fatalf("result = %#v, want hello", got)
	}
	if len(lengths) != 2 || lengths[0] != 1 || lengths[1] != 1 {
		t.Fatalf("message lengths = %v, want [1 1]", lengths)
	}
	if len(messages) != 1 {
		t.Fatalf("original messages modified: len = %d", len(messages))
	}
}

func TestSecondRetryAppendsEmptyUserMessageForRequestOnly(t *testing.T) {
	setup(t)
	Register()
	replies := []llm.Message{
		{"role": "assistant", "content": ""},
		{"role": "assistant", "content": ""},
		{"role": "assistant", "content": "ok"},
	}
	calls := 0
	var snapshots [][]llm.Message
	var afterArgs []llm.Message
	hook.After("extensions.llm.complete", 10, func(c *hook.Call) {
		afterArgs = c.Args[0].([]llm.Message)
	})
	messages := []llm.Message{{"role": "user", "content": "go"}}
	got, err := complete(messages, func(c *hook.Call) error {
		calls++
		msgs := c.Args[0].([]llm.Message)
		cp := append([]llm.Message(nil), msgs...)
		snapshots = append(snapshots, cp)
		c.SetResult(replies[calls-1])
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
	if reply := got.(llm.Message); reply["content"] != "ok" {
		t.Fatalf("result = %#v, want ok", got)
	}
	if len(snapshots[0]) != 1 || len(snapshots[1]) != 1 || len(snapshots[2]) != 2 {
		t.Fatalf("message counts = %d,%d,%d, want 1,1,2", len(snapshots[0]), len(snapshots[1]), len(snapshots[2]))
	}
	last := snapshots[2][len(snapshots[2])-1]
	if last["role"] != "user" || last["content"] != EMPTY {
		t.Fatalf("last message = %#v, want user EMPTY", last)
	}
	if len(messages) != 1 {
		t.Fatalf("original messages modified: len = %d", len(messages))
	}
	if len(afterArgs) != 1 {
		t.Fatalf("Args[0] not restored: len = %d", len(afterArgs))
	}
}

func TestThreeEmptyRepliesError(t *testing.T) {
	setup(t)
	Register()
	calls := 0
	messages := []llm.Message{{"role": "user", "content": "hi"}}
	got, err := complete(messages, func(c *hook.Call) error {
		calls++
		c.SetResult(llm.Message{"role": "assistant", "content": ""})
		return nil
	})
	if err == nil || err.Error() != "The model sent three empty replies in a row." {
		t.Fatalf("err = %v, want three empty replies error", err)
	}
	if got != nil {
		t.Fatalf("got = %#v, want nil", got)
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
}

func TestErrorIsLeftAlone(t *testing.T) {
	setup(t)
	Register()
	boom := errors.New("boom")
	calls := 0
	_, err := complete([]llm.Message{{"role": "user", "content": "hi"}}, func(c *hook.Call) error {
		calls++
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
}

func TestReplyWithTextOrToolCallsIsNotEmpty(t *testing.T) {
	setup(t)
	Register()
	cases := []struct {
		name  string
		reply llm.Message
	}{
		{"text", llm.Message{"role": "assistant", "content": "hello"}},
		{"tool call", llm.Message{"role": "assistant", "content": "", "tool_calls": []map[string]any{{"id": "1"}}}},
		{"whitespace is truthy in Python", llm.Message{"role": "assistant", "content": "   "}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			got, err := complete([]llm.Message{{"role": "user", "content": "hi"}}, func(c *hook.Call) error {
				calls++
				c.SetResult(tc.reply)
				return nil
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if calls != 1 {
				t.Fatalf("calls = %d, want 1", calls)
			}
			if reply := got.(llm.Message); reply["content"] != tc.reply["content"] {
				t.Fatalf("result = %#v, want %#v", got, tc.reply)
			}
		})
	}
}

func TestToolCallOnRetryIsAccepted(t *testing.T) {
	setup(t)
	Register()
	calls := 0
	toolReply := llm.Message{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": "1"}}}
	got, err := complete([]llm.Message{{"role": "user", "content": "hi"}}, func(c *hook.Call) error {
		calls++
		if calls == 1 {
			c.SetResult(llm.Message{"role": "assistant", "content": ""})
			return nil
		}
		c.SetResult(toolReply)
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	if reply := got.(llm.Message); len(reply["tool_calls"].([]any)) != 1 {
		t.Fatalf("result = %#v, want tool call reply", got)
	}
}

func TestRetryErrorReturned(t *testing.T) {
	setup(t)
	Register()
	netErr := errors.New("network down")
	calls := 0
	_, err := complete([]llm.Message{{"role": "user", "content": "hi"}}, func(c *hook.Call) error {
		calls++
		if calls == 1 {
			c.SetResult(llm.Message{"role": "assistant", "content": ""})
			return nil
		}
		return netErr
	})
	if !errors.Is(err, netErr) {
		t.Fatalf("err = %v, want network down", err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
}

func TestRegisterIsIdempotent(t *testing.T) {
	setup(t)
	Register()
	Register()
	calls := 0
	replies := []llm.Message{
		{"role": "assistant", "content": ""},
		{"role": "assistant", "content": "once"},
	}
	_, err := complete([]llm.Message{{"role": "user", "content": "hi"}}, func(c *hook.Call) error {
		calls++
		c.SetResult(replies[calls-1])
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2 (no duplicate retries)", calls)
	}
}
