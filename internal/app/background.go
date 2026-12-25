package app

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	"github.com/k1lgor/g0lite/internal/agent"
	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/kernel"
	"github.com/k1lgor/g0lite/internal/terminal"
	"github.com/k1lgor/g0lite/internal/ui"
)

var bgWatch atomic.Bool

func appendStringResult(c *hook.Call, values ...string) {
	if len(values) == 0 {
		return
	}
	switch rows := c.Result.(type) {
	case []string:
		c.SetResult(append(rows, values...))
	case []any:
		out := append([]any{}, rows...)
		for _, v := range values {
			out = append(out, v)
		}
		c.SetResult(out)
	case nil:
		c.SetResult(append([]string{}, values...))
	default:
		c.SetResult(append([]string{}, values...))
	}
}

func endedTexts() []string {
	msgs := terminal.Ended()
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, m.Text)
	}
	return out
}

func backgroundMore(c *hook.Call) {
	appendStringResult(c, endedTexts()...)
}

func backgroundWake(ctx context.Context) error {
	for terminal.HasBackground() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
		if err := agent.Ready(ctx); err != nil {
			return err
		}
		texts := endedTexts()
		if len(texts) == 0 {
			continue
		}
		for _, text := range texts {
			first, _, _ := strings.Cut(text, "\n")
			ui.Write(ui.Paint(first, "muted", false), false, "\n", "")
		}
		inputbox.Refresh()
		_ = kernel.AnswerWait(context.Background(), strings.Join(texts, "\n\n"), false)
	}
	return nil
}

func backgroundTurn(c *hook.Call) {
	if !terminal.HasBackground() {
		return
	}
	if !bgWatch.CompareAndSwap(false, true) {
		return
	}
	_ = chat.Start(func(ctx context.Context) error {
		defer bgWatch.Store(false)
		return backgroundWake(ctx)
	})
}

func registerBackground() {
	hook.After("extensions.agent.more", 0, backgroundMore)
	hook.After("extensions.agent.turn", 0, backgroundTurn)
}
