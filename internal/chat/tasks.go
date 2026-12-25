package chat

import (
	"context"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/k1lgor/g0lite/internal/hook"
)

type taskEntry struct {
	cancel context.CancelFunc
	owner  uint64
}

var (
	taskMu  sync.Mutex
	taskSeq uint64
	tasks   = map[uint64]taskEntry{}
)

// goid returns the current goroutine's id, used to spare the caller in End.
func goid() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	fields := strings.Fields(string(buf[:n]))
	if len(fields) >= 2 {
		if id, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
			return id
		}
	}
	return 0
}

// Start runs work in a fresh goroutine and context that belong to this chat
// beyond any one turn. End cancels it. A failing work's error is ignored.
func Start(work func(ctx context.Context) error) error {
	if work == nil {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	taskMu.Lock()
	taskSeq++
	id := taskSeq
	tasks[id] = taskEntry{cancel: cancel}
	taskMu.Unlock()
	go func() {
		defer func() {
			taskMu.Lock()
			delete(tasks, id)
			taskMu.Unlock()
			cancel()
			_ = recover()
		}()
		// Record this task's own goroutine so End called inside it spares it.
		owner := goid()
		taskMu.Lock()
		if t, ok := tasks[id]; ok {
			t.owner = owner
			tasks[id] = t
		}
		taskMu.Unlock()
		_ = work(ctx)
	}()
	return nil
}

// End cancels every chat task except the calling goroutine's own, clears the
// task set, then runs the extensions.chat.end hook so extensions release
// external resources.
func End() {
	me := goid()
	taskMu.Lock()
	for _, t := range tasks {
		if t.owner != me {
			t.cancel()
		}
	}
	tasks = map[uint64]taskEntry{}
	taskMu.Unlock()
	_, _ = hook.Do("extensions.chat.end", nil, func(c *hook.Call) error {
		c.SetResult(nil)
		return nil
	})
}
