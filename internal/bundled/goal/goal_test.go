package goal

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/k1lgor/g0lite/internal/agent"
	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/statusline"
	"github.com/k1lgor/g0lite/internal/steer"
	"github.com/k1lgor/g0lite/internal/wait"
)

func setup(t *testing.T) {
	t.Helper()
	oldHome, oldRoot := config.Home, config.Root
	oldLocal := agent.IsLocal
	home := filepath.Join(t.TempDir(), "home", ".g0lite")
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "prompts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "prompts", "goal.md"), []byte("Work: {goal}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hook.Reset()
	resetForTest()
	config.ResetState()
	config.SetDirs(home, root)
	agent.Reset()
	chat.Reset()
	steer.Reset()
	wait.Reset()
	agent.IsLocal = nil
	t.Cleanup(func() {
		hook.Reset()
		resetForTest()
		agent.Reset()
		chat.Reset()
		steer.Reset()
		wait.Reset()
		config.ResetState()
		config.SetDirs(oldHome, oldRoot)
		agent.IsLocal = oldLocal
	})
}

func openChat(t *testing.T) {
	t.Helper()
	if _, err := chat.New(""); err != nil {
		t.Fatalf("chat.New: %v", err)
	}
}

func captureUI() *[]string {
	writes := []string{}
	hook.Before("core.ui.write", -1000, func(c *hook.Call) {
		if s, ok := c.Args[0].(string); ok {
			writes = append(writes, s)
		}
		c.SetResult(nil)
	})
	return &writes
}

// noTurn keeps kernel.Answer from starting a real turn and reports the prompt
// it would have answered.
func noTurn() <-chan string {
	ch := make(chan string, 4)
	hook.Before("core.kernel.answer", -1000, func(c *hook.Call) {
		text, _ := c.Args[0].(string)
		ch <- text
		c.SetResult(nil)
	})
	return ch
}

func expectPrompt(t *testing.T, ch <-chan string) string {
	t.Helper()
	select {
	case s := <-ch:
		return s
	case <-time.After(2 * time.Second):
		t.Fatal("no turn prompt was started")
		return ""
	}
}

func expectNoPrompt(t *testing.T, ch <-chan string) {
	t.Helper()
	select {
	case s := <-ch:
		t.Fatalf("unexpected turn prompt %q", s)
	case <-time.After(30 * time.Millisecond):
	}
}

func TestGoalStateAndPut(t *testing.T) {
	setup(t)
	openChat(t)
	captureUI()
	if len(Goal()) != 0 || Describe() != "No goal" {
		t.Fatalf("fresh chat goal = %#v, describe = %q", Goal(), Describe())
	}
	Put("active", "build it")
	g := Goal()
	if g["text"] != "build it" || g["state"] != "active" {
		t.Fatalf("goal = %#v", g)
	}
	Put("paused", "")
	g = Goal()
	if g["text"] != "build it" || g["state"] != "paused" {
		t.Fatalf("paused goal = %#v, want text kept", g)
	}
	if Describe() != "Goal paused: build it" {
		t.Fatalf("Describe = %q", Describe())
	}
	Put("active", "new text")
	if g = Goal(); g["text"] != "new text" || g["state"] != "active" {
		t.Fatalf("replaced goal = %#v", g)
	}
	Put("", "")
	if len(Goal()) != 0 {
		t.Fatalf("goal not cleared: %#v", Goal())
	}
	if _, exists := chat.Meta()["goal"]; exists {
		t.Fatal("goal key still in chat meta")
	}
}

