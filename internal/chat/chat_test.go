package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/ui"
)

type testEnv struct {
	dir     string
	work    string
	home    string
	root    string
	oldRest func([]string, bool) error
	oldIn   func(string, bool) error
}

func setupChat(t *testing.T) *testEnv {
	t.Helper()
	env := &testEnv{}
	oldHome, oldRoot, oldCmd := config.Home, config.Root, config.Command
	oldTerm := ui.Terminal
	env.oldRest = Restart
	env.oldIn = InUse
	env.dir = t.TempDir()
	env.home = filepath.Join(env.dir, "home", ".g0lite")
	env.root = filepath.Join(env.dir, "root")
	env.work = filepath.Join(env.dir, "work")
	for _, d := range []string{env.root, env.work} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("G0LITE_HOME", env.home)
	t.Setenv("G0LITE_SESSION", "")
	oldwd, _ := os.Getwd()
	t.Cleanup(func() {
		Reset()
		hook.Reset()
		config.ResetState()
		config.SetDirs(oldHome, oldRoot)
		config.Command = oldCmd
		ui.Terminal = oldTerm
		Restart = env.oldRest
		InUse = env.oldIn
		_ = os.Chdir(oldwd)
	})
	config.SetDirs(env.home, env.root)
	config.Command = "g0lite"
	ui.Terminal = io.Discard
	hook.Reset()
	config.ResetState()
	Reset()
	Restart = nil
	InUse = nil
	if err := os.Chdir(env.work); err != nil {
		t.Fatal(err)
	}
	return env
}

type countWriter struct {
	buf    bytes.Buffer
	writes int
}

func (w *countWriter) Write(p []byte) (int, error) {
	w.writes++
	return w.buf.Write(p)
}

func TestIdentifierFormat(t *testing.T) {
	valid := regexp.MustCompile(`^[a-z0-9]{10}$`)
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		id := Identifier()
		if !valid.MatchString(id) {
			t.Fatalf("bad id %q", id)
		}
		if seen[id] {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = true
	}
}

func TestAgeTwoLargestUnits(t *testing.T) {
	cases := map[float64]string{
		0:                "0s",
		42:               "42s",
		60:               "1m 0s",
		125:              "2m 5s",
		3*3600 + 60:      "3h 1m",
		6*86400 + 5*3600: "6d 5h",
		16 * 86400:       "2w 2d",
		45 * 86400:       "1mo 2w",
		400 * 86400:      "1y 1mo",
	}
	for seconds, want := range cases {
		if got := Age(seconds); got != want {
			t.Errorf("Age(%v) = %q, want %q", seconds, got, want)
		}
	}
}

