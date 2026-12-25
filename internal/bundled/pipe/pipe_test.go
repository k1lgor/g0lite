package pipe

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/sessionipc"
	"github.com/k1lgor/g0lite/internal/tool"
	"github.com/k1lgor/g0lite/internal/ui"
)

func TestCheckWritesMarker(t *testing.T) {
	Reset()
	defer Reset()
	dir := t.TempDir()
	f, err := os.CreateTemp(dir, "stdout-*")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	oldMidline, oldMarked := ui.Midline, ui.Marked
	os.Stdout = f
	defer func() {
		os.Stdout = old
		ui.Midline, ui.Marked = oldMidline, oldMarked
		_ = f.Close()
	}()
	code, err := pipeCommand("--check")
	if err != nil || code != 0 {
		t.Fatalf("pipeCommand(--check) = %d, %v", code, err)
	}
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(f); err != nil {
		t.Fatal(err)
	}
	if got := buf.String(); got != "g0lite pipe 1\n" {
		t.Fatalf("output = %q, want %q", got, "g0lite pipe 1\n")
	}
}

func TestPipeRejectsWithoutIsolation(t *testing.T) {
	Reset()
	defer Reset()
	chat.Reset()
	if ui.StdinIsTTY() {
		t.Skip("stdin is a terminal")
	}
	code, err := pipeCommand("")
	if err == nil || code != 1 {
		t.Fatalf("pipeCommand = %d, %v, want error", code, err)
	}
	if err.Error() != "Use --isolated [resume <id>] pipe with piped input" {
		t.Fatalf("error = %q", err.Error())
	}
}

func TestOutputHooks(t *testing.T) {
	Reset()
	defer Reset()
	var buf bytes.Buffer
	s := &sink{w: &buf}
	setSink(s)
	defer setSink(nil)

	streamed(&hook.Call{Args: []any{"On it."}})
	said(&hook.Call{Args: []any{"On it."}})
	started(&hook.Call{Result: &tool.Step{Text: "echo hi"}})
	said(&hook.Call{Args: []any{"line\nwith \"quotes\""}})

	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("lines = %#v", buf.String())
	}
	want := []map[string]string{
		{"delta": "On it."},
		{"assistant": "On it."},
		{"tool": "echo hi"},
		{"assistant": "line\nwith \"quotes\""},
	}
	for i, line := range lines {
		msg, err := jsonv.ParseObject(line, "event")
		if err != nil {
			t.Fatalf("line %d: %v", i, err)
		}
		if len(msg) != 1 {
			t.Fatalf("line %d = %#v", i, msg)
		}
		for key, value := range want[i] {
			if msg[key] != value {
				t.Fatalf("line %d %s = %#v, want %q", i, key, msg[key], value)
			}
		}
	}
}

func TestOutputHooksInactive(t *testing.T) {
	Reset()
	defer Reset()
	streamed(&hook.Call{Args: []any{"x"}})
	said(&hook.Call{Args: []any{"x"}})
	started(&hook.Call{Result: &tool.Step{Text: "x"}})

	var buf bytes.Buffer
	s := &sink{w: &buf}
	setSink(s)
	streamed(&hook.Call{Args: []any{"x"}})
	setSink(nil) // closes s
	s.write(map[string]any{"delta": "late"})
	write(map[string]any{"delta": "later"})
	if got := buf.String(); got != "{\"delta\":\"x\"}\n" {
		t.Fatalf("output = %q", got)
	}
}

func TestSuppressedHook(t *testing.T) {
	Reset()
	defer Reset()
	c := &hook.Call{}
	suppressed(c)
	if c.HasResult {
		t.Fatal("suppressed acted while inactive")
	}
	s := &sink{w: &bytes.Buffer{}}
	setSink(s)
	defer setSink(nil)
	c = &hook.Call{}
	suppressed(c)
	if !c.HasResult || c.Result != nil {
		t.Fatal("suppressed did not set a nil result while active")
	}
}

func TestReadRequests(t *testing.T) {
	input := "{\"message\":\"hi\"}\nnot json\n{\"command\":\"/x\"}\n"
	lines := make(chan pipeRequest, 4)
	stop := make(chan struct{})
	defer close(stop)
	go readRequests(strings.NewReader(input), lines, stop)
	var items []pipeRequest
	for item := range lines {
		items = append(items, item)
	}
	if len(items) != 2 {
		t.Fatalf("items = %#v, want 2", items)
	}
	if items[0].err != nil || items[0].msg["message"] != "hi" {
		t.Fatalf("first item = %#v", items[0])
	}
	if items[1].err == nil || !errors.Is(items[1].err, sessionipc.ErrInvalidMessage) {
		t.Fatalf("second item error = %v, want ErrInvalidMessage", items[1].err)
	}
}

func TestReadRequestsEOF(t *testing.T) {
	lines := make(chan pipeRequest, 4)
	stop := make(chan struct{})
	defer close(stop)
	go readRequests(strings.NewReader("{\"command\":\"/x\"}\n"), lines, stop)
	var items []pipeRequest
	for item := range lines {
		items = append(items, item)
	}
	if len(items) != 1 || items[0].msg["command"] != "/x" {
		t.Fatalf("items = %#v", items)
	}
}
