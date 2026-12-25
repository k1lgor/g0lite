// Package promptcache counts how much of what the provider had already seen it
// took from its prompt cache.
package promptcache

import (
	"fmt"
	"sync"

	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/llm"
	"github.com/k1lgor/g0lite/internal/ui"
)

var (
	mu      sync.Mutex
	seen    int64
	known   int64
	cached  int64
	lastOf  int64
	lastHit int64
)

func resetState() {
	seen, known, cached, lastOf, lastHit = 0, 0, 0, 0, 0
}

func count(c *hook.Call) {
	mu.Lock()
	defer mu.Unlock()
	usage := llm.Usage
	var hit int64
	hasHit := false
	if details, ok := usage["prompt_tokens_details"].(map[string]any); ok {
		if v, ok := details["cached_tokens"]; ok && v != nil {
			if n, ok := jsonv.AsInt(v); ok {
				hit, hasHit = n, true
			}
		}
	}
	if !hasHit {
		if v, ok := usage["prompt_cache_hit_tokens"]; ok && v != nil {
			if n, ok := jsonv.AsInt(v); ok {
				hit, hasHit = n, true
			}
		}
	}
	if hasHit && seen != 0 {
		capped := hit
		if capped > seen {
			capped = seen
		}
		lastOf, lastHit = seen, capped
		known += lastOf
		cached += lastHit
	}
	seen = 0
	if n, ok := jsonv.AsInt(usage["prompt_tokens"]); ok {
		seen = n
	}
}

func resetHook(c *hook.Call) {
	if c.Err == nil {
		mu.Lock()
		resetState()
		mu.Unlock()
	}
}

func appendLines(c *hook.Call, lines ...string) {
	switch rows := c.Result.(type) {
	case []string:
		c.SetResult(append(rows, lines...))
	case []any:
		out := append(rows, nil)[:len(rows)]
		for _, l := range lines {
			out = append(out, l)
		}
		c.SetResult(out)
	default:
		c.SetResult(lines)
	}
}

func report(c *hook.Call) {
	mu.Lock()
	k, ch, lo, lh := known, cached, lastOf, lastHit
	mu.Unlock()
	if k == 0 {
		return
	}
	lines := []string{"", "Prompt cache hits, of the tokens the provider had seen before:"}
	for _, row := range []struct {
		name string
		of   int64
		hit  int64
	}{{"Last request", lo, lh}, {"Conversation", k, ch}} {
		pct := int64(0)
		if row.of != 0 {
			pct = 100 * row.hit / row.of
		}
		lines = append(lines, fmt.Sprintf("%s  %3d%% %s of %s", row.name, pct, ui.Number(row.hit), ui.Number(row.of)))
	}
	appendLines(c, lines...)
}

// Stats returns (known, cached, lastOf, lastHit) for the status line/tests.
func Stats() (int64, int64, int64, int64) {
	mu.Lock()
	defer mu.Unlock()
	return known, cached, lastOf, lastHit
}

// Register installs the prompt-cache hooks.
func Register() {
	hook.After("extensions.llm.complete", 0, count)
	hook.After("extensions.agent.restart", 0, resetHook)
	hook.After("extensions.compact.report", 0, report)
}