func TestNewSaveLoadLifecycle(t *testing.T) {
	env := setupChat(t)
	proj := filepath.Join(env.dir, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	ch, err := New(proj)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[a-z0-9]{10}$`).MatchString(ch.ID) || ID() != ch.ID {
		t.Fatalf("bad id %q / current %q", ch.ID, ID())
	}
	meta := Meta()
	if meta["id"] != ch.ID || meta["cwd"] != proj {
		t.Fatalf("meta = %#v", meta)
	}
	if _, ok := meta["created"].(string); !ok || !regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$`).MatchString(meta["created"].(string)) {
		t.Fatalf("created = %#v", meta["created"])
	}
	if Saved() || Dir() != Folder(ch.ID) {
		t.Fatalf("saved=%v dir=%q folder=%q", Saved(), Dir(), Folder(ch.ID))
	}
	wantDir := filepath.Join(env.home, "chats", ch.ID)
	if Dir() != wantDir {
		t.Fatalf("Dir = %q, want %q", Dir(), wantDir)
	}
	if _, err := os.Stat(wantDir); !os.IsNotExist(err) {
		t.Fatalf("folder should not exist before save, err=%v", err)
	}

	Record("out", "header\n")
	Record("in", "hello\u2028there\u0085")
	for i := 0; i < 12; i++ {
		AddInput(strings.Repeat("x", i))
	}
	if len(History()) != 12 || len(Inputs()) != INPUTS {
		t.Fatalf("history=%d inputs=%d", len(History()), len(Inputs()))
	}
	if Inputs()[0] != strings.Repeat("x", 2) || Inputs()[9] != strings.Repeat("x", 11) {
		t.Fatalf("inputs = %#v", Inputs())
	}
	if err := Save(); err != nil {
		t.Fatal(err)
	}
	if !Saved() {
		t.Fatal("should be saved")
	}
	// inputs.json holds exactly the last INPUTS inputs.
	inputs, err := readHistory(wantDir, ch.ID)
	if err != nil || len(inputs) != INPUTS || inputs[0] != strings.Repeat("x", 2) {
		t.Fatalf("inputs.json = %#v err=%v", inputs, err)
	}
	// scrollback has two records, split only at line feeds.
	rows, err := Lines(filepath.Join(wantDir, "scrollback.jsonl"))
	if err != nil || len(rows) != 2 {
		t.Fatalf("scrollback rows = %#v err=%v", rows, err)
	}
	first := rows[0].(map[string]any)
	second := rows[1].(map[string]any)
	if first["kind"] != "out" || first["text"] != "header\n" || second["text"] != "hello\u2028there\u0085" {
		t.Fatalf("rows = %#v", rows)
	}
	// Recording after save appends.
	Record("err", "boom\n")
	data, _ := os.ReadFile(filepath.Join(wantDir, "scrollback.jsonl"))
	if strings.Count(string(data), "\n") != 3 {
		t.Fatalf("scrollback after record = %q", data)
	}
	// Update saves when already on disk; nil removes.
	Update("title", "Demo")
	var onDisk map[string]any
	b, _ := os.ReadFile(filepath.Join(wantDir, "meta.json"))
	if err := json.Unmarshal(b, &onDisk); err != nil {
		t.Fatal(err)
	}
	if onDisk["title"] != "Demo" {
		t.Fatalf("meta.json title = %#v", onDisk["title"])
	}
	Update("title", nil)
	if _, ok := Meta()["title"]; ok {
		t.Fatal("title should be removed")
	}
	b, _ = os.ReadFile(filepath.Join(wantDir, "meta.json"))
	if strings.Contains(string(b), "title") {
		t.Fatalf("meta.json still has title: %s", b)
	}

	// Load in a fresh state restores meta, events and history.
	Reset()
	config.ResetState()
	if err := Load(ch.ID, false); err != nil {
		t.Fatal(err)
	}
	evs := Events()
	if len(evs) != 3 || evs[0] != (Event{"out", "header\n"}) || evs[1].Text != "hello\u2028there\u0085" || evs[2] != (Event{"err", "boom\n"}) {
		t.Fatalf("events = %#v", evs)
	}
	if len(History()) != INPUTS || History()[0] != strings.Repeat("x", 2) {
		t.Fatalf("history = %#v", History())
	}
	if !Saved() || Meta()["cwd"] != proj {
		t.Fatalf("loaded meta = %#v saved=%v", Meta(), Saved())
	}
	// Appending after load continues the same file.
	Record("out", "more\n")
	data, _ = os.ReadFile(filepath.Join(wantDir, "scrollback.jsonl"))
	if strings.Count(string(data), "\n") != 4 {
		t.Fatalf("scrollback after load record = %q", data)
	}
}

