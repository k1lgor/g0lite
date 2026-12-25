package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
)

func setup(t *testing.T) {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "assets", "files"))
	if err != nil {
		t.Fatal(err)
	}
	config.SetDirs(t.TempDir(), root)
	config.ResetState()
	hook.Reset()
	clearUsage()
	withoutToolsMu.Lock()
	withoutTools = map[[2]string]bool{}
	withoutToolsMu.Unlock()
	rejectedMu.Lock()
	rejectedFields = map[string]map[string]bool{}
	rejectedMu.Unlock()

	savedWaits := Waits
	savedAPIs := map[string]APIFunc{}
	for name, api := range APIs {
		savedAPIs[name] = api
	}
	savedPresets := map[string]map[string]any{}
	for name, preset := range Presets {
		savedPresets[name] = preset
	}
	t.Cleanup(func() {
		hook.Reset()
		config.ResetState()
		config.SetDirs("", "")
		Waits = savedWaits
		clearUsage()
		withoutToolsMu.Lock()
		withoutTools = map[[2]string]bool{}
		withoutToolsMu.Unlock()
		rejectedMu.Lock()
		rejectedFields = map[string]map[string]bool{}
		rejectedMu.Unlock()
		clear(APIs)
		for name, api := range savedAPIs {
			APIs[name] = api
		}
		clear(Presets)
		for name, preset := range savedPresets {
			Presets[name] = preset
		}
	})
}

func saveConfig(t *testing.T, values map[string]any) {
	t.Helper()
	if err := config.Save(values, false); err != nil {
		t.Fatalf("config.Save: %v", err)
	}
}

func TestProvidersDefaultsPresetsAndFreshCopies(t *testing.T) {
	setup(t)
	Presets["plug"] = map[string]any{
		"url":               "https://plug/v1",
		"title":             "Plug",
		"body":              map[string]any{"keep": 1, "deep": map[string]any{"a": 1}},
		"cache_breakpoints": []any{"m-*"},
	}
	saveConfig(t, map[string]any{"providers": map[string]any{
		"my-provider": map[string]any{"url": "https://mine/v1", "description": "d"},
		"plug": map[string]any{
			"title": "Mine",
			"body":  map[string]any{"deep": map[string]any{"b": 2}, "extra": true},
		},
	}})

	found, err := Providers()
	if err != nil {
		t.Fatalf("Providers: %v", err)
	}
	mine := found["my-provider"]
	if mine == nil {
		t.Fatal("my-provider missing")
	}
	if mine.Name != "my-provider" || mine.URL != "https://mine/v1" || mine.Key != "$MY_PROVIDER_API_KEY" ||
		mine.API != "chat" || mine.Title != "my-provider" || mine.Description != "d" || mine.Placement != "" {
		t.Fatalf("my-provider = %#v", mine)
	}
	if mine.Body == nil || len(mine.Body) != 0 || mine.Headers == nil || len(mine.Headers) != 0 ||
		len(mine.Ask) != 0 || len(mine.CacheBreakpoints) != 0 || mine.Extras == nil {
		t.Fatalf("my-provider defaults = %#v", mine)
	}

	plug := found["plug"]
	if plug.Title != "Mine" || plug.URL != "https://plug/v1" {
		t.Fatalf("plug = %#v", plug)
	}
	if got, want := jsonv.String(plug.Body), `{"deep":{"a":1,"b":2},"extra":true,"keep":1}`; got != want {
		t.Fatalf("plug body = %s, want %s", got, want)
	}
	if len(plug.CacheBreakpoints) != 1 || plug.CacheBreakpoints[0] != "m-*" {
		t.Fatalf("plug cache breakpoints = %#v", plug.CacheBreakpoints)
	}
	if Presets["plug"]["title"] != "Plug" {
		t.Fatalf("Presets mutated: %#v", Presets["plug"])
	}
	if _, leaked := Presets["plug"]["body"].(map[string]any)["extra"]; leaked {
		t.Fatal("Presets body mutated by user override")
	}

	openrouter := found["openrouter"]
	if openrouter == nil || openrouter.Title != "OpenRouter" || openrouter.Key != "$OPENROUTER_API_KEY" {
		t.Fatalf("openrouter = %#v", openrouter)
	}
	if openrouter.Headers["X-Session-Id"] != "$G0LITE_SESSION" {
		t.Fatalf("openrouter headers = %#v", openrouter.Headers)
	}
	if len(openrouter.CacheBreakpoints) != 2 {
		t.Fatalf("openrouter cache breakpoints = %#v", openrouter.CacheBreakpoints)
	}
	openrouter.Body["temperature"] = 90
	again, err := Providers()
	if err != nil {
		t.Fatal(err)
	}
	if _, mutated := again["openrouter"].Body["temperature"]; mutated {
		t.Fatal("provider body was not a fresh copy")
	}

	saveConfig(t, map[string]any{"providers": map[string]any{
		"no-url": map[string]any{"description": "missing"},
	}})
	if _, err := Providers(); err == nil || !strings.Contains(err.Error(), "url") {
		t.Fatalf("missing url error = %v", err)
	}
}

