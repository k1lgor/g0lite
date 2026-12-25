package sessionstate

import (
	"sync"
	"testing"
)

func TestCaptureIsPerGoroutine(t *testing.T) {
	ResetForTest()
	b := Begin()
	Append("a")
	Append("b")
	if !Captured() {
		t.Fatal("should be captured")
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if Captured() {
			t.Error("other goroutine should not be captured")
		}
		Append("ignored")
	}()
	wg.Wait()
	out := End(b)
	if out != "ab" {
		t.Fatalf("captured = %q", out)
	}
	if Captured() {
		t.Fatal("capture should end")
	}
}

func TestSessionFlags(t *testing.T) {
	SetServerActive(true)
	SetSessionActive(true)
	if !ServerActive() || !SessionActive() {
		t.Fatal("flags not set")
	}
	SetServerActive(false)
	SetSessionActive(false)
	if ServerActive() || SessionActive() {
		t.Fatal("flags not cleared")
	}
}
