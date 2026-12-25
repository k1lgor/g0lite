package update

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/version"
)

func fresh(t *testing.T) {
	t.Helper()
	hook.Reset()
	command.Reset()
	chat.Reset()
	config.ResetState()
	inputbox.SetAsking(false)
	Reset()
	oldURL := ReleaseURL
	ReleaseURL = ""
	config.SetDirs(t.TempDir(), "")
	t.Cleanup(func() {
		hook.Reset()
		command.Reset()
		chat.Reset()
		config.ResetState()
		inputbox.SetAsking(false)
		Reset()
		ReleaseURL = oldURL
	})
}

// forcePlain makes ui.Paint return text plain, whatever stdout is.
func forcePlain(t *testing.T) {
	t.Helper()
	hook.Before("core.ui.paint", 0, func(c *hook.Call) {
		c.SetResult(c.Args[0])
	})
}

func captureWrites(t *testing.T) *[]string {
	t.Helper()
	written := &[]string{}
	hook.Before("core.ui.write", 0, func(c *hook.Call) {
		text, _ := c.Args[0].(string)
		*written = append(*written, text)
		c.SetResult(nil)
	})
	return written
}

func TestConstants(t *testing.T) {
	fresh(t)
	if MODES["on"] != "A start looks for an update and says when there is one" || MODES["off"] != "A start does not look for updates" {
		t.Fatalf("MODES = %#v", MODES)
	}
	if OPTIONS["check"] != "Look for an update, install nothing" || OPTIONS["-y"] != "Install an update without asking" ||
		OPTIONS["on"] != MODES["on"] || OPTIONS["off"] != MODES["off"] {
		t.Fatalf("OPTIONS = %#v", OPTIONS)
	}
	if USAGE != "update [-y | check | on | off]" {
		t.Fatalf("USAGE = %q", USAGE)
	}
	if UPDATE != "Update" || LATER != "Not now" {
		t.Fatalf("UPDATE/LATER = %q/%q", UPDATE, LATER)
	}
	if F8 != "\x1b[19~" {
		t.Fatalf("F8 = %q", F8)
	}
}

func TestKindAndMode(t *testing.T) {
	fresh(t)
	if Kind() != "" {
		t.Fatalf("default Kind = %q, want empty", Kind())
	}
	if Mode() != "off" {
		t.Fatalf("default Mode = %q, want off", Mode())
	}
	hook.Before(KindTarget, 0, func(c *hook.Call) { c.SetResult("script") })
	if Kind() != "script" || Mode() != "on" {
		t.Fatalf("with kind hook: Kind=%q Mode=%q", Kind(), Mode())
	}
	if err := config.Save(map[string]any{"update": "off"}, true); err != nil {
		t.Fatal(err)
	}
	if Mode() != "off" {
		t.Fatalf("Mode with update off = %q", Mode())
	}
	saved, err := config.Read(filepath.Join(config.Personal(""), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if saved["update"] != "off" {
		t.Fatalf("saved config = %#v", saved)
	}
	if err := config.Save(map[string]any{"update": "on"}, true); err != nil {
		t.Fatal(err)
	}
	if Mode() != "on" {
		t.Fatalf("Mode with update on = %q", Mode())
	}
	hook.Before(ModeTarget, 0, func(c *hook.Call) { c.SetResult("off") })
	if Mode() != "off" {
		t.Fatalf("Mode with mode hook = %q", Mode())
	}
}

func TestNewerAndTitle(t *testing.T) {
	fresh(t)
	if Newer(map[string]any{"version": version.Version}) {
		t.Fatal("current version must not be newer")
	}
	if !Newer(map[string]any{"version": "999.0.0"}) {
		t.Fatal("999.0.0 must be newer")
	}
	if Newer(map[string]any{"version": "0.0.1"}) {
		t.Fatal("0.0.1 must not be newer")
	}
	if Newer(map[string]any{}) || Newer(nil) {
		t.Fatal("missing version must not be newer")
	}
	if !Newer(map[string]any{"version": json.Number("999.0.0")}) {
		t.Fatal("json.Number version must be newer")
	}
	title := Title(map[string]any{"version": "999.0.0"})
	if !strings.Contains(title, version.Version) || !strings.Contains(title, "999.0.0") {
		t.Fatalf("Title = %q", title)
	}
}

func TestLatestUsesConfiguredFeed(t *testing.T) {
	fresh(t)
	if _, err := Latest(context.Background()); err == nil || err.Error() != ErrNoFeed.Error() {
		t.Fatalf("Latest without feed: err=%v", err)
	}
	var agent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agent = r.Header.Get("User-Agent")
		_, _ = w.Write([]byte(`{"version":"1.2.3","notice":"Read this","published":"2026-01-01"}`))
	}))
	defer srv.Close()
	ReleaseURL = srv.URL
	found, err := Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if found["version"] != "1.2.3" || found["notice"] != "Read this" || agent != "g0lite" {
		t.Fatalf("found=%#v user-agent=%q", found, agent)
	}
}