func TestCurrentNoModelAndUnknownProvider(t *testing.T) {
	setup(t)
	for _, settings := range []map[string]any{
		{},
		{"provider": "missing", "model": "m"},
		{"provider": "openrouter", "model": ""},
		{"provider": "openrouter"},
	} {
		config.ResetState()
		config.SetDirs(config.Home, config.Root)
		if len(settings) > 0 {
			saveConfig(t, settings)
		}
		_, _, err := Current()
		if err == nil || err.Error() != "No model is set. Run /model to choose one." {
			t.Fatalf("settings %#v: err = %v", settings, err)
		}
	}
}

func TestCurrentMergesModelBodyOverProviderAndDropsNullsAndEmptyObjects(t *testing.T) {
	setup(t)
	saveConfig(t, map[string]any{
		"provider": "far",
		"model":    "org/m.1",
		"providers": map[string]any{"far": map[string]any{
			"url":  "u",
			"body": map[string]any{"keep": 1, "drop": 2, "deep": map[string]any{"a": 1}, "empty": map[string]any{"x": nil}},
			"models": map[string]any{"org/m.1": map[string]any{
				"body": map[string]any{"deep": map[string]any{"b": 2}, "drop": nil, "empty": map[string]any{}},
			}},
		}},
	})
	provider, model, err := Current()
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	if model != "org/m.1" || provider.Name != "far" {
		t.Fatalf("current = %s/%s", provider.Name, model)
	}
	if got, want := jsonv.String(provider.Body), `{"deep":{"a":1,"b":2},"keep":1}`; got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
	provider.Body["keep"] = 99
	again, _, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := jsonv.String(again.Body), `{"deep":{"a":1,"b":2},"keep":1}`; got != want {
		t.Fatalf("second body = %s, want fresh %s", got, want)
	}
	saveConfig(t, map[string]any{"model": "other"})
	other, otherModel, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	if otherModel != "other" {
		t.Fatalf("model = %q", otherModel)
	}
	if got, want := jsonv.String(other.Body), `{"deep":{"a":1},"drop":2,"keep":1}`; got != want {
		t.Fatalf("other body = %s, want %s", got, want)
	}
}

func TestAuthBearerAndHookOverride(t *testing.T) {
	setup(t)
	t.Setenv("TEST_API_KEY", "secret")
	if got := Auth(&Provider{Key: "$TEST_API_KEY"}); len(got) != 1 || got["Authorization"] != "Bearer secret" {
		t.Fatalf("auth = %#v", got)
	}
	if got := Auth(&Provider{Key: "plain"}); got["Authorization"] != "Bearer plain" {
		t.Fatalf("literal key auth = %#v", got)
	}
	if got := Auth(&Provider{Key: ""}); len(got) != 0 {
		t.Fatalf("empty key auth = %#v", got)
	}
	t.Setenv("UNSET_KEY_FOR_TEST", "")
	if got := Auth(&Provider{Key: "$UNSET_KEY_FOR_TEST"}); len(got) != 0 {
		t.Fatalf("unset key auth = %#v", got)
	}
	hook.Before("extensions.llm.auth", 0, func(c *hook.Call) {
		provider := c.Args[0].(*Provider)
		if provider.API == "gemini" {
			c.SetResult(map[string]string{"x-goog-api-key": "google-key"})
		}
	})
	got := Auth(&Provider{Key: "$TEST_API_KEY", API: "gemini"})
	if len(got) != 1 || got["x-goog-api-key"] != "google-key" {
		t.Fatalf("hooked auth = %#v", got)
	}
}