func TestLoadValidationAndCheckLeavesCurrentAlone(t *testing.T) {
	env := setupChat(t)
	ch, err := New(env.work)
	if err != nil {
		t.Fatal(err)
	}
	Record("out", "hi\n")
	AddInput("first")
	if err := Save(); err != nil {
		t.Fatal(err)
	}
	id := ch.ID
	dir := filepath.Join(env.home, "chats", id)

	if err := Load("missing", true); err == nil || !strings.Contains(err.Error(), "No chat with the id 'missing'") {
		t.Fatalf("missing err = %v", err)
	}
	if err := Load("../evil", false); err == nil || !strings.Contains(err.Error(), "No chat with the id") {
		t.Fatalf("bad id err = %v", err)
	}

	// A new current chat; check=true must leave it and the config layer alone.
	Reset()
	config.ResetState()
	other, err := New(env.work)
	if err != nil {
		t.Fatal(err)
	}
	config.SetLocal("")
	bad := map[string]struct {
		file string
		text string
		want string
	}{
		"meta not object":   {"meta.json", "{}", "Invalid chat"},
		"meta array":        {"meta.json", "[]", "Invalid chat"},
		"scrollback object": {"scrollback.jsonl", "{}\n", "Invalid scrollback"},
		"scrollback kind":   {"scrollback.jsonl", `{"kind":"wat","text":"x"}` + "\n", "Invalid scrollback"},
		"scrollback text":   {"scrollback.jsonl", `{"kind":"out","text":1}` + "\n", "Invalid scrollback"},
		"inputs non string": {"inputs.json", "[1]", "Invalid history"},
		"inputs null":       {"inputs.json", "null", "Invalid history"},
	}
	originals := map[string]string{}
	for _, p := range []string{"meta.json", "scrollback.jsonl", "inputs.json"} {
		b, _ := os.ReadFile(filepath.Join(dir, p))
		originals[p] = string(b)
	}
	for name, tc := range bad {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, tc.file), []byte(tc.text), 0o644); err != nil {
				t.Fatal(err)
			}
			err := Load(id, true)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if Current().ID != other.ID || Saved() {
				t.Fatal("check load changed current chat")
			}
		})
		_ = os.WriteFile(filepath.Join(dir, tc.file), []byte(originals[tc.file]), 0o644)
	}

	// config.json and .env are validated when the chat has a config layer.
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("[]"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Load(id, true); err == nil {
		t.Fatal("expected invalid config.json error")
	}
	_ = os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}"), 0o644)
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("BAD=\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Load(id, true); err == nil || !strings.Contains(err.Error(), "Invalid environment") {
		t.Fatalf("env err = %v", err)
	}
	_ = os.Remove(filepath.Join(dir, ".env"))
	if err := Load(id, true); err != nil {
		t.Fatalf("valid check load failed: %v", err)
	}
	if Current().ID != other.ID || Saved() {
		t.Fatal("valid check load changed current chat")
	}
	// Invalid messages.jsonl makes the hook's after validation fail (when check).
	hook.After("extensions.chat.load", 0, func(c *hook.Call) {
		if c.Err != nil {
			return
		}
		check, _ := c.Args[1].(bool)
		if !check {
			return
		}
		file := filepath.Join(Folder(c.Args[0].(string)), "messages.jsonl")
		if !isFile(file) {
			return
		}
		rows, err := Lines(file)
		if err != nil {
			c.SetError(err)
			return
		}
		for _, row := range rows {
			m, ok := row.(map[string]any)
			if !ok {
				c.SetError(errors.New("Invalid messages"))
				return
			}
			if _, ok := m["role"].(string); !ok {
				c.SetError(errors.New("Invalid messages"))
				return
			}
		}
	})
	if err := os.WriteFile(filepath.Join(dir, "messages.jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Load(id, true); err == nil || !strings.Contains(err.Error(), "Invalid messages") {
		t.Fatalf("messages err = %v", err)
	}
}

func TestLoadHooksAndInUse(t *testing.T) {
	env := setupChat(t)
	ch, _ := New(env.work)
	Record("out", "x\n")
	if err := Save(); err != nil {
		t.Fatal(err)
	}
	id := ch.ID

	var afterID string
	var afterCheck bool
	var afterErr error
	hook.After("extensions.chat.load", 0, func(c *hook.Call) {
		afterID, _ = c.Args[0].(string)
		afterCheck, _ = c.Args[1].(bool)
		afterErr = c.Err
	})
	Reset()
	config.ResetState()
	if err := Load(id, false); err != nil {
		t.Fatal(err)
	}
	if afterID != id || afterCheck || afterErr != nil {
		t.Fatalf("after hook args = %q %v %v", afterID, afterCheck, afterErr)
	}
	// The session callback rejects loading a chat in use; check is passed through.
	var calls []bool
	InUse = func(gotID string, check bool) error {
		if gotID != id {
			t.Errorf("InUse id = %q", gotID)
		}
		calls = append(calls, check)
		return errors.New("The chat " + id + " is open in another session")
	}
	// Loading the current chat skips InUse.
	hook.Reset()
	if err := Load(id, false); err != nil {
		t.Fatalf("same id should not consult InUse: %v", err)
	}
	Reset()
	config.ResetState()
	if err := Load(id, true); err == nil || !strings.Contains(err.Error(), "open in another session") {
		t.Fatalf("InUse check=true err = %v", err)
	}
	InUse = func(gotID string, check bool) error {
		calls = append(calls, check)
		return nil
	}
	if err := Load(id, false); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0] != true || calls[1] != false {
		t.Fatalf("InUse calls = %v", calls)
	}
	// A before hook that refuses stops the load before touching files.
	hook.Before("extensions.chat.load", 0, func(c *hook.Call) {
		if c.Args[0].(string) == "blocked" {
			c.SetError(errors.New("refused"))
		}
	})
	if err := Load("blocked", false); err == nil || err.Error() != "refused" {
		t.Fatalf("blocked err = %v", err)
	}
}