func TestSetGoalCommandWordsAndPrompt(t *testing.T) {
	setup(t)
	Register()
	openChat(t)
	writes := captureUI()
	prompts := noTurn()

	code, err := setGoal("ship it")
	if err != nil || code != 0 {
		t.Fatalf("setGoal(ship it) = %d, %v", code, err)
	}
	if g := Goal(); g["state"] != "active" || g["text"] != "ship it" {
		t.Fatalf("goal = %#v", g)
	}
	if got := expectPrompt(t, prompts); got != "Work: ship it" {
		t.Fatalf("prompt = %q, want Work: ship it", got)
	}
	stateMu.Lock()
	r := rounds
	stateMu.Unlock()
	if r != 1 {
		t.Fatalf("rounds = %d, want 1", r)
	}
	joined := strings.Join(*writes, "\n")
	if !strings.Contains(joined, "Goal round 1") || !strings.Contains(joined, "Goal active: ship it") {
		t.Fatalf("writes = %q", joined)
	}

	if _, err := setGoal("pause"); err != nil {
		t.Fatal(err)
	}
	if g := Goal(); g["state"] != "paused" || g["text"] != "ship it" {
		t.Fatalf("goal after pause = %#v", g)
	}
	expectNoPrompt(t, prompts)

	if _, err := setGoal("resume"); err != nil {
		t.Fatal(err)
	}
	if g := Goal(); g["state"] != "active" || g["text"] != "ship it" {
		t.Fatalf("goal after resume = %#v", g)
	}
	if got := expectPrompt(t, prompts); got != "Work: ship it" {
		t.Fatalf("resume prompt = %q", got)
	}
	stateMu.Lock()
	r, idleNow := rounds, idle
	stateMu.Unlock()
	if r != 1 || idleNow != 0 {
		t.Fatalf("rounds, idle after resume = %d, %d; want 1, 0", r, idleNow)
	}

	if _, err := setGoal("finish"); err != nil {
		t.Fatal(err)
	}
	if g := Goal(); g["state"] != "finished" || g["text"] != "ship it" {
		t.Fatalf("goal after finish = %#v", g)
	}
	if _, err := setGoal("fail"); err != nil {
		t.Fatal(err)
	}
	if g := Goal(); g["state"] != "failed" || g["text"] != "ship it" {
		t.Fatalf("goal after fail = %#v", g)
	}
	*writes = nil
	if _, err := setGoal("clear"); err != nil {
		t.Fatal(err)
	}
	if len(Goal()) != 0 || !strings.Contains(strings.Join(*writes, "\n"), "Goal cleared") {
		t.Fatalf("goal after clear = %#v, writes = %#v", Goal(), *writes)
	}
	*writes = nil
	if _, err := setGoal(""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(*writes, "\n"), "No goal") {
		t.Fatalf("describe writes = %#v", *writes)
	}
	for _, word := range []string{"pause", "finish", "fail", "resume", "clear", "edit"} {
		if _, err := setGoal(word); err == nil || err.Error() != "There is no goal" {
			t.Fatalf("setGoal(%q) without goal err = %v, want There is no goal", word, err)
		}
	}
}

func TestSetGoalLimit(t *testing.T) {
	setup(t)
	Register()
	openChat(t)
	writes := captureUI()
	if Limit() != LIMIT {
		t.Fatalf("default Limit = %d, want %d", Limit(), LIMIT)
	}
	if _, err := setGoal("limit 7"); err != nil {
		t.Fatal(err)
	}
	if Limit() != 7 {
		t.Fatalf("Limit = %d, want 7", Limit())
	}
	if !strings.Contains(strings.Join(*writes, "\n"), "A goal is paused after 7 rounds in a row") {
		t.Fatalf("writes = %#v", *writes)
	}
	settings, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	goalCfg, _ := settings["goal"].(map[string]any)
	if goalCfg == nil || goalCfg["limit"] == nil {
		t.Fatalf("goal.limit not saved: %#v", settings)
	}

	prompts := noTurn()
	if _, err := setGoal("limit abc"); err != nil {
		t.Fatal(err)
	}
	if g := Goal(); g["text"] != "limit abc" || g["state"] != "active" {
		t.Fatalf("limit abc goal = %#v, want text goal", g)
	}
	if got := expectPrompt(t, prompts); got != "Work: limit abc" {
		t.Fatalf("prompt = %q", got)
	}
}

func TestSetGoalOutsideSession(t *testing.T) {
	setup(t)
	Register()
	if _, err := setGoal("x"); err == nil || err.Error() != "There is no chat to give a goal outside a session" {
		t.Fatalf("err = %v", err)
	}
}

