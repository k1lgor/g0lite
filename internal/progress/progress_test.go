package progress

import (
	"strings"
	"testing"
	"time"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/tool"
	"github.com/k1lgor/g0lite/internal/ui"
)

func plain(s string) string {
	s = strings.ReplaceAll(s, ui.CUT, "")
	return ui.MARK.ReplaceAllString(s, "")
}

func TestMarkIconStatuses(t *testing.T) {
	ok, bad := true, false
	now := time.Now()
	took := time.Second
	cases := []struct {
		name string
		step *tool.Step
		want string
	}{
		{"running", &tool.Step{Tool: "terminal", Began: now}, "◐"},
		{"success", &tool.Step{Tool: "terminal", Began: now, Took: &took, OK: &ok}, "✔"},
		{"failure", &tool.Step{Tool: "terminal", Began: now, Took: &took, OK: &bad}, "✖"},
		{"ongoing", &tool.Step{Tool: "terminal", Began: now, Took: &took}, "◌"},
	}
	for _, tc := range cases {
		if got := markIcon(tc.step); got != tc.want {
			t.Errorf("%s mark = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestRowStrToolNameAndDuration(t *testing.T) {
	Reset()
	defer Reset()
	ok := true
	took := 300 * time.Millisecond
	step := &tool.Step{Tool: "terminal", Text: "echo hi", Began: time.Now(), Took: &took, OK: &ok}
	got := plain(rowStr(step))
	if !strings.Contains(got, "✔ terminal  echo hi") {
		t.Fatalf("rowStr = %q", got)
	}
	if !strings.Contains(got, "0.3s") {
		t.Fatalf("rowStr missing duration: %q", got)
	}
	if !strings.Contains(got, "  echo hi") || !strings.Contains(got, "0.3s") {
		t.Fatalf("rowStr content = %q", got)
	}
}

func TestPreviewLines(t *testing.T) {
	Reset()
	defer Reset()
	ok := true
	start := time.Now()
	long := "line1\nline2\nline3\nline4\nline5\nline6\nline7"
	step := &tool.Step{Tool: "terminal", Output: long, OK: &ok, Began: start}
	rows := previewLines(step)
	if len(rows) != 5 {
		t.Fatalf("preview rows = %d: %#v", len(rows), rows)
	}
	got := plain(strings.Join(rows, "\n"))
	for i, want := range []string{"  │ line1", "  │ line2", "  │ line3", "  │ line4", "  └ … 3 more lines · exit 0"} {
		if !strings.Contains(got, want) {
			t.Errorf("row %d missing %q in %q", i, want, got)
		}
	}
	if strings.Contains(got, "line5") {
		t.Fatalf("preview should hide fifth line when truncated: %q", got)
	}

	short := &tool.Step{Tool: "terminal", Output: "one\ntwo\nthree", OK: &ok, Began: start}
	rows = previewLines(short)
	got = plain(strings.Join(rows, "\n"))
	if len(rows) != 3 || !strings.Contains(got, "  ├ one") || !strings.Contains(got, "  ├ two") || !strings.Contains(got, "  └ three") {
		t.Fatalf("short preview = %#v", rows)
	}
	if strings.Contains(got, "exit 0") {
		t.Fatalf("short preview should not have a footer: %q", got)
	}

	bad := false
	fail := &tool.Step{Tool: "terminal", Output: long + "\n[exit code 2]", OK: &bad, Began: start}
	rows = previewLines(fail)
	got = plain(strings.Join(rows, "\n"))
	if !strings.Contains(got, "  └ … 4 more lines · exit 2") {
		t.Fatalf("failed preview footer = %q", got)
	}

	ongoing := &tool.Step{Tool: "terminal", Output: long, Began: start}
	rows = previewLines(ongoing)
	got = plain(strings.Join(rows, "\n"))
	if !strings.Contains(got, "· still running") {
		t.Fatalf("ongoing preview footer = %q", got)
	}
}

func TestOutputRole(t *testing.T) {
	if got := outputRole("Error: boom"); got != "error" {
		t.Fatalf("error role = %q", got)
	}
	if got := outputRole("warning: slow"); got != "warning" {
		t.Fatalf("warning role = %q", got)
	}
	if got := outputRole("all good"); got != "muted" {
		t.Fatalf("normal role = %q", got)
	}
}

func TestCompactLines(t *testing.T) {
	Reset()
	defer Reset()
	ok := true
	now := time.Now()
	took := 300 * time.Millisecond
	took2 := 500 * time.Millisecond
	rows := compactLines([]*tool.Step{{Tool: "terminal", Began: now, Took: &took, OK: &ok}}, 78)
	if len(rows) != 1 || !strings.HasPrefix(plain(rows[0]), "tools  ✔ · ") {
		t.Fatalf("single compact = %#v", rows)
	}
	rows = compactLines([]*tool.Step{
		{Tool: "terminal", Began: now, Took: &took, OK: &ok},
		{Tool: "goal", Began: now, Took: &took2, OK: &ok},
	}, 78)
	got := plain(rows[0])
	if !strings.HasPrefix(got, "tools  ✔ ✔ · ") {
		t.Fatalf("multi compact = %#v", rows)
	}
	running := compactLines([]*tool.Step{{Tool: "terminal", Began: now.Add(-2 * time.Second)}}, 78)
	got = plain(running[0])
	if !strings.HasPrefix(got, "tools  ◐ · ") {
		t.Fatalf("running compact = %#v", rows)
	}
	bad := false
	failed := compactLines([]*tool.Step{{Tool: "terminal", Began: now, Took: &took, OK: &bad}}, 78)
	if !strings.Contains(plain(failed[0]), "✖") {
		t.Fatalf("failed compact = %#v", failed)
	}
}

func TestStepUnderHookRowsAndFinish(t *testing.T) {
	oldHome, oldRoot := config.Home, config.Root
	config.ResetState()
	config.SetDirs(t.TempDir(), t.TempDir())
	hook.Reset()
	Reset()
	hook.After("extensions.progress.under", 0, func(c *hook.Call) {
		step, _ := c.Args[0].(*tool.Step)
		if step == nil || step.Tool != "subagent" {
			return
		}
		rows, _ := c.Result.([]string)
		c.SetResult(append(rows, "  ├ ✔ auth: done", "  └ ◐ plugins: working"))
	})
	var wrote []string
	hook.Before("core.ui.write", -1000, func(c *hook.Call) {
		if s, ok := c.Args[0].(string); ok {
			wrote = append(wrote, s)
		}
		c.SetResult(nil)
	})
	t.Cleanup(func() {
		Reset()
		hook.Reset()
		config.ResetState()
		config.SetDirs(oldHome, oldRoot)
	})
	if err := config.Save(map[string]any{"verbosity": "preview"}, false); err != nil {
		t.Fatal(err)
	}
	step := &tool.Step{Tool: "subagent", Text: "2 tasks", Output: "output line one\noutput line two", Began: time.Now(), Extras: map[string]any{}}
	mu.Lock()
	ticker = true
	doing = "Working"
	steps = []*tool.Step{step}
	together = [2]int{1, 0}
	mu.Unlock()
	if got := stepUnder(step); len(got) != 2 || !strings.Contains(got[0], "auth") {
		t.Fatalf("stepUnder = %#v", got)
	}
	live := strings.Join(rows(), "\n")
	for _, want := range []string{"2 tasks", "  ├ ✔ auth: done", "  └ ◐ plugins: working"} {
		if !strings.Contains(live, want) {
			t.Fatalf("live rows missing %q:\n%s", want, live)
		}
	}
	ok := true
	finishStep(step, &ok)
	all := plain(strings.Join(wrote, "\n"))
	for _, want := range []string{"2 tasks", "  ├ ✔ auth: done", "  └ ◐ plugins: working"} {
		if !strings.Contains(all, want) {
			t.Fatalf("finished output missing %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "output line one") {
		t.Fatalf("preview output should be replaced by under rows:\n%s", all)
	}
}

func TestLineFactsAndTools(t *testing.T) {
	Reset()
	defer Reset()
	mu.Lock()
	started = mono() - 2
	modelName = "mock-model"
	doing = ""
	tokens = [3]int64{1, 5, 3}
	mu.Unlock()
	live := plain(line("Working", false, []string{"terminal"}))
	for _, want := range []string{"Working...", "mock-model", "terminal", " · ", "↻1", "↑5 ↓3"} {
		if !strings.Contains(live, want) {
			t.Errorf("live line missing %q: %q", want, live)
		}
	}
	done := plain(line("Done", true, nil))
	for _, want := range []string{"✔ Done", " · ", "mock-model", "↻1"} {
		if !strings.Contains(done, want) {
			t.Errorf("done line missing %q: %q", want, done)
		}
	}
	if strings.TrimSpace(plain(line("Done", true, nil))) == "" {
		t.Fatal("empty done line")
	}
}
