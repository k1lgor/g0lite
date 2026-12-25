package terminal

import (
	"strings"
	"testing"
	"time"
)

func fakeShell(age time.Duration, busy, background bool) *Shell {
	s := &Shell{busy: busy, background: background, lastUsed: time.Now().Add(-age)}
	return s
}

func TestEvictIdleShellPrefersOldestExtra(t *testing.T) {
	shellsMu.Lock()
	prev := shells
	old0 := fakeShell(time.Hour, false, false)
	old1 := fakeShell(time.Hour, false, false)
	recent2 := fakeShell(time.Minute, false, false)
	busy3 := fakeShell(time.Hour, true, false)
	bg4 := fakeShell(time.Hour, false, true)
	shells = map[int]*Shell{0: old0, 1: old1, 2: recent2, 3: busy3, 4: bg4}
	victim := evictIdleShellLocked(5)
	_, has1 := shells[1]
	_, has0 := shells[0]
	_, has2 := shells[2]
	_, has3 := shells[3]
	_, has4 := shells[4]
	shellsMu.Unlock()
	shellsMu.Lock()
	shells = prev
	shellsMu.Unlock()

	if victim != old1 || has1 {
		t.Fatalf("victim = %p (old1 %p), has1=%v", victim, old1, has1)
	}
	if !has0 || !has2 || !has3 || !has4 {
		t.Fatalf("evicted wrong shells: has0=%v has2=%v has3=%v has4=%v", has0, has2, has3, has4)
	}
}

func TestEvictIdleShellSkipsDefaultAndBusy(t *testing.T) {
	shellsMu.Lock()
	prev := shells
	shells = map[int]*Shell{
		0: fakeShell(time.Hour, false, false),
		1: fakeShell(time.Hour, true, false),
		2: fakeShell(time.Hour, false, true),
	}
	victim := evictIdleShellLocked(3)
	shellsMu.Unlock()
	shellsMu.Lock()
	shells = prev
	shellsMu.Unlock()
	if victim != nil {
		t.Fatalf("victim = %p, want nil", victim)
	}
}

func withShells(t *testing.T, m map[int]*Shell, mk func() (*Shell, error)) {
	t.Helper()
	shellsMu.Lock()
	prev := shells
	shells = m
	shellsMu.Unlock()
	prevCreate := createShell
	if mk != nil {
		createShell = mk
	}
	t.Cleanup(func() {
		shellsMu.Lock()
		cur := shells
		shells = prev
		shellsMu.Unlock()
		for _, sh := range cur {
			if sh != nil && sh.isBusy() && sh.plat == nil {
				sh.close()
			}
		}
		createShell = prevCreate
	})
}

func TestAcquireShellRejectsWhenFullOfRunning(t *testing.T) {
	withShells(t, map[int]*Shell{
		0: fakeShell(time.Hour, true, false),
		1: fakeShell(time.Hour, true, false),
		2: fakeShell(time.Hour, true, false),
		3: fakeShell(time.Hour, false, true),
	}, func() (*Shell, error) {
		t.Fatal("createShell called when at cap with no idle extra")
		return nil, nil
	})
	if _, err := acquireShell(4, false); err == nil || !strings.Contains(err.Error(), "Too many terminal sessions") {
		t.Fatalf("acquireShell error = %v, want too many sessions", err)
	}
}

func TestAcquireShellEvictsIdleExtraAtCap(t *testing.T) {
	idle2 := fakeShell(time.Hour, false, false)
	created := fakeShell(time.Minute, true, false)
	withShells(t, map[int]*Shell{
		0: fakeShell(time.Hour, true, false),
		1: fakeShell(time.Hour, true, false),
		2: idle2,
		3: fakeShell(time.Hour, true, false),
	}, func() (*Shell, error) { return created, nil })
	got, err := acquireShell(4, false)
	if err != nil || got != created {
		t.Fatalf("acquireShell = %p, %v; want created %p", got, err, created)
	}
	shellsMu.Lock()
	_, has2 := shells[2]
	_, has4 := shells[4]
	n := len(shells)
	shellsMu.Unlock()
	if has2 || !has4 || n != 4 {
		t.Fatalf("shells after evict: has2=%v has4=%v len=%d", has2, has4, n)
	}
	if !idle2.closed.Load() {
		t.Fatal("idle extra shell was not closed")
	}
}

func TestAcquireShellReusesExisting(t *testing.T) {
	existing := fakeShell(time.Hour, false, false)
	withShells(t, map[int]*Shell{0: existing}, func() (*Shell, error) {
		t.Fatal("createShell called for an existing session")
		return nil, nil
	})
	got, err := acquireShell(0, false)
	if err != nil || got != existing {
		t.Fatalf("acquireShell = %p, %v; want existing %p", got, err, existing)
	}
}

func TestCloseIdleExtraSessionsKeepsDefaultAndRunning(t *testing.T) {
	shellsMu.Lock()
	prev := shells
	s0 := fakeShell(time.Hour, false, false)
	s1 := fakeShell(time.Hour, false, false)
	s2 := fakeShell(time.Minute, true, false)
	s3 := fakeShell(time.Minute, false, true)
	shells = map[int]*Shell{0: s0, 1: s1, 2: s2, 3: s3}
	shellsMu.Unlock()

	closeIdleExtraSessions()

	shellsMu.Lock()
	_, has0 := shells[0]
	_, has1 := shells[1]
	_, has2 := shells[2]
	_, has3 := shells[3]
	shells = prev
	shellsMu.Unlock()

	if !has0 || has1 || !has2 || !has3 {
		t.Fatalf("remaining: has0=%v has1=%v has2=%v has3=%v", has0, has1, has2, has3)
	}
	if !s1.closed.Load() {
		t.Fatal("idle extra session was not closed")
	}
	if s0.closed.Load() || s2.closed.Load() || s3.closed.Load() {
		t.Fatal("default or running session was closed")
	}
}