func TestAskPausesAfterLimit(t *testing.T) {
	setup(t)
	Register()
	openChat(t)
	writes := captureUI()
	Put("active", "g")
	Reset()
	stateMu.Lock()
	rounds = LIMIT
	idle = 0
	stateMu.Unlock()
	Ask()
	g := Goal()
	if g["state"] != "paused" || g["text"] != "g" {
		t.Fatalf("goal = %#v, want paused g", g)
	}
	stateMu.Lock()
	r := rounds
	stateMu.Unlock()
	if r != LIMIT {
		t.Fatalf("rounds = %d, want %d", r, LIMIT)
	}
	want := "Goal paused after 50 rounds. It goes on with /goal resume."
	if got := strings.Join(*writes, "\n"); !strings.Contains(got, want) {
		t.Fatalf("writes = %q, want %q", got, want)
	}
}

func TestAskPausesAfterConfiguredLimit(t *testing.T) {
	setup(t)
	Register()
	openChat(t)
	writes := captureUI()
	Put("active", "g")
	if err := config.Save(map[string]any{"goal": map[string]any{"limit": 3}}, true); err != nil {
		t.Fatal(err)
	}
	Reset()
	stateMu.Lock()
	rounds = 3
	idle = 0
	stateMu.Unlock()
	Ask()
	if g := Goal(); g["state"] != "paused" {
		t.Fatalf("goal = %#v, want paused", g)
	}
	if got := strings.Join(*writes, "\n"); !strings.Contains(got, "Goal paused after 3 rounds.") {
		t.Fatalf("writes = %q", got)
	}
}

func TestAskPausesWhenNoProgress(t *testing.T) {
	setup(t)
	Register()
	openChat(t)
	writes := captureUI()
	Put("active", "g")
	if err := agent.Keep(map[string]any{"role": "user", "content": "hi"}); err != nil {
		t.Fatal(err)
	}
	Reset()
	stateMu.Lock()
	rounds = 1
	idle = 1
	stateMu.Unlock()
	Ask()
	if g := Goal(); g["state"] != "paused" || g["text"] != "g" {
		t.Fatalf("goal = %#v", g)
	}
	if got := strings.Join(*writes, "\n"); !strings.Contains(got, "Goal paused after no progress. It goes on with /goal resume.") {
		t.Fatalf("writes = %q", got)
	}
}

func TestAskToolCallResetsIdleAndAsksNextRound(t *testing.T) {
	setup(t)
	Register()
	openChat(t)
	writes := captureUI()
	prompts := noTurn()
	Put("active", "g")
	for _, role := range []string{"user", "assistant", "tool"} {
		if err := agent.Keep(map[string]any{"role": role, "content": "x"}); err != nil {
			t.Fatal(err)
		}
	}
	Reset()
	stateMu.Lock()
	rounds = 1
	idle = 1
	stateMu.Unlock()
	Ask()
	if got := expectPrompt(t, prompts); got != "Work: g" {
		t.Fatalf("prompt = %q", got)
	}
	stateMu.Lock()
	r, idleNow := rounds, idle
	stateMu.Unlock()
	if r != 2 || idleNow != 0 {
		t.Fatalf("rounds, idle = %d, %d; want 2, 0", r, idleNow)
	}
	if g := Goal(); g["state"] != "active" {
		t.Fatalf("goal = %#v, want active", g)
	}
	if got := strings.Join(*writes, "\n"); !strings.Contains(got, "Goal round 2") {
		t.Fatalf("writes = %q", got)
	}
}

func TestAskWaitsForSteeringMessages(t *testing.T) {
	setup(t)
	Register()
	openChat(t)
	captureUI()
	Put("active", "g")
	Reset()
	steer.Add("join in")
	Ask()
	stateMu.Lock()
	r := rounds
	stateMu.Unlock()
	if r != 0 {
		t.Fatalf("rounds = %d, want 0 while steering waits", r)
	}
	if g := Goal(); g["state"] != "active" {
		t.Fatalf("goal = %#v, want active", g)
	}
}