func TestIsUnavailable(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"value", UnavailableError{Message: "x"}, true},
		{"pointer", &UnavailableError{Message: "x"}, true},
		{"wrapped", fmt.Errorf("wrap: %w", UnavailableError{Message: "x"}), true},
		{"net op", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("refused")}, true},
		{"unexpected eof", io.ErrUnexpectedEOF, true},
		{"plain", errors.New("bad"), false},
		{"canceled", context.Canceled, false},
		{"deadline", context.DeadlineExceeded, false},
		{"wrapped canceled", fmt.Errorf("x: %w", context.Canceled), false},
		{"url timeout", &url.Error{Op: "Post", URL: "http://x", Err: context.DeadlineExceeded}, true},
	}
	for _, tc := range cases {
		if got := IsUnavailable(tc.err); got != tc.want {
			t.Errorf("%s: IsUnavailable = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestFnmatchCase(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
		want    bool
	}{
		{"claude-x", "claude-*", true},
		{"other/claude-x", "claude-*", false},
		{"anthropic/claude", "anthropic/*", true},
		{"~anthropic/alias", "~anthropic/*", true},
		{"v1-fast", "*-fast", true},
		{"abc", "a?c", true},
		{"ac", "a?c", false},
		{"b", "[abc]", true},
		{"d", "[!abc]", true},
		{"a", "[!abc]", false},
		{"m", "[a-z]", true},
		{"M", "[a-z]", false},
		{"]", "[]a]", true},
		{"[", "[[]", true},
		{"a[b", "a[b", true},
		{"ab", "a[b", false},
		{"Claude-x", "claude-*", false},
		{"a\nb", "*", true},
		{"a\nb", "a?b", true},
		{"", "*", true},
		{"", "?", false},
		{"é", "?", true},
		{"a*b", `a\*b`, false},
		{`a\xyzb`, `a\*b`, true},
	}
	for _, tc := range cases {
		if got := fnmatchCase(tc.name, tc.pattern); got != tc.want {
			t.Errorf("fnmatchCase(%q, %q) = %v, want %v", tc.name, tc.pattern, got, tc.want)
		}
	}
}

func TestPaceDefaultAndHook(t *testing.T) {
	setup(t)
	err := errors.New("busy")
	if got := Pace(err, 1, 0); got != 0 {
		t.Fatalf("tries 1 = %v", got)
	}
	for _, tc := range []struct {
		tries int
		since float64
		want  float64
	}{
		{2, 0, 60},
		{2, 899.9, 60},
		{2, 900, 300},
		{2, 7199, 300},
		{2, 7200, 900},
		{5, 100000, 900},
	} {
		if got := Pace(err, tc.tries, tc.since); got != tc.want {
			t.Errorf("Pace(tries=%d, since=%v) = %v, want %v", tc.tries, tc.since, got, tc.want)
		}
	}
	hook.Before("extensions.llm.pace", 0, func(c *hook.Call) {
		c.SetResult(1.5)
	})
	if got := Pace(err, 2, 0); got != 1.5 {
		t.Fatalf("hooked pace = %v", got)
	}
	hook.Reset()
	giveUp := errors.New("give up")
	hook.Before("extensions.llm.pace", 0, func(c *hook.Call) {
		c.SetError(giveUp)
	})
	if _, err := paceCall(err, 2, 0); !errors.Is(err, giveUp) {
		t.Fatalf("paceCall error = %v", err)
	}
	if got := Pace(err, 2, 0); got != 0 {
		t.Fatalf("Pace returns 0 when a hook gives up, got %v", got)
	}
}

type recordedWrite struct {
	text    string
	isError bool
	end     string
	mark    string
}

func TestStreamCallingWaiting(t *testing.T) {
	setup(t)
	var writes []recordedWrite
	hook.Before("core.ui.write", 0, func(c *hook.Call) {
		writes = append(writes, recordedWrite{
			text:    c.Args[0].(string),
			isError: c.Args[1].(bool),
			end:     c.Args[2].(string),
			mark:    c.Args[3].(string),
		})
		c.SetResult(nil)
	})

	Stream("hi")
	if len(writes) != 1 || writes[0].text != "hi" || writes[0].isError || writes[0].end != "" || writes[0].mark != "" {
		t.Fatalf("Stream writes = %#v", writes)
	}

	var pieces []string
	hook.Before("extensions.llm.stream", 0, func(c *hook.Call) {
		pieces = append(pieces, c.Args[0].(string))
		c.SetResult(nil)
	})
	Stream("bye")
	if len(writes) != 1 || len(pieces) != 1 || pieces[0] != "bye" {
		t.Fatalf("before stream hook: writes=%#v pieces=%#v", writes, pieces)
	}

	called := 0
	hook.After("extensions.llm.calling", 0, func(c *hook.Call) { called++ })
	Calling()
	Calling()
	if called != 2 {
		t.Fatalf("calling hook count = %d", called)
	}

	writes = nil
	Waiting(errors.New("boom"))
	if len(writes) != 1 || !strings.Contains(writes[0].text, "boom. Trying again until it answers; Esc stops.") ||
		writes[0].end != "\n" || writes[0].isError {
		t.Fatalf("Waiting writes = %#v", writes)
	}

	var waitedErr error
	hook.Before("extensions.llm.waiting", 0, func(c *hook.Call) {
		waitedErr, _ = c.Args[0].(error)
		c.SetResult(nil)
	})
	writes = nil
	Waiting(errors.New("again"))
	if len(writes) != 0 || waitedErr == nil || waitedErr.Error() != "again" {
		t.Fatalf("before waiting hook: writes=%#v err=%v", writes, waitedErr)
	}
}
