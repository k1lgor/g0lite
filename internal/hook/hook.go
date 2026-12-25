// Package hook is g0lite's native extension mechanism, mirroring g0lite's
// @extensible / @before / @after / @wrap system.
package hook

import (
	"context"
	"sync"
)

// Call is one invocation of an extensible function, handed to hooks.
type Call struct {
	Target    string
	Args      []any
	Result    any
	HasResult bool
	Err       error
	Extras    map[string]any
	Ctx       context.Context
	// Original runs the original function again (clearing result/error first),
	// as g0lite's call.func lets an extension retry a call it changed.
	Original func(*Call) error
}

// SetResult sets the call result; a Before hook that sets it skips the original.
func (c *Call) SetResult(v any) {
	c.Result = v
	c.HasResult = true
}

// SetError sets the call error.
func (c *Call) SetError(err error) { c.Err = err }

// Fn is a Before or After hook.
type Fn func(*Call)

// WrapFn runs around the original and all Before/After hooks.
type WrapFn func(*Call, func() error) error

type entry[T any] struct {
	order int
	seq   int
	fn    T
}

var (
	mu      sync.RWMutex
	seq     int
	befores = map[string][]entry[Fn]{}
	afters  = map[string][]entry[Fn]{}
	wraps   = map[string][]entry[WrapFn]{}
)

func add[T any](m map[string][]entry[T], target string, order int, fn T) {
	mu.Lock()
	defer mu.Unlock()
	seq++
	items := append(m[target], entry[T]{order: order, seq: seq, fn: fn})
	// Stable insertion sort by order, keeping registration order for ties.
	for i := len(items) - 1; i > 0; i-- {
		a, b := items[i-1], items[i]
		if b.order < a.order || (b.order == a.order && b.seq < a.seq) {
			items[i-1], items[i] = b, a
		} else {
			break
		}
	}
	m[target] = items
}

// Before registers fn to run ahead of target.
func Before(target string, order int, fn Fn) Fn { add(befores, target, order, fn); return fn }

// After registers fn to run behind target.
func After(target string, order int, fn Fn) Fn { add(afters, target, order, fn); return fn }

// Wrap registers fn around target and its other hooks. Lower order is outermost.
func Wrap(target string, order int, fn WrapFn) WrapFn { add(wraps, target, order, fn); return fn }

// Do invokes the extensible function target. fn performs the original work;
// it may set call.Result or return an error (stored as call.Err).
func Do(target string, args []any, fn func(*Call) error) (any, error) {
	return DoCtx(context.Background(), target, args, fn)
}

// DoCtx is Do with a context available to hooks as call.Ctx.
func DoCtx(ctx context.Context, target string, args []any, fn func(*Call) error) (any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	c := &Call{Target: target, Args: args, Extras: map[string]any{}, Ctx: ctx, Original: fn}

	mu.RLock()
	bs := append([]entry[Fn](nil), befores[target]...)
	as := append([]entry[Fn](nil), afters[target]...)
	ws := append([]entry[WrapFn](nil), wraps[target]...)
	mu.RUnlock()

	var run func() error
	run = func() error {
		c.Result, c.HasResult, c.Err = nil, false, nil
		for _, e := range bs {
			e.fn(c)
		}
		if c.Err != nil {
			return c.Err
		}
		if !c.HasResult {
			if err := fn(c); err != nil {
				c.Err = err
			}
		}
		for _, e := range as {
			e.fn(c)
		}
		return c.Err
	}
	for i := len(ws) - 1; i >= 0; i-- {
		w := ws[i].fn
		proceed := run
		run = func() error { return w(c, proceed) }
	}
	err := run()
	if err != nil {
		return c.Result, err
	}
	return c.Result, c.Err
}

// Reset removes all registered hooks. Intended for tests.
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	befores = map[string][]entry[Fn]{}
	afters = map[string][]entry[Fn]{}
	wraps = map[string][]entry[WrapFn]{}
}