func TestLatestRejectsBadResponses(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"status", http.StatusInternalServerError, `{}`},
		{"json", http.StatusOK, `not json`},
		{"version", http.StatusOK, `{"notice":"no version"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fresh(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			ReleaseURL = srv.URL
			if _, err := Latest(context.Background()); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestLatestHookExtends(t *testing.T) {
	fresh(t)
	hook.Before(LatestTarget, 0, func(c *hook.Call) {
		c.SetResult(map[string]any{"version": "2.3.4"})
	})
	found, err := Latest(context.Background())
	if err != nil || found["version"] != "2.3.4" {
		t.Fatalf("found=%#v err=%v", found, err)
	}
}

func TestManageModesUsageAndUnmanaged(t *testing.T) {
	fresh(t)
	written := captureWrites(t)
	if err := Manage(context.Background(), "on"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*written, []string{"Looking for updates at a start: on"}) {
		t.Fatalf("wrote %#v", *written)
	}
	saved, err := config.Read(filepath.Join(config.Personal(""), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if saved["update"] != "on" {
		t.Fatalf("saved config = %#v", saved)
	}
	*written = nil
	if err := Manage(context.Background(), "off"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*written, []string{"Looking for updates at a start: off"}) {
		t.Fatalf("wrote %#v", *written)
	}
	saved, err = config.Read(filepath.Join(config.Personal(""), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if saved["update"] != "off" {
		t.Fatalf("saved config = %#v", saved)
	}
	*written = nil
	if err := Manage(context.Background(), "bogus"); err == nil || err.Error() != "Usage: "+USAGE {
		t.Fatalf("usage err = %v", err)
	}
	*written = nil
	err = Manage(context.Background(), "check")
	want := "This g0lite binary is not managed by an installer: update it by building it from source"
	if err == nil || err.Error() != want {
		t.Fatalf("unmanaged err = %v", err)
	}
	if len(*written) != 0 {
		t.Fatalf("unmanaged check wrote %#v", *written)
	}
}

func TestManageChecksShowsAndInstalls(t *testing.T) {
	fresh(t)
	written := captureWrites(t)
	hook.Before(KindTarget, 0, func(c *hook.Call) { c.SetResult("script") })
	release := map[string]any{"version": version.Version}
	hook.Before(LatestTarget, 0, func(c *hook.Call) { c.SetResult(release) })
	ctx := context.Background()
	name := config.Command
	if name == "" {
		name = "g0lite"
	}

	if err := Manage(ctx, "-y"); err != nil {
		t.Fatal(err)
	}
	want := []string{"Checking for updates...", "A g0lite v" + version.Version + " is up to date"}
	if !reflect.DeepEqual(*written, want) {
		t.Fatalf("up to date wrote %#v", *written)
	}

	release = map[string]any{"version": "1.6.3", "notice": "Read this"}
	*written = nil
	if err := Manage(ctx, "check"); err != nil {
		t.Fatal(err)
	}
	want = []string{"Checking for updates...", Title(release) + "\nRead this", "Install it with: " + name + " update -y"}
	if !reflect.DeepEqual(*written, want) {
		t.Fatalf("check wrote %#v", *written)
	}

	*written = nil
	if err := Manage(ctx, "-y"); err == nil || err.Error() != ErrNoInstaller.Error() {
		t.Fatalf("-y without installer err = %v", err)
	}
	want = []string{"Checking for updates...", Title(release) + "\nRead this", "Updating to v1.6.3..."}
	if !reflect.DeepEqual(*written, want) {
		t.Fatalf("failed install wrote %#v", *written)
	}

	var installed []string
	hook.Before(InstallTarget, 0, func(c *hook.Call) {
		installed = append(installed, c.Args[0].(string))
		c.SetResult(nil)
	})
	*written = nil
	if err := Manage(ctx, "-y"); err != nil {
		t.Fatal(err)
	}
	want = []string{"Checking for updates...", Title(release) + "\nRead this", "Updating to v1.6.3...", "g0lite v1.6.3 is installed"}
	if !reflect.DeepEqual(*written, want) {
		t.Fatalf("install wrote %#v", *written)
	}
	if !reflect.DeepEqual(installed, []string{"1.6.3"}) {
		t.Fatalf("installed = %#v", installed)
	}

	inputbox.SetAsking(false)
	release = map[string]any{"version": "1.7.0"}
	*written = nil
	if err := Manage(ctx, ""); err != nil {
		t.Fatal(err)
	}
	want = []string{"Checking for updates...", Title(release), "Install it with: " + name + " update -y"}
	if !reflect.DeepEqual(*written, want) {
		t.Fatalf("without asking wrote %#v", *written)
	}
	if !reflect.DeepEqual(installed, []string{"1.6.3"}) {
		t.Fatalf("installed changed without asking: %#v", installed)
	}
}

func TestManageAsksBeforeInstalling(t *testing.T) {
	fresh(t)
	written := captureWrites(t)
	hook.Before(KindTarget, 0, func(c *hook.Call) { c.SetResult("script") })
	release := map[string]any{"version": "1.6.3"}
	hook.Before(LatestTarget, 0, func(c *hook.Call) { c.SetResult(release) })
	var installed []string
	hook.Before(InstallTarget, 0, func(c *hook.Call) {
		installed = append(installed, c.Args[0].(string))
		c.SetResult(nil)
	})
	inputbox.SetAsking(true)
	answer := LATER
	var dialog *inputbox.Box
	hook.Before("extensions.input.run", 0, func(c *hook.Call) {
		dialog, _ = c.Args[0].(*inputbox.Box)
		c.SetResult(answer)
	})
	ctx := context.Background()
	if err := Manage(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if dialog == nil || dialog.Label != "Update now?" || len(dialog.Choices) != 2 ||
		dialog.Choices[0].Text != UPDATE || dialog.Choices[1].Text != LATER {
		t.Fatalf("dialog = %#v", dialog)
	}
	if len(installed) != 0 {
		t.Fatalf("Not now installed %#v", installed)
	}
	if want := []string{"Checking for updates...", Title(release)}; !reflect.DeepEqual(*written, want) {
		t.Fatalf("Not now wrote %#v", *written)
	}

	answer = UPDATE
	*written = nil
	if err := Manage(ctx, ""); err != nil {
		t.Fatal(err)
	}
	want := []string{"Checking for updates...", Title(release), "Updating to v1.6.3...", "g0lite v1.6.3 is installed"}
	if !reflect.DeepEqual(*written, want) {
		t.Fatalf("Update wrote %#v", *written)
	}
	if !reflect.DeepEqual(installed, []string{"1.6.3"}) {
		t.Fatalf("installed = %#v", installed)
	}
}

func TestUpdateHookCanReplaceDefault(t *testing.T) {
	fresh(t)
	written := captureWrites(t)
	hook.Before(UpdateTarget, 0, func(c *hook.Call) { c.SetResult(nil) })
	if err := Update(context.Background(), map[string]any{"version": "2.0.0"}); err != nil {
		t.Fatal(err)
	}
	if len(*written) != 0 {
		t.Fatalf("replaced Update wrote %#v", *written)
	}
}

func TestCheckAnnouncesDismissesAndAppendsNotice(t *testing.T) {
	fresh(t)
	forcePlain(t)
	Register()
	hook.Before(LatestTarget, 0, func(c *hook.Call) { c.SetResult(map[string]any{"version": "9.9.9"}) })
	refreshed := 0
	hook.After("extensions.input.refresh", 0, func(c *hook.Call) { refreshed++ })
	Check(context.Background())
	want := "▲\x1b[2m Update available: v" + version.Version + " -> v9.9.9, run /update (F8 dismiss)"
	rows := inputbox.Notes()
	if len(rows) != 1 || rows[0] != want {
		t.Fatalf("notes = %#v, want %q", rows, want)
	}
	if refreshed == 0 {
		t.Fatal("Check did not refresh the box")
	}
	hook.After("extensions.input.notes", -1, func(c *hook.Call) {
		current, _ := c.Result.([]string)
		c.SetResult(append(current, "other"))
	})
	rows = inputbox.Notes()
	if len(rows) != 2 || rows[0] != "other" || rows[1] != want {
		t.Fatalf("notes with other = %#v", rows)
	}
	seen := 0
	inputbox.On("f8", func(box *inputbox.Box, key string) bool {
		seen++
		return false
	})
	inputbox.Press(&inputbox.Box{}, "f8")
	if seen != 1 {
		t.Fatalf("other f8 listener seen = %d, want 1", seen)
	}
	if rows := inputbox.Notes(); len(rows) != 1 || rows[0] != "other" {
		t.Fatalf("notes after F8 = %#v", rows)
	}
}

func TestCheckFailureSaysNothing(t *testing.T) {
	fresh(t)
	forcePlain(t)
	Register()
	Check(context.Background())
	if rows := inputbox.Notes(); len(rows) != 0 {
		t.Fatalf("notes = %#v, want none", rows)
	}
}

func TestStartedLooksOnceInBackground(t *testing.T) {
	fresh(t)
	forcePlain(t)
	Register()
	hook.Before(KindTarget, 0, func(c *hook.Call) { c.SetResult("script") })
	var calls int32
	hook.Before(LatestTarget, 0, func(c *hook.Call) {
		atomic.AddInt32(&calls, 1)
		c.SetResult(map[string]any{"version": "9.9.9"})
	})
	inputbox.SetAsking(true)
	start := func() {
		if _, err := hook.Do("core.kernel.start", nil, func(c *hook.Call) error {
			c.SetResult(nil)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	start()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && len(inputbox.Notes()) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	rows := inputbox.Notes()
	if len(rows) != 1 || !strings.Contains(rows[0], "Update available") {
		t.Fatalf("notes = %#v", rows)
	}
	start()
	time.Sleep(30 * time.Millisecond)
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("Latest called %d times, want 1", got)
	}
}

func TestStartedSkipsWhenOffOrNotAsking(t *testing.T) {
	fresh(t)
	Register()
	var calls int32
	hook.Before(LatestTarget, 0, func(c *hook.Call) {
		atomic.AddInt32(&calls, 1)
		c.SetResult(map[string]any{"version": "9.9.9"})
	})
	inputbox.SetAsking(true)
	start := func() {
		if _, err := hook.Do("core.kernel.start", nil, func(c *hook.Call) error {
			c.SetResult(nil)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	start() // Kind empty: mode off
	time.Sleep(30 * time.Millisecond)
	if atomic.LoadInt32(&calls) != 0 {
		t.Fatal("looked for an update while off")
	}
	hook.Before(KindTarget, 0, func(c *hook.Call) { c.SetResult("script") })
	inputbox.SetAsking(false)
	start()
	time.Sleep(30 * time.Millisecond)
	if atomic.LoadInt32(&calls) != 0 {
		t.Fatal("looked for an update while nobody can be asked")
	}
	if rows := inputbox.Notes(); len(rows) != 0 {
		t.Fatalf("notes = %#v, want none", rows)
	}
}

func TestRegisterInstallsCommandKeyAndIsIdempotent(t *testing.T) {
	fresh(t)
	Register()
	Register()
	cmd, ok := command.Find("update")
	if !ok || cmd.Name != "update" || cmd.Description == "" {
		t.Fatalf("update command = %#v, ok=%v", cmd, ok)
	}
	for key, want := range OPTIONS {
		if cmd.Options[key] != want {
			t.Fatalf("command option %q = %q, want %q", key, cmd.Options[key], want)
		}
	}
	if inputbox.KEYS[F8] != "f8" {
		t.Fatalf("F8 key = %q", inputbox.KEYS[F8])
	}
	written := captureWrites(t)
	code, err := command.Run("update on")
	if code != 0 || err != nil {
		t.Fatalf("update on: code=%d err=%v", code, err)
	}
	if !reflect.DeepEqual(*written, []string{"Looking for updates at a start: on"}) {
		t.Fatalf("wrote %#v", *written)
	}
}
