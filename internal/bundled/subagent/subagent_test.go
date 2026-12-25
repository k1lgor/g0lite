package subagent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/tool"
	"github.com/k1lgor/g0lite/internal/ui"
)

func writePrompt(t *testing.T, root, name, text string) {
	t.Helper()
	dir := filepath.Join(root, "prompts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) string {
	t.Helper()
	oldHome, oldRoot := config.Home, config.Root
	home := filepath.Join(t.TempDir(), "home", ".g0lite")
	root := t.TempDir()
	hook.Reset()
	resetForTest()
	config.ResetState()
	config.SetDirs(home, root)
	writePrompt(t, root, "subagent", "Delegate carefully.")
	writePrompt(t, root, "subagent-tool", "Run subtasks.")
	writePrompt(t, root, "subagent-child", "Scope: {scope}\nMUST NOT touch outside.")
	Register()
	t.Cleanup(func() {
		hook.Reset()
		resetForTest()
		config.ResetState()
		config.SetDirs(oldHome, oldRoot)
	})
	return root
}

func TestParseTasksValidation(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing", map[string]any{}, "requires tasks"},
		{"not list", map[string]any{"tasks": "x"}, "must be a JSON array"},
		{"empty", map[string]any{"tasks": []any{}}, "at least 1 task"},
		{"too many", map[string]any{"tasks": []any{
			map[string]any{"title": "a", "prompt": "p"},
			map[string]any{"title": "b", "prompt": "p"},
			map[string]any{"title": "c", "prompt": "p"},
			map[string]any{"title": "d", "prompt": "p"},
		}}, "at most 3 tasks"},
		{"bad item", map[string]any{"tasks": []any{"x"}}, "must be an object"},
		{"no prompt", map[string]any{"tasks": []any{map[string]any{"title": "a"}}}, "needs a prompt"},
		{"absolute", map[string]any{"tasks": []any{map[string]any{"title": "a", "prompt": "p", "write": []any{"/etc/passwd"}}}}, "relative"},
		{"drive", map[string]any{"tasks": []any{map[string]any{"title": "a", "prompt": "p", "write": []any{"C:\\x"}}}}, "relative"},
		{"parent", map[string]any{"tasks": []any{map[string]any{"title": "a", "prompt": "p", "write": []any{"../x"}}}}, "inside the working folder"},
		{"glob", map[string]any{"tasks": []any{map[string]any{"title": "a", "prompt": "p", "write": []any{"src/*.go"}}}}, "not a glob"},
		{"bad write type", map[string]any{"tasks": []any{map[string]any{"title": "a", "prompt": "p", "write": []any{3}}}}, "path string"},
		{"overlap same", map[string]any{"tasks": []any{
			map[string]any{"title": "a", "prompt": "p", "write": []any{"internal/auth/"}},
			map[string]any{"title": "b", "prompt": "p", "write": []any{"internal/auth/login.go"}},
		}}, `write scopes overlap: "internal/auth" is in both "a" and "b"`},
		{"overlap prefix", map[string]any{"tasks": []any{
			map[string]any{"title": "a", "prompt": "p", "write": []any{"internal/auth"}},
			map[string]any{"title": "b", "prompt": "p", "write": []any{`internal/auth\`}},
		}}, "write scopes overlap"},
	}
	for _, tc := range cases {
		_, err := parseTasks(tc.args)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err = %v, want containing %q", tc.name, err, tc.want)
		}
	}
}

func TestParseTasksValid(t *testing.T) {
	tasks, err := parseTasks(map[string]any{"tasks": []any{
		map[string]any{"title": "auth", "prompt": "inspect auth", "write": []any{"internal/auth/", "internal/auth/", `docs\auth.md`}},
		map[string]any{"prompt": "first line\nsecond line"},
		map[string]any{"title": "plugins", "prompt": "review plugins", "write": []any{"internal/plugins/"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 3 {
		t.Fatalf("tasks = %d, want 3", len(tasks))
	}
	if strings.Join(tasks[0].Scopes, ",") != "internal/auth,docs/auth.md" {
		t.Fatalf("scopes = %#v", tasks[0].Scopes)
	}
	if tasks[1].Title != "first line" || tasks[1].Scopes != nil {
		t.Fatalf("fallback task = %#v", tasks[1])
	}
}

func TestScopeHelpers(t *testing.T) {
	if !overlaps("internal/auth", "internal/auth/login.go") || !overlaps("a", "a") {
		t.Fatal("expected overlap")
	}
	if overlaps("internal/auth", "internal/auth2") || overlaps("internal/auth", "internal/auth-x/y.go") {
		t.Fatal("unexpected overlap")
	}
	if !within("internal/auth/login.go", "internal/auth") || within("internal/auth2", "internal/auth") {
		t.Fatal("within mismatch")
	}
	if got := parsePorcelainZ([]byte("?? a/b.txt\x00 M c.go\x00R  new.go\x00old.go\x00")); strings.Join(got, ",") != "a/b.txt,c.go,new.go,old.go" {
		t.Fatalf("parsePorcelainZ = %#v", got)
	}
}

func TestPromptSectionTitleAndChildMessage(t *testing.T) {
	setup(t)
	res, err := hook.Do("extensions.agent.sections", nil, func(c *hook.Call) error {
		c.SetResult(map[string]string{})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if parts, _ := res.(map[string]string); parts["subagent"] != "Delegate carefully." {
		t.Fatalf("subagent section = %#v", parts["subagent"])
	}
	if got := tool.Title("subagent", map[string]any{"tasks": []any{map[string]any{}, map[string]any{}}}); got != "2 tasks" {
		t.Fatalf("title = %q", got)
	}
	if got := tool.Title("subagent", map[string]any{"tasks": []any{map[string]any{}}}); got != "1 task" {
		t.Fatalf("title = %q", got)
	}
	msg := childMessage(taskSpec{Title: "auth", Prompt: "inspect auth", Scopes: []string{"internal/auth"}})
	if !strings.Contains(msg, "Scope: internal/auth") || !strings.Contains(msg, "MUST NOT touch outside.") ||
		!strings.Contains(msg, "Task title: auth") || !strings.Contains(msg, "inspect auth") {
		t.Fatalf("child message = %q", msg)
	}
	ro := childMessage(taskSpec{Title: "ro", Prompt: "look"})
	if !strings.Contains(ro, "Scope: none - READ-ONLY") {
		t.Fatalf("read-only child message = %q", ro)
	}
}

func TestChildEnvAndGuard(t *testing.T) {
	setup(t)
	t.Setenv("G0LITE_SESSION", "abc")
	t.Setenv(childEnvVar, "0")
	env := childEnv()
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "G0LITE_SESSION=") {
		t.Fatalf("G0LITE_SESSION leaked: %v", env)
	}
	if !strings.Contains(joined, childEnvVar+"=1") {
		t.Fatalf("child marker missing: %v", env)
	}
	hook.Reset()
	resetForTest()
	t.Setenv(childEnvVar, "1")
	Register()
	mu.Lock()
	reg := registered
	mu.Unlock()
	if reg {
		t.Fatal("Register registered in a child process")
	}
}

func TestRunCombinesResults(t *testing.T) {
	setup(t)
	t.Chdir(t.TempDir())
	old := runTask
	defer func() { runTask = old }()
	runTask = func(ctx context.Context, cwd string, spec taskSpec, _ updateFn) childResult {
		return childResult{Title: spec.Title, Session: "s-" + spec.Title, Answer: "answer " + spec.Title, OK: true}
	}
	res, err := runSubagent(context.Background(), map[string]any{"tasks": []any{
		map[string]any{"title": "auth", "prompt": "p1"},
		map[string]any{"title": "plugins", "prompt": "p2"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res.OK == nil || !*res.OK {
		t.Fatalf("OK = %v, text=%s", res.OK, res.Text)
	}
	for _, want := range []string{
		"Subagent results (2/2 ok)",
		"== 1. auth (session s-auth) ==",
		"answer auth",
		"== 2. plugins (session s-plugins) ==",
		"answer plugins",
		"Synthesize these results",
	} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("combined result missing %q:\n%s", want, res.Text)
		}
	}
	if strings.Contains(res.Text, "Scope check") {
		t.Fatalf("scope check should be skipped outside git:\n%s", res.Text)
	}
}

func TestRunFailureAndTruncation(t *testing.T) {
	setup(t)
	t.Chdir(t.TempDir())
	old := runTask
	defer func() { runTask = old }()
	long := strings.Repeat("x", perTaskLimit+100)
	runTask = func(ctx context.Context, cwd string, spec taskSpec, _ updateFn) childResult {
		if spec.Title == "bad" {
			return childResult{Title: spec.Title, Err: "boom\nline2", OK: false}
		}
		return childResult{Title: spec.Title, Session: "sess1", Answer: long, OK: true}
	}
	res, err := runSubagent(context.Background(), map[string]any{"tasks": []any{
		map[string]any{"title": "bad", "prompt": "p1"},
		map[string]any{"title": "long", "prompt": "p2"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res.OK == nil || *res.OK {
		t.Fatal("expected overall failure")
	}
	for _, want := range []string{
		"Subagent results (1/2 ok, 1 failed)",
		"== 1. bad — FAILED: boom line2 ==",
		"== 2. long (session sess1) ==",
		"truncated; full reply in session sess1",
	} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("combined result missing %q:\n%s", want, res.Text)
		}
	}
}

func TestRunConcurrencyCap(t *testing.T) {
	setup(t)
	config.Save(map[string]any{"subagents": map[string]any{"max": 2}}, false)
	resetForTest()
	hook.Reset()
	Register()
	t.Chdir(t.TempDir())
	old := runTask
	defer func() { runTask = old }()
	var active, peak int32
	runTask = func(ctx context.Context, cwd string, spec taskSpec, _ updateFn) childResult {
		n := atomic.AddInt32(&active, 1)
		for {
			p := atomic.LoadInt32(&peak)
			if n <= p || atomic.CompareAndSwapInt32(&peak, p, n) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		atomic.AddInt32(&active, -1)
		return childResult{Title: spec.Title, Answer: "ok", OK: true}
	}
	// Two concurrent subagent calls of two tasks each: four tasks total, but
	// the process-wide cap of 2 keeps at most two children running at once.
	var wg sync.WaitGroup
	results := make([]tool.Result, 2)
	errs := make([]error, 2)
	for k := 0; k < 2; k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			base := k * 2
			results[k], errs[k] = runSubagent(context.Background(), map[string]any{"tasks": []any{
				map[string]any{"title": fmt.Sprintf("t%d", base+1), "prompt": "p"},
				map[string]any{"title": fmt.Sprintf("t%d", base+2), "prompt": "p"},
			}})
		}(k)
	}
	wg.Wait()
	for k := 0; k < 2; k++ {
		if errs[k] != nil {
			t.Fatal(errs[k])
		}
		if results[k].OK == nil || !*results[k].OK {
			t.Fatalf("run %d failed: %s", k, results[k].Text)
		}
		if !strings.Contains(results[k].Text, "2/2 ok") {
			t.Fatalf("result %d = %s", k, results[k].Text)
		}
	}
	if p := atomic.LoadInt32(&peak); p > 2 {
		t.Fatalf("peak concurrency = %d, want <= 2", p)
	}
}

func TestConfiguredMaxAllowsFive(t *testing.T) {
	root := setup(t)
	config.Save(map[string]any{"subagents": map[string]any{"max": 5}}, false)
	if got := maxConcurrent(); got != 5 {
		t.Fatalf("maxConcurrent = %d, want 5", got)
	}
	tasks5 := make([]any, 5)
	for i := range tasks5 {
		tasks5[i] = map[string]any{"title": fmt.Sprintf("t%d", i+1), "prompt": "p"}
	}
	parsed, err := parseTasks(map[string]any{"tasks": tasks5})
	if err != nil || len(parsed) != 5 {
		t.Fatalf("parseTasks 5 = %d, %v", len(parsed), err)
	}
	if _, err := parseTasks(map[string]any{"tasks": append(tasks5, map[string]any{"title": "t6", "prompt": "p"})}); err == nil || !strings.Contains(err.Error(), "at most 5 tasks") {
		t.Fatalf("parseTasks 6 error = %v", err)
	}
	params := parameters(maxConcurrent())
	props, _ := params["properties"].(map[string]any)
	tasks, _ := props["tasks"].(map[string]any)
	if n, ok := jsonv.AsInt(tasks["maxItems"]); !ok || n != 5 {
		t.Fatalf("schema maxItems = %#v", tasks["maxItems"])
	}
	writePrompt(t, root, "subagent", "Use up to {max} subagents.")
	res, err := hook.Do("extensions.agent.sections", nil, func(c *hook.Call) error {
		c.SetResult(map[string]string{})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if parts, _ := res.(map[string]string); parts["subagent"] != "Use up to 5 subagents." {
		t.Fatalf("section = %q", parts["subagent"])
	}
	config.Save(map[string]any{"subagents": map[string]any{"max": 99}}, false)
	if got := maxConcurrent(); got != hardMax {
		t.Fatalf("clamped max = %d, want %d", got, hardMax)
	}
}

func TestGitScopeCheckWarnsOutsideScope(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	setup(t)
	repo := t.TempDir()
	t.Chdir(repo)
	if out, err := exec.Command("git", "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}
	old := runTask
	defer func() { runTask = old }()
	runTask = func(ctx context.Context, cwd string, spec taskSpec, _ updateFn) childResult {
		if len(spec.Scopes) > 0 {
			_ = os.MkdirAll(filepath.Join(cwd, "inside"), 0o755)
			_ = os.WriteFile(filepath.Join(cwd, "inside", "ok.txt"), []byte("ok"), 0o644)
		} else {
			_ = os.MkdirAll(filepath.Join(cwd, "outside"), 0o755)
			_ = os.WriteFile(filepath.Join(cwd, "outside", "leak.txt"), []byte("leak"), 0o644)
		}
		return childResult{Title: spec.Title, Answer: "done", OK: true}
	}
	res, err := runSubagent(context.Background(), map[string]any{"tasks": []any{
		map[string]any{"title": "editor", "prompt": "p", "write": []any{"inside/"}},
		map[string]any{"title": "reader", "prompt": "p"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, "Scope check: WARNING") || !strings.Contains(res.Text, "outside/leak.txt") {
		t.Fatalf("missing outside-scope warning:\n%s", res.Text)
	}
	if strings.Contains(res.Text, "inside/ok.txt") {
		t.Fatalf("in-scope file was warned about:\n%s", res.Text)
	}
}

func plainLine(s string) string {
	return strings.ReplaceAll(s, ui.CUT, "")
}

func TestStatusLinesTreeAndIcons(t *testing.T) {
	tasks := []taskSpec{{Title: "auth"}, {Title: "sessions"}, {Title: "plugins"}}
	st := newRunStatus(tasks)
	st.set(0, stateFailed, "panic: boom")
	st.set(1, stateRunning, "go test ./...")
	lines := statusLines(tasks, st.snapshot(), 80)
	if len(lines) != 3 {
		t.Fatalf("lines = %d", len(lines))
	}
	got := []string{plainLine(lines[0]), plainLine(lines[1]), plainLine(lines[2])}
	if !strings.HasPrefix(got[0], "  ├ ✖ auth: panic: boom") {
		t.Fatalf("failed row = %q", got[0])
	}
	if !strings.HasPrefix(got[1], "  ├ ◐ sessions: go test ./...") {
		t.Fatalf("running row = %q", got[1])
	}
	if !strings.HasPrefix(got[2], "  └ ◌ plugins: queued") {
		t.Fatalf("waiting row = %q", got[2])
	}
	st.set(2, stateOK, "first line\nsecond line")
	lines = statusLines(tasks, st.snapshot(), 80)
	if last := plainLine(lines[2]); !strings.HasPrefix(last, "  └ ✔ plugins: first line") {
		t.Fatalf("ok row = %q", last)
	}
	// Long detail is cut to the width, with an ellipsis.
	narrow := statusLines(tasks, st.snapshot(), 24)
	if len([]rune(plainLine(narrow[2]))) > 24 {
		t.Fatalf("narrow row longer than width: %q", plainLine(narrow[2]))
	}
}

func TestUnderRowsHookAndCleanup(t *testing.T) {
	setup(t)
	tasks := []taskSpec{{Title: "auth"}, {Title: "plugins"}}
	st := newRunStatus(tasks)
	st.set(0, stateRunning, "")
	st.set(1, stateOK, "done")
	step := &tool.Step{Tool: "subagent", Text: "2 tasks", Extras: map[string]any{}}
	registerRun(step, tasks, st)
	res, err := hook.Do("extensions.progress.under", []any{step, 80}, func(c *hook.Call) error {
		c.SetResult([]string{})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := res.([]string)
	joined := plainLine(strings.Join(rows, "\n"))
	if len(rows) != 2 || !strings.Contains(joined, "├ ◐ auth") || !strings.Contains(joined, "└ ✔ plugins: done") {
		t.Fatalf("under rows = %#v", rows)
	}
	other := &tool.Step{Tool: "terminal", Text: "echo"}
	res, _ = hook.Do("extensions.progress.under", []any{other, 80}, func(c *hook.Call) error {
		c.SetResult([]string{})
		return nil
	})
	if rows, _ := res.([]string); len(rows) != 0 {
		t.Fatalf("non-subagent step got rows: %#v", rows)
	}
	// The finish hook (order 1) removes the state after progress printed it.
	_, _ = hook.Do("extensions.tools.finish", []any{step, tool.BoolPtr(true)}, func(c *hook.Call) error {
		return nil
	})
	if lookupRun(step) != nil {
		t.Fatal("run state was not cleaned up on finish")
	}
}

func TestRunUpdatesStepStatus(t *testing.T) {
	setup(t)
	t.Chdir(t.TempDir())
	old := runTask
	defer func() { runTask = old }()
	var liveState, liveDetail string
	runTask = func(ctx context.Context, cwd string, spec taskSpec, update updateFn) childResult {
		update(stateRunning, "terminal: go test")
		liveState, liveDetail = stateRunning, "terminal: go test"
		return childResult{Title: spec.Title, Answer: "first line\nsecond line", OK: true}
	}
	step := &tool.Step{Tool: "subagent", Text: "1 task", Extras: map[string]any{}}
	res, err := runSubagent(tool.WithStep(context.Background(), step), map[string]any{"tasks": []any{
		map[string]any{"title": "auth", "prompt": "p"},
	}})
	if err != nil || res.OK == nil || !*res.OK {
		t.Fatalf("run failed: %v %s", err, res.Text)
	}
	if liveState != stateRunning || liveDetail != "terminal: go test" {
		t.Fatalf("update args = %q %q", liveState, liveDetail)
	}
	entry := lookupRun(step)
	if entry == nil || entry.status == nil {
		t.Fatal("run status not registered for step")
	}
	rows := entry.status.snapshot()
	if len(rows) != 1 || rows[0].State != stateOK || rows[0].Detail != "first line" {
		t.Fatalf("final status = %#v", rows)
	}
}

func TestGitScopeCheckClean(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	setup(t)
	repo := t.TempDir()
	t.Chdir(repo)
	if out, err := exec.Command("git", "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}
	old := runTask
	defer func() { runTask = old }()
	runTask = func(ctx context.Context, cwd string, spec taskSpec, _ updateFn) childResult {
		_ = os.MkdirAll(filepath.Join(cwd, "inside"), 0o755)
		_ = os.WriteFile(filepath.Join(cwd, "inside", "ok.txt"), []byte("ok"), 0o644)
		return childResult{Title: spec.Title, Answer: "done", OK: true}
	}
	res, err := runSubagent(context.Background(), map[string]any{"tasks": []any{
		map[string]any{"title": "editor", "prompt": "p", "write": []any{"inside/"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, "Scope check: no writes outside declared scopes.") {
		t.Fatalf("missing clean scope check:\n%s", res.Text)
	}
}
