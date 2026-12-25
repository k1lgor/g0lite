package steer

import (
	"testing"

	"github.com/k1lgor/g0lite/internal/hook"
)

func TestWaitingQueuedAddAndReset(t *testing.T) {
	Reset()
	Add("one", "two")
	mu.Lock()
	queued = append(queued, "three")
	mu.Unlock()
	if got := Waiting(); len(got) != 2 || got[0] != "one" || got[1] != "two" {
		t.Fatalf("waiting = %v", got)
	}
	if got := Queued(); len(got) != 1 || got[0] != "three" {
		t.Fatalf("queued = %v", got)
	}
	Reset()
	if len(Waiting()) != 0 || len(Queued()) != 0 || Paused() {
		t.Fatalf("reset left state")
	}
}

func TestSteerAddHookObserves(t *testing.T) {
	Reset()
	var seen []string
	hook.After("extensions.steer.add", 0, func(c *hook.Call) {
		if texts, ok := c.Args[0].([]string); ok {
			seen = append(seen, texts...)
		}
	})
	Add("hello")
	Reset()
	// Note: hook registration persists in this package process only.
	if len(seen) != 1 || seen[0] != "hello" {
		t.Fatalf("hook saw %v", seen)
	}
}
