// Package sessionstate tracks per-goroutine output capture and session state:
// commands sent from outside a session have their ui.Write output collected
// instead of reaching the session's screen, as g0lite's ContextVar did.
package sessionstate

import (
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// Buffer collects output written by the goroutine that owns it.
type Buffer struct {
	mu    sync.Mutex
	lines []string
}

// Append adds output to the buffer.
func (b *Buffer) Append(text string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.lines = append(b.lines, text)
	b.mu.Unlock()
}

// String returns everything collected so far.
func (b *Buffer) String() string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Join(b.lines, "")
}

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

var (
	mu           sync.Mutex
	captureMap   = map[uint64]*Buffer{}
	serverActive atomic.Bool
	sessionOn    atomic.Bool
)

// Begin starts capturing output for the current goroutine.
func Begin() *Buffer {
	b := &Buffer{}
	mu.Lock()
	captureMap[goid()] = b
	mu.Unlock()
	return b
}

// End stops capturing for the current goroutine and returns the collected text.
func End(b *Buffer) string {
	mu.Lock()
	delete(captureMap, goid())
	mu.Unlock()
	return b.String()
}

// Active returns the current goroutine's capture buffer, or nil.
func Active() *Buffer {
	mu.Lock()
	defer mu.Unlock()
	return captureMap[goid()]
}

// Captured reports whether the current goroutine's output is being captured.
func Captured() bool { return Active() != nil }

// Append adds text to the current goroutine's capture buffer, if any.
func Append(text string) {
	if b := Active(); b != nil {
		b.Append(text)
	}
}

// SetServerActive records whether this process listens as a session.
func SetServerActive(v bool) { serverActive.Store(v) }

// ServerActive reports whether this process listens as a session.
func ServerActive() bool { return serverActive.Load() }

// SetSessionActive records whether an interactive session started.
func SetSessionActive(v bool) { sessionOn.Store(v) }

// SessionActive reports whether an interactive session started.
func SessionActive() bool { return sessionOn.Load() }
