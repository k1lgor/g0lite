package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k1lgor/g0lite/internal/assets"
	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/llm"
	"github.com/k1lgor/g0lite/internal/tool"
)

func setup(t *testing.T) string {
	t.Helper()
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	t.Setenv("USERPROFILE", userHome)
	instance := filepath.Join(userHome, ".g0lite")
	app := filepath.Join(instance, "app")
	if err := assets.Materialize(app); err != nil {
		t.Fatal(err)
	}
	config.SetDirs(instance, app)
	config.ResetState()
	chat.Reset()
	Reset()
	t.Cleanup(func() {
		config.ResetState()
		chat.Reset()
		Reset()
		hook.Reset()
	})
	cwd := filepath.Join(userHome, "work")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := chat.New(cwd); err != nil {
		t.Fatal(err)
	}
	return cwd
}

func TestTurnStreamsAndKeepsMessages(t *testing.T) {
	setup(t)
	var streamed []string
	hook.After("extensions.agent.stream", 0, func(c *hook.Call) {
		if s, ok := c.Args[0].(string); ok {
			streamed = append(streamed, s)
		}
	})
	hook.Before("extensions.llm.complete", 0, func(c *hook.Call) {
		// Skip the real provider, but deliver the streamed text like one.
		if len(c.Args) > 1 {
			if emit, ok := c.Args[1].(func(string)); ok {
				emit("hello there")
			}
		}
		c.SetResult(llm.Message{"role": "assistant", "content": "hello there"})
	})
	if err := Turn(context.Background(), "hi"); err != nil {
		t.Fatal(err)
	}
	msgs := Messages()
	if len(msgs) != 3 {
		t.Fatalf("messages = %d: %#v", len(msgs), msgs)
	}
	if msgs[0]["role"] != "system" {
		t.Fatalf("first role = %v", msgs[0]["role"])
	}
	if sys, _ := msgs[0]["content"].(string); !strings.Contains(sys, "g0lite") {
		t.Fatalf("system prompt unexpected: %.120s", sys)
	}
	if msgs[1]["role"] != "user" || msgs[1]["content"] != "hi" {
		t.Fatalf("user msg = %#v", msgs[1])
	}
	if msgs[2]["role"] != "assistant" || msgs[2]["content"] != "hello there" {
		t.Fatalf("assistant msg = %#v", msgs[2])
	}
	if len(streamed) != 1 || streamed[0] != "hello there" {
		t.Fatalf("streamed = %v", streamed)
	}
}

func TestTurnRunsToolsAndAsksAgain(t *testing.T) {
	cwd := setup(t)
	var calls int
	var sawToolMsg string
	hook.Before("extensions.llm.complete", 0, func(c *hook.Call) {
		calls++
		msgs, _ := c.Args[0].([]llm.Message)
		if calls == 1 {
			c.SetResult(llm.Message{
				"role":    "assistant",
				"content": "",
				"tool_calls": []map[string]any{{
					"id":   "call_1",
					"type": "function",
					"function": map[string]any{
						"name":      "echo_tool",
						"arguments": `{"text":"ping"}`,
					},
				}},
			})
			return
		}
		for _, m := range msgs {
			if m["role"] == "tool" {
				sawToolMsg, _ = m["content"].(string)
			}
		}
		c.SetResult(llm.Message{"role": "assistant", "content": "done"})
	})
	tool.Register(tool.Tool{
		Name:        "echo_tool",
		Description: "echo",
		Parameters:  map[string]any{"type": "object"},
		Run: func(ctx context.Context, args map[string]any) (tool.Result, error) {
			return tool.Result{Text: "dir:" + cwd + ":" + args["text"].(string), OK: tool.BoolPtr(true)}, nil
		},
	})
	if err := Turn(context.Background(), "use tool"); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("llm calls = %d", calls)
	}
	if !strings.Contains(sawToolMsg, "ping") {
		t.Fatalf("tool message = %q", sawToolMsg)
	}
	msgs := Messages()
	last := msgs[len(msgs)-1]
	if last["content"] != "done" {
		t.Fatalf("last = %#v", last)
	}
	var toolMsg map[string]any
	for _, m := range msgs {
		if m["role"] == "tool" {
			toolMsg = m
		}
	}
	if toolMsg == nil || toolMsg["tool_call_id"] != "call_1" {
		t.Fatalf("tool message missing: %#v", msgs)
	}
}

func TestAttachmentsTakeAndRestart(t *testing.T) {
	setup(t)
	if err := Attach(map[string]any{"type": "text", "text": "attached"}); err != nil {
		t.Fatal(err)
	}
	got := Take("hello")
	parts, ok := got.([]map[string]any)
	if !ok || len(parts) != 2 || parts[0]["text"] != "hello" || parts[1]["text"] != "attached" {
		t.Fatalf("take = %#v", got)
	}
	if PendingAttachments() != 0 {
		t.Fatalf("attachments not cleared")
	}
	start := []llm.Message{{"role": "system", "content": "x"}, {"role": "user", "content": "y"}}
	if err := Restart(start); err != nil {
		t.Fatal(err)
	}
	if len(Messages()) != 2 {
		t.Fatalf("restart messages = %#v", Messages())
	}
}