func TestWatchPausesOnFailedTurnAndAsksAfterGoodTurn(t *testing.T) {
	setup(t)
	Register()
	openChat(t)
	captureUI()
	Put("active", "g")
	Reset()
	if _, err := hook.Do("extensions.agent.turn", []any{""}, func(c *hook.Call) error {
		return errors.New("boom")
	}); err == nil {
		t.Fatal("expected turn error")
	}
	if g := Goal(); g["state"] != "paused" || g["text"] != "g" {
		t.Fatalf("goal after failed turn = %#v, want paused g", g)
	}

	Put("active", "g")
	Reset()
	prompts := noTurn()
	if _, err := hook.Do("extensions.agent.turn", []any{""}, func(c *hook.Call) error {
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := expectPrompt(t, prompts); got != "Work: g" {
		t.Fatalf("prompt = %q", got)
	}
	if g := Goal(); g["state"] != "active" {
		t.Fatalf("goal after good turn = %#v, want active", g)
	}

	Put("paused", "")
	if _, err := hook.Do("extensions.agent.turn", []any{""}, func(c *hook.Call) error {
		return errors.New("boom")
	}); err == nil {
		t.Fatal("expected turn error")
	}
	if g := Goal(); g["state"] != "paused" || g["text"] != "g" {
		t.Fatalf("inactive goal changed: %#v", g)
	}
}

func TestStatusItem(t *testing.T) {
	setup(t)
	Register()
	openChat(t)
	item := func() statusline.Item { return statusline.Items()["goal"] }
	Put("", "")
	if got := item(); got.Text != "" || got.Title != "Goal" {
		t.Fatalf("no goal item = %#v", got)
	}
	Put("active", "ship the release")
	if got := item(); got.Text != "◎ ship the release" || got.Title != "Goal" {
		t.Fatalf("active item = %#v", got)
	}
	Put("paused", "")
	if got := item(); got.Text != "◎ ship the release (paused)" {
		t.Fatalf("paused item = %#v", got)
	}
	long := strings.Repeat("a", 35)
	Put("active", long)
	if got := item(); got.Text != "◎ "+strings.Repeat("a", 30)+"…" {
		t.Fatalf("long active item = %#v", got)
	}
	Put("paused", "")
	if got := item(); got.Text != "◎ "+strings.Repeat("a", 30)+"… (paused)" {
		t.Fatalf("long paused item = %#v", got)
	}
	Put("active", "ship \n  it   now")
	if got := item(); got.Text != "◎ ship it now" {
		t.Fatalf("collapsed item = %#v", got)
	}
}

func TestGoalEditPutsCommandInSessionBox(t *testing.T) {
	setup(t)
	Register()
	openChat(t)
	Put("active", "my goal")
	box := &inputbox.Box{Text: "draft", Cursor: 5}
	if _, err := hook.Do("extensions.input.draw", []any{box, false}, func(c *hook.Call) error {
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	writes := captureUI()
	agent.IsLocal = func() bool { return true }
	if _, err := setGoal("edit"); err != nil {
		t.Fatal(err)
	}
	want := "/goal my goal"
	if box.TextValue() != want || box.Cursor != utf8.RuneCountInString(want) {
		t.Fatalf("box text/cursor = %q/%d, want %q/%d", box.TextValue(), box.Cursor, want, utf8.RuneCountInString(want))
	}
	if len(*writes) != 0 {
		t.Fatalf("edit wrote %#v, want nothing", *writes)
	}

	agent.IsLocal = func() bool { return false }
	box.Reset("draft")
	if _, err := setGoal("edit"); err != nil {
		t.Fatal(err)
	}
	if box.TextValue() != "draft" {
		t.Fatalf("non-local edit changed box to %q", box.TextValue())
	}
}

func TestRegisterIdempotentAndOptions(t *testing.T) {
	setup(t)
	Register()
	Register()
	cmd, ok := command.Find("goal")
	if !ok {
		t.Fatal("goal command not registered")
	}
	if cmd.Description != "Keep the agent working on a goal: goal <text>" {
		t.Fatalf("description = %q", cmd.Description)
	}
	if len(cmd.Options) != len(OPTIONS) {
		t.Fatalf("options = %#v", cmd.Options)
	}
	for word, want := range OPTIONS {
		if cmd.Options[word] != want {
			t.Fatalf("option %q = %q, want %q", word, cmd.Options[word], want)
		}
	}
	res, err := hook.Do("extensions.statusline.items", nil, func(c *hook.Call) error {
		c.SetResult(map[string]statusline.Item{})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	items, _ := res.(map[string]statusline.Item)
	if len(items) != 1 {
		t.Fatalf("statusline items = %#v, want one goal item", items)
	}
	if _, ok := items["goal"]; !ok {
		t.Fatalf("statusline items = %#v, want goal", items)
	}
}