func TestRecorderPassesTextOnAndRecordsWholeLines(t *testing.T) {
	setupChat(t)
	if _, err := New(""); err != nil {
		t.Fatal(err)
	}
	w := &countWriter{}
	rec := NewRecorder(w, "out")
	for _, text := range []string{"one", "\n", "two\nthr"} {
		if _, err := rec.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if w.buf.String() != "one\ntwo\nthr" || w.writes != 3 {
		t.Fatalf("stream = %q writes=%d", w.buf.String(), w.writes)
	}
	evs := Events()
	if len(evs) != 2 || evs[0] != (Event{"out", "one\n"}) || evs[1] != (Event{"out", "two\n"}) {
		t.Fatalf("events = %#v", evs)
	}
}

func TestMessagesFileAndAppend(t *testing.T) {
	env := setupChat(t)
	ch, _ := New(env.work)
	if MessagesFile() != filepath.Join(filepath.Join(env.home, "chats", ch.ID), "messages.jsonl") {
		t.Fatalf("MessagesFile = %q", MessagesFile())
	}
	// Not saved yet: append is a no-op.
	if err := AppendMessage(map[string]any{"role": "user", "content": "early"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(MessagesFile()); !os.IsNotExist(err) {
		t.Fatal("messages file should not exist before save")
	}
	if err := Save(); err != nil {
		t.Fatal(err)
	}
	if err := AppendMessage(map[string]any{"role": "user", "content": "hi\nthere"}); err != nil {
		t.Fatal(err)
	}
	if err := AppendMessage(map[string]any{"role": "assistant", "content": "ok"}); err != nil {
		t.Fatal(err)
	}
	rows, err := Lines(MessagesFile())
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows=%#v err=%v", rows, err)
	}
	if m := rows[0].(map[string]any); m["role"] != "user" || m["content"] != "hi\nthere" {
		t.Fatalf("first = %#v", m)
	}
	data, _ := os.ReadFile(MessagesFile())
	if strings.Count(string(data), "\n") != 2 {
		t.Fatalf("messages should be one line each: %q", data)
	}
}

func TestLineAndLinesSplitOnlyAtLineFeeds(t *testing.T) {
	env := setupChat(t)
	file := filepath.Join(env.dir, "records.jsonl")
	events := []Event{
		{Kind: "in", Text: "line\nbreak\u2028sep\u0085nel"},
		{Kind: "out", Text: "plain"},
	}
	var b strings.Builder
	for _, ev := range events {
		l := Line(ev)
		if strings.Count(l, "\n") != 1 || !strings.HasSuffix(l, "\n") {
			t.Fatalf("line has wrong line feeds: %q", l)
		}
		b.WriteString(l)
	}
	if err := os.WriteFile(file, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	rows, err := Lines(file)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows = %#v err=%v", rows, err)
	}
	if got := rows[0].(map[string]any)["text"]; got != events[0].Text {
		t.Fatalf("text roundtrip = %q want %q", got, events[0].Text)
	}
	// Lines of a file with a JSON object that has spaces still parses; empty lines skipped.
	if err := os.WriteFile(file, []byte("\n"+Line(events[1])+"\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rows, err := Lines(file); err != nil || len(rows) != 1 {
		t.Fatalf("blank line handling: rows=%#v err=%v", rows, err)
	}
}

func TestListAndListing(t *testing.T) {
	env := setupChat(t)
	root := filepath.Join(env.home, "chats")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	makeChat := func(id string, inputs []string, when time.Time) {
		t.Helper()
		dir := filepath.Join(root, id)
		meta := map[string]any{"id": id, "created": "2020-01-01 00:00:00", "cwd": env.work}
		inputsAny := make([]any, len(inputs))
		for i, s := range inputs {
			inputsAny[i] = s
		}
		b, _ := jsonv.Indent(inputsAny)
		if err := config.Write(filepath.Join(dir, "inputs.json"), string(b)); err != nil {
			t.Fatal(err)
		}
		if err := config.Write(filepath.Join(dir, "scrollback.jsonl"), ""); err != nil {
			t.Fatal(err)
		}
		mb, _ := jsonv.Indent(meta)
		if err := config.Write(filepath.Join(dir, "meta.json"), string(mb)); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(dir, "scrollback.jsonl"), when, when); err != nil {
			t.Fatal(err)
		}
	}
	idA := Identifier()
	idB := Identifier()
	idC := Identifier()
	now := time.Now()
	makeChat(idA, []string{"first", "/help"}, now.Add(-time.Hour))
	makeChat(idB, []string{"/init"}, now.Add(-2*time.Hour))
	makeChat(idC, []string{"hello   world\n x"}, now.Add(-(3*24*time.Hour + 4*time.Hour + time.Minute)))

	rows := List()
	if len(rows) != 3 {
		t.Fatalf("rows = %#v", rows)
	}
	if rows[0].ID != idA || rows[0].Message != "first" {
		t.Fatalf("row0 = %#v", rows[0])
	}
	if rows[1].ID != idB || rows[1].Message != "" {
		t.Fatalf("row1 = %#v", rows[1])
	}
	if rows[2].ID != idC || rows[2].Message != "hello   world\n x" {
		t.Fatalf("row2 = %#v", rows[2])
	}
	listing := Listing()
	if len(listing) != 3 {
		t.Fatalf("listing = %#v", listing)
	}
	if !strings.HasPrefix(listing[0], idA+"  ") || !strings.HasSuffix(listing[0], "  first") {
		t.Fatalf("listing[0] = %q", listing[0])
	}
	if !strings.Contains(listing[2], "3d 4h") || !strings.HasSuffix(listing[2], "  hello world x") {
		t.Fatalf("listing[2] = %q", listing[2])
	}
	// Invalid inputs or missing scrollback are skipped.
	if err := os.WriteFile(filepath.Join(root, idA, "inputs.json"), []byte("null"), 0o644); err != nil {
		t.Fatal(err)
	}
	rows = List()
	if len(rows) != 2 || rows[0].ID != idB {
		t.Fatalf("rows after invalid inputs = %#v", rows)
	}
	if err := os.Remove(filepath.Join(root, idB, "scrollback.jsonl")); err != nil {
		t.Fatal(err)
	}
	if rows = List(); len(rows) != 1 || rows[0].ID != idC {
		t.Fatalf("rows after missing scrollback = %#v", rows)
	}
}

func TestOldCleanupAndInUse(t *testing.T) {
	env := setupChat(t)
	root := filepath.Join(env.home, "chats")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	touch := func(dir string, when time.Time) {
		t.Helper()
		var paths []string
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err == nil {
				paths = append(paths, p)
			}
			return nil
		})
		for _, p := range paths {
			if err := os.Chtimes(p, when, when); err != nil {
				t.Fatal(err)
			}
		}
	}
	makeOld := func(days int) string {
		dir := filepath.Join(root, Identifier())
		if err := os.MkdirAll(filepath.Join(dir, "uploads"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "uploads", "pic.png"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		touch(dir, time.Now().Add(-time.Duration(days)*24*time.Hour))
		return filepath.Base(dir)
	}
	id40 := makeOld(40)
	id20 := makeOld(20)
	id10 := makeOld(10)
	id0 := makeOld(0)
	// Deep nested recent file keeps its chat from being old.
	idNested := makeOld(40)
	deep := filepath.Join(root, idNested, "uploads", "sub")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deep, "fresh.txt"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Current chat is never old, even with an ancient scrollback.
	cur, _ := New(env.work)
	if err := Save(); err != nil {
		t.Fatal(err)
	}
	oldStamp := time.Unix(0, 0)
	touch(Dir(), oldStamp)

	InUse = func(id string, check bool) error {
		if !check {
			t.Errorf("Old should probe with check=true")
		}
		if id == id20 {
			return errors.New("open in another session")
		}
		return nil
	}
	found, err := Old(15)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || filepath.Base(found[0]) != id40 {
		t.Fatalf("Old(15) = %v", found)
	}
	// The extensions.chat.old hook can filter the result.
	hook.After("extensions.chat.old", 0, func(c *hook.Call) {
		out := c.Result.([]string)
		filtered := make([]string, 0, len(out))
		for _, folder := range out {
			if filepath.Base(folder) != id40 {
				filtered = append(filtered, folder)
			}
		}
		c.SetResult(filtered)
	})
	if found, err = Old(15); err != nil || len(found) != 0 {
		t.Fatalf("Old with hook = %v err=%v", found, err)
	}
	hook.Reset()
	count, err := Cleanup(15)
	if err != nil || count != 1 {
		t.Fatalf("Cleanup = %d, %v", count, err)
	}
	if _, err := os.Stat(filepath.Join(root, id40)); !os.IsNotExist(err) {
		t.Fatal("old folder should be deleted")
	}
	for _, id := range []string{id20, id10, id0, idNested, cur.ID} {
		if _, err := os.Stat(filepath.Join(root, id)); err != nil {
			t.Fatalf("folder %s should remain: %v", id, err)
		}
	}
	// Missing chats folder is simply empty.
	Reset()
	config.ResetState()
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if found, err = Old(0); err != nil || len(found) != 0 {
		t.Fatalf("Old missing = %v err=%v", found, err)
	}
	if count, err = Cleanup(0); err != nil || count != 0 {
		t.Fatalf("Cleanup missing = %d, %v", count, err)
	}
}

func TestFarewell(t *testing.T) {
	env := setupChat(t)
	ch, _ := New(env.work)
	if got := Farewell(); got != "" {
		t.Fatalf("unsaved farewell = %q", got)
	}
	if err := Save(); err != nil {
		t.Fatal(err)
	}
	got := Farewell()
	if !strings.Contains(got, "g0lite resume "+ch.ID) || !strings.HasPrefix(got, "To resume the conversation run:\n") {
		t.Fatalf("farewell = %q", got)
	}
}

func TestStartAndEndTasks(t *testing.T) {
	setupChat(t)
	var ended int32
	hook.After("extensions.chat.end", 0, func(c *hook.Call) { atomic.AddInt32(&ended, 1) })
	started := make(chan struct{})
	canceled := make(chan struct{})
	if err := Start(func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		close(canceled)
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("task did not start")
	}
	End()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("End did not cancel task")
	}
	if atomic.LoadInt32(&ended) != 1 {
		t.Fatalf("chat.end hook ran %d times", ended)
	}
	// End called from inside a task does not cancel that task's own context.
	own := make(chan bool, 1)
	if err := Start(func(ctx context.Context) error {
		End()
		select {
		case <-ctx.Done():
			own <- false
		default:
			own <- true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case kept := <-own:
		if !kept {
			t.Fatal("End canceled the calling task")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("task did not finish")
	}
}

func TestOpenResumePath(t *testing.T) {
	env := setupChat(t)
	ch, _ := New(env.work)
	Record("out", "hi\n")
	if err := Save(); err != nil {
		t.Fatal(err)
	}
	id := ch.ID
	Reset()
	config.ResetState()
	// resume with a command: ParseLaunch selects the layer, Open loads the chat
	// and sets the first command.
	rem, err := ParseLaunch([]string{"resume", id, "title demo"})
	if err != nil || len(rem) != 3 {
		t.Fatalf("rem=%v err=%v", rem, err)
	}
	if err := Open(env.work); err != nil {
		t.Fatal(err)
	}
	if ID() != id || !Saved() || len(Events()) != 1 || First() != "title demo" {
		t.Fatalf("ID=%q saved=%v events=%v first=%q", ID(), Saved(), Events(), First())
	}
	if got := TakeFirst(); got != "title demo" || First() != "" {
		t.Fatalf("TakeFirst = %q first=%q", got, First())
	}
	// A plain non-isolated launch has no pending open; Open in a test (no TTY)
	// creates nothing.
	Reset()
	config.ResetState()
	if _, err := ParseLaunch(nil); err != nil {
		t.Fatal(err)
	}
	if err := Open(env.work); err != nil {
		t.Fatal(err)
	}
	if Current() != nil {
		t.Fatalf("piped/non-terminal Open should leave no chat, got %#v", Current())
	}
}
