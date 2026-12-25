package llm

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/tooltext"
	"github.com/k1lgor/g0lite/internal/ui"
)

// Waits maps seconds since the first failure to seconds between tries from
// then on.
var Waits = [][2]float64{{0, 60}, {15 * 60, 5 * 60}, {2 * 3600, 15 * 60}}

var (
	withoutToolsMu sync.Mutex
	withoutTools   = map[[2]string]bool{} // (provider, model) that turned function calling down
)

// Stream shows a piece of the reply as it arrives.
func Stream(text string) {
	hook.Do("extensions.llm.stream", []any{text}, func(c *hook.Call) error {
		shown := text
		if len(c.Args) > 0 {
			if s, ok := c.Args[0].(string); ok {
				shown = s
			}
		}
		ui.Write(shown, false, "", "")
		return nil
	})
}

// Calling is told when a piece of a tool call arrives.
func Calling() {
	hook.Do("extensions.llm.calling", nil, func(c *hook.Call) error { return nil })
}

// Waiting says once that the provider is unavailable and will be tried again.
func Waiting(err error) {
	hook.Do("extensions.llm.waiting", []any{err}, func(c *hook.Call) error {
		current := err
		if len(c.Args) > 0 {
			if e, ok := c.Args[0].(error); ok {
				current = e
			}
		}
		text := ""
		if current != nil {
			text = current.Error()
		}
		ui.Write(ui.Paint(text+". Trying again until it answers; Esc stops.", "muted", false), false, "\n", "")
		return nil
	})
}

// Pace gives the seconds until the next try behind tries failures in a row,
// the first since seconds ago. A hook that sets an error gives up.
func Pace(err error, tries int, since float64) float64 {
	seconds, paceErr := paceCall(err, tries, since)
	if paceErr != nil {
		return 0
	}
	return seconds
}

func paceCall(err error, tries int, since float64) (float64, error) {
	res, hookErr := hook.Do("extensions.llm.pace", []any{err, tries, since}, func(c *hook.Call) error {
		currentTries, currentSince := tries, since
		if len(c.Args) > 1 {
			if n, ok := jsonv.AsInt(c.Args[1]); ok {
				currentTries = int(n)
			}
		}
		if len(c.Args) > 2 {
			if f, ok := jsonv.AsFloat(c.Args[2]); ok {
				currentSince = f
			}
		}
		c.SetResult(paceImpl(currentTries, currentSince))
		return nil
	})
	if hookErr != nil {
		return 0, hookErr
	}
	if seconds, ok := jsonv.AsFloat(res); ok {
		return seconds, nil
	}
	return 0, nil
}

func paceImpl(tries int, since float64) float64 {
	if tries <= 1 {
		return 0
	}
	for i := len(Waits) - 1; i >= 0; i-- {
		if since >= Waits[i][0] {
			return Waits[i][1]
		}
	}
	return 0
}

func sleepCtx(ctx context.Context, wait time.Duration) error {
	if wait <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func isLost(err error) bool {
	return IsUnavailable(err)
}

// patient calls send again while the provider is unavailable: at once, then
// at the pace of Waits. Once a piece of the reply has arrived, the failure is
// returned.
func patient(ctx context.Context, api APIFunc, provider *Provider, model string, messages []Message, onText func(string), tools []map[string]any) (Message, error) {
	began := time.Now()
	tries := 0
	for {
		arrived := false
		wrapped := func(text string) {
			arrived = true
			if onText != nil {
				onText(text)
			}
		}
		reply, err := api(ctx, provider, model, messages, wrapped, tools)
		if err == nil {
			return reply, nil
		}
		if arrived || !isLost(err) {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		tries++
		if tries == 2 {
			Waiting(err)
		}
		seconds, paceErr := paceCall(err, tries, time.Since(began).Seconds())
		if paceErr != nil {
			return nil, paceErr
		}
		if waitErr := sleepCtx(ctx, time.Duration(seconds*float64(time.Second))); waitErr != nil {
			return nil, waitErr
		}
	}
}

// Complete sends a conversation to the current model and returns the
// assistant's message. With tools the reply may hold tool_calls; a model that
// turns function calling down gets the tools described in text instead.
func Complete(ctx context.Context, messages []Message, onText func(string), tools []map[string]any) (Message, error) {
	emit := onText
	if emit == nil {
		emit = Stream
	}
	res, err := hook.Do("extensions.llm.complete", []any{messages, emit, tools}, func(c *hook.Call) error {
		msgs := messages
		if len(c.Args) > 0 {
			if m, ok := c.Args[0].([]Message); ok {
				msgs = m
			}
		}
		textFn := emit
		if len(c.Args) > 1 {
			if fn, ok := c.Args[1].(func(string)); ok {
				textFn = fn
			}
		}
		tls := tools
		if len(c.Args) > 2 {
			if ts, ok := c.Args[2].([]map[string]any); ok {
				tls = ts
			} else if c.Args[2] == nil {
				tls = nil
			}
		}
		reply, err := completeImpl(ctx, msgs, textFn, tls)
		if err != nil {
			return err
		}
		c.SetResult(reply)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, nil
	}
	reply, ok := res.(Message)
	if !ok {
		return nil, fmt.Errorf("extensions.llm.complete returned %T", res)
	}
	return reply, nil
}

func completeImpl(ctx context.Context, messages []Message, onText func(string), tools []map[string]any) (Message, error) {
	provider, model, err := Current()
	if err != nil {
		return nil, err
	}
	api, ok := APIs[provider.API]
	if !ok || api == nil {
		return nil, fmt.Errorf("Unknown API: %s", provider.API)
	}
	emit := onText
	if emit == nil {
		emit = Stream
	}
	settings, err := config.Load()
	if err != nil {
		return nil, err
	}
	toolsSetting, _ := settings["tools"].(string)
	key := [2]string{provider.Name, model}
	withoutToolsMu.Lock()
	disabled := withoutTools[key]
	withoutToolsMu.Unlock()
	if toolsSetting != "text" && !disabled {
		reply, err := patient(ctx, api, provider, model, messages, emit, tools)
		if err == nil {
			return reply, nil
		}
		message := err.Error()
		if len(tools) == 0 || !strings.Contains(strings.ToLower(message), "tool") || strings.Contains(message, "cache_control") {
			return nil, err
		}
		withoutToolsMu.Lock()
		withoutTools[key] = true
		withoutToolsMu.Unlock()
	}
	reply, err := patient(ctx, api, provider, model, tooltext.Write(messages, tools), tooltext.Visible(emit, Calling), nil)
	if err != nil {
		return nil, err
	}
	return tooltext.Read(reply), nil
}
