package chat

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
)

func TestParseLaunchOptions(t *testing.T) {
	t.Run("error cases", func(t *testing.T) {
		setupChat(t)
		cases := []struct {
			argv []string
			want string
		}{
			{[]string{"--isolated", "--config=[]", "help"}, "--config"},
			{[]string{"--isolated", "--config={", "help"}, "--config"},
			{[]string{"--config"}, "Use --isolated"},
			{[]string{"--isolated=x"}, "Use --isolated"},
			{[]string{"--session=parent", "--isolated", "model"}, "running session"},
			{[]string{"--session=parent", "--config={\"model\":\"x\"}", "model"}, "running session"},
		}
		for _, tc := range cases {
			_, err := ParseLaunch(tc.argv)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ParseLaunch(%v) err = %v, want %q", tc.argv, err, tc.want)
			}
		}
	})

	t.Run("config overrides are process-only", func(t *testing.T) {
		setupChat(t)
		rem, err := ParseLaunch([]string{`--config={"model":"temporary"}`, "model"})
		if err != nil || len(rem) != 1 || rem[0] != "model" {
			t.Fatalf("rem=%v err=%v", rem, err)
		}
		if config.Local() != "" {
			t.Fatalf("local = %q", config.Local())
		}
		settings, err := config.Load()
		if err != nil || settings["model"] != "temporary" {
			t.Fatalf("settings = %#v err=%v", settings, err)
		}
		// A later explicit save persists only its own edit, not the launch override.
		if err := config.Save(map[string]any{"verbosity": "minimal"}, true); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(config.Personal(""), "config.json")
		saved, err := config.Read(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, hasModel := saved["model"]; hasModel || saved["verbosity"] != "minimal" {
			t.Fatalf("saved config = %#v", saved)
		}
	})

	t.Run("forwarding to a running session", func(t *testing.T) {
		env := setupChat(t)
		t.Setenv("G0LITE_SESSION", "envsession")
		rem, err := ParseLaunch([]string{"--session=other", "help"})
		if err != nil || len(rem) != 1 || rem[0] != "help" {
			t.Fatalf("rem=%v err=%v", rem, err)
		}
		opts := ParsedLaunch()
		if !opts.HasSession || opts.Session != "other" || opts.Target != "other" {
			t.Fatalf("opts = %#v", opts)
		}
		if config.Local() != "" {
			t.Fatalf("local = %q", config.Local())
		}
		if err := Open(env.work); err != nil {
			t.Fatal(err)
		}
		if Current() != nil {
			t.Fatal("forwarding Open should not open a chat")
		}
		if id, named := LaunchSession(); !named || id != "other" {
			t.Fatalf("LaunchSession = %q %v", id, named)
		}
	})

	t.Run("launch options bypass inherited session", func(t *testing.T) {
		setupChat(t)
		t.Setenv("G0LITE_SESSION", "envsession")
		rem, err := ParseLaunch([]string{`--config={"model":"x"}`, "model"})
		if err != nil || len(rem) != 1 || rem[0] != "model" {
			t.Fatalf("rem=%v err=%v", rem, err)
		}
		opts := ParsedLaunch()
		if opts.Target != "" {
			t.Fatalf("target = %q, want empty", opts.Target)
		}
		settings, _ := config.Load()
		if settings["model"] != "x" {
			t.Fatalf("settings = %#v", settings)
		}
	})

	t.Run("empty session option runs here", func(t *testing.T) {
		env := setupChat(t)
		t.Setenv("G0LITE_SESSION", "envsession")
		rem, err := ParseLaunch([]string{"--session=", "--isolated", "help"})
		if err != nil || len(rem) != 1 || rem[0] != "help" {
			t.Fatalf("rem=%v err=%v", rem, err)
		}
		opts := ParsedLaunch()
		if !opts.HasSession || opts.Session != "" || opts.Target != "" || !opts.Isolated {
			t.Fatalf("opts = %#v", opts)
		}
		if err := Open(env.work); err != nil {
			t.Fatal(err)
		}
		if Current() == nil || config.Local() != Dir() {
			t.Fatalf("current=%v local=%q dir=%q", Current(), config.Local(), Dir())
		}
	})
}

func TestIsolatedLaunchAndResume(t *testing.T) {
	t.Run("isolated new saves overrides and chat at once", func(t *testing.T) {
		env := setupChat(t)
		values := `{"model":"private","plugins":{"g0lite/goal":false}}`
		rem, err := ParseLaunch([]string{"--isolated", "--config=" + values, "new"})
		if err != nil || len(rem) != 1 || rem[0] != "new" {
			t.Fatalf("rem=%v err=%v", rem, err)
		}
		if config.Local() == "" || !strings.HasPrefix(config.Local(), filepath.Join(env.home, "chats")) {
			t.Fatalf("local = %q", config.Local())
		}
		if _, err := os.Stat(filepath.Join(env.home, "chats")); !os.IsNotExist(err) {
			t.Fatalf("chats folder should not be written before Open: %v", err)
		}
		if err := Open(env.work); err != nil {
			t.Fatal(err)
		}
		id := ID()
		if id == "" || config.Local() != Folder(id) {
			t.Fatalf("id=%q local=%q folder=%q", id, config.Local(), Folder(id))
		}
		dir := Folder(id)
		savedCfg, err := config.Read(filepath.Join(dir, "config.json"))
		if err != nil {
			t.Fatal(err)
		}
		expected := map[string]any{"model": "private", "plugins": map[string]any{"g0lite/goal": false}}
		if !reflect.DeepEqual(savedCfg, expected) {
			t.Fatalf("config.json = %#v, want %#v", savedCfg, expected)
		}
		if !Saved() || Meta()["cwd"] != env.work {
			t.Fatalf("meta=%#v saved=%v", Meta(), Saved())
		}
		for _, file := range []string{"meta.json", "inputs.json", "scrollback.jsonl"} {
			if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
				t.Fatalf("%s missing: %v", file, err)
			}
		}
		inputs, err := readHistory(dir, id)
		if err != nil || len(inputs) != 0 {
			t.Fatalf("inputs=%v err=%v", inputs, err)
		}
		rows, err := Lines(filepath.Join(dir, "scrollback.jsonl"))
		if err != nil || len(rows) != 0 {
			t.Fatalf("scrollback=%v err=%v", rows, err)
		}
		if runtime.GOOS != "windows" {
			st, _ := os.Stat(dir)
			if st.Mode().Perm() != 0o700 {
				t.Fatalf("chat folder mode = %o, want 700", st.Mode().Perm())
			}
		}
		settings, _ := config.Load()
		if settings["model"] != "private" {
			t.Fatalf("settings = %#v", settings)
		}
		// secrets saved under the flag go to the chat's .env
		if err := config.SetEnv("TEST_CHAT_ONLY", "enabled"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, ".env")); err != nil {
			t.Fatalf("chat .env missing: %v", err)
		}
		if _, err := os.Stat(filepath.Join(config.Personal(""), ".env")); !os.IsNotExist(err) {
			t.Fatalf("global .env should not exist: %v", err)
		}
	})

	t.Run("isolated resume missing leaves no chats", func(t *testing.T) {
		env := setupChat(t)
		rem, err := ParseLaunch([]string{"--isolated", `--config={"model":"private"}`, "resume", "missing"})
		if err != nil || len(rem) != 2 || rem[0] != "resume" || rem[1] != "missing" {
			t.Fatalf("rem=%v err=%v", rem, err)
		}
		if config.Local() != Folder("missing") {
			t.Fatalf("local = %q", config.Local())
		}
		err = Open(env.work)
		if err == nil || !strings.Contains(err.Error(), "No chat") {
			t.Fatalf("Open err = %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(env.home, "chats")); !os.IsNotExist(statErr) {
			t.Fatalf("chats folder should not exist: %v", statErr)
		}
	})

	t.Run("resume restored isolated layer and overrides persist", func(t *testing.T) {
		env := setupChat(t)
		if _, err := ParseLaunch([]string{"--isolated", `--config={"model":"saved"}`, "new"}); err != nil {
			t.Fatal(err)
		}
		if err := Open(env.work); err != nil {
			t.Fatal(err)
		}
		id := ID()
		Reset()
		config.ResetState()

		rem, err := ParseLaunch([]string{"resume", id})
		if err != nil || len(rem) != 2 {
			t.Fatalf("rem=%v err=%v", rem, err)
		}
		opts := ParsedLaunch()
		if opts.Isolated || config.Local() != Folder(id) {
			t.Fatalf("opts=%#v local=%q", opts, config.Local())
		}
		if err := Resume(id, "title demo"); err != nil {
			t.Fatal(err)
		}
		if ID() != id || First() != "title demo" {
			t.Fatalf("id=%q first=%q", ID(), First())
		}
		settings, _ := config.Load()
		if settings["model"] != "saved" {
			t.Fatalf("settings = %#v", settings)
		}
		if _, err := os.Stat(filepath.Join(config.Personal(""), "config.json")); !os.IsNotExist(err) {
			t.Fatalf("global config should not be written: %v", err)
		}

		// Launch overrides on resume are persisted into the chat's config.json.
		Reset()
		config.ResetState()
		rem, err = ParseLaunch([]string{`--config={"model":"override"}`, "resume", id})
		if err != nil || len(rem) != 2 {
			t.Fatalf("rem=%v err=%v", rem, err)
		}
		if config.Local() != Folder(id) {
			t.Fatalf("local = %q", config.Local())
		}
		if err := Resume(id, ""); err != nil {
			t.Fatal(err)
		}
		savedCfg, _ := config.Read(filepath.Join(Folder(id), "config.json"))
		if savedCfg["model"] != "override" {
			t.Fatalf("chat config = %#v", savedCfg)
		}
		if _, err := os.Stat(filepath.Join(config.Personal(""), "config.json")); !os.IsNotExist(err) {
			t.Fatalf("global config should not be written: %v", err)
		}
	})

	t.Run("resume normal chat leaves config layer alone", func(t *testing.T) {
		env := setupChat(t)
		ch, _ := New(env.work)
		Record("out", "hi\n")
		if err := Save(); err != nil {
			t.Fatal(err)
		}
		id := ch.ID
		Reset()
		config.ResetState()
		if _, err := ParseLaunch([]string{"resume", id}); err != nil {
			t.Fatal(err)
		}
		if config.Local() != "" {
			t.Fatalf("local = %q, want empty", config.Local())
		}
		if err := Resume(id, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(Folder(id), "config.json")); !os.IsNotExist(err) {
			t.Fatalf("normal chat should have no config.json: %v", err)
		}
	})
}

func TestCloneCopiesOnlyIsolatedLayer(t *testing.T) {
	env := setupChat(t)
	if _, err := ParseLaunch([]string{"--isolated", `--config={"provider":"openrouter","model":"private"}`, "new"}); err != nil {
		t.Fatal(err)
	}
	if err := Open(env.work); err != nil {
		t.Fatal(err)
	}
	if err := config.SetEnv("TEST_CHAT_ONLY", "enabled"); err != nil {
		t.Fatal(err)
	}
	oldID, oldDir := ID(), Dir()
	oldCfg, _ := os.ReadFile(filepath.Join(oldDir, "config.json"))
	oldEnv, _ := os.ReadFile(filepath.Join(oldDir, ".env"))
	Update("title", "Original")
	if err := AppendMessage(map[string]any{"role": "user", "content": "original"}); err == nil {
		// messages.jsonl is not copied into the clone
		_ = AppendMessage(map[string]any{"role": "user", "content": "second"})
	}
	if err := Clone(); err != nil {
		t.Fatal(err)
	}
	newID, newDir := ID(), Dir()
	if newID == oldID || newDir == oldDir {
		t.Fatalf("clone did not make a new chat current: old=%s new=%s", oldID, newID)
	}
	if !Saved() || len(Events()) != 0 || len(History()) != 0 {
		t.Fatalf("clone should be saved and empty: saved=%v events=%v history=%v", Saved(), Events(), History())
	}
	if _, ok := Meta()["title"]; ok {
		t.Fatalf("clone meta should be fresh: %#v", Meta())
	}
	if Meta()["cwd"] != env.work {
		t.Fatalf("clone cwd = %#v, want %q", Meta()["cwd"], env.work)
	}
	newCfg, _ := os.ReadFile(filepath.Join(newDir, "config.json"))
	newEnv, _ := os.ReadFile(filepath.Join(newDir, ".env"))
	if string(newCfg) != string(oldCfg) || string(newEnv) != string(oldEnv) {
		t.Fatalf("clone config/env differ:\n%q vs %q\n%q vs %q", newCfg, oldCfg, newEnv, oldEnv)
	}
	if _, err := os.Stat(filepath.Join(newDir, "messages.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("messages.jsonl should not be copied: %v", err)
	}
	inputs, err := readHistory(newDir, newID)
	if err != nil || len(inputs) != 0 {
		t.Fatalf("clone inputs=%v err=%v", inputs, err)
	}
	if rows, err := Lines(filepath.Join(newDir, "scrollback.jsonl")); err != nil || len(rows) != 0 {
		t.Fatalf("clone scrollback=%v err=%v", rows, err)
	}
	if runtime.GOOS != "windows" {
		if st, _ := os.Stat(filepath.Join(newDir, ".env")); st.Mode().Perm() != 0o600 {
			t.Fatalf(".env mode = %o, want 600", st.Mode().Perm())
		}
		if st, _ := os.Stat(newDir); st.Mode().Perm() != 0o700 {
			t.Fatalf("chat folder mode = %o, want 700", st.Mode().Perm())
		}
	}
	// A source without config.json fails and leaves no partial folder.
	empty := filepath.Join(env.dir, "empty-layer")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	config.SetLocal(empty)
	before, _ := os.ReadDir(filepath.Join(env.home, "chats"))
	if err := Clone(); err == nil {
		t.Fatal("Clone from a source without config.json should fail")
	}
	after, _ := os.ReadDir(filepath.Join(env.home, "chats"))
	if len(after) != len(before) {
		t.Fatalf("failed clone left a folder: %d -> %d", len(before), len(after))
	}
	if ID() != newID {
		t.Fatal("failed clone changed the current chat")
	}
}

func TestChange(t *testing.T) {
	t.Run("valid target and command restart", func(t *testing.T) {
		env := setupChat(t)
		target, _ := New(env.work)
		Record("out", "target\n")
		if err := Save(); err != nil {
			t.Fatal(err)
		}
		targetID := target.ID
		Reset()
		config.ResetState()
		current, _ := New(env.work)
		var gotArgs []string
		var gotResume bool
		calls := 0
		Restart = func(args []string, resume bool) error {
			calls++
			gotArgs, gotResume = append([]string(nil), args...), resume
			return nil
		}
		if err := Change(targetID); err != nil {
			t.Fatal(err)
		}
		if calls != 1 || !reflect.DeepEqual(gotArgs, []string{"resume", targetID}) || gotResume {
			t.Fatalf("Restart args=%v resume=%v calls=%d", gotArgs, gotResume, calls)
		}
		if ID() != current.ID || Saved() || len(Events()) != 0 {
			t.Fatal("Change(check) altered the running chat")
		}
		if err := ChangeCommand(targetID, "title hi"); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(gotArgs, []string{"resume", targetID, "title hi"}) {
			t.Fatalf("ChangeCommand args = %v", gotArgs)
		}
		// Clearing without an isolated layer restarts fresh with no args.
		config.SetLocal("")
		if err := Change(""); err != nil {
			t.Fatal(err)
		}
		if len(gotArgs) != 0 {
			t.Fatalf("fresh restart args = %v", gotArgs)
		}
	})

	t.Run("invalid destination never restarts", func(t *testing.T) {
		env := setupChat(t)
		_, _ = New(env.work)
		calls := 0
		Restart = func(args []string, resume bool) error { calls++; return nil }
		if err := Change("missing"); err == nil || !strings.Contains(err.Error(), "No chat") {
			t.Fatalf("err = %v", err)
		}
		if err := Change("../evil"); err == nil || !strings.Contains(err.Error(), "No chat") {
			t.Fatalf("err = %v", err)
		}
		if calls != 0 {
			t.Fatalf("Restart called %d times", calls)
		}
	})

	t.Run("refused by busy hook", func(t *testing.T) {
		env := setupChat(t)
		target, _ := New(env.work)
		if err := Save(); err != nil {
			t.Fatal(err)
		}
		Reset()
		config.ResetState()
		_, _ = New(env.work)
		calls := 0
		Restart = func(args []string, resume bool) error { calls++; return nil }
		hook.Before("extensions.chat.change", 0, func(c *hook.Call) {
			c.SetError(errors.New("A message is being answered. Press Esc to interrupt it first."))
		})
		if err := Change(target.ID); err == nil || !strings.Contains(err.Error(), "A message is being answered") {
			t.Fatalf("busy err = %v", err)
		}
		if calls != 0 {
			t.Fatal("Restart should not be called when change is refused")
		}
	})

	t.Run("missing restart callback", func(t *testing.T) {
		env := setupChat(t)
		target, _ := New(env.work)
		if err := Save(); err != nil {
			t.Fatal(err)
		}
		Reset()
		config.ResetState()
		_, _ = New(env.work)
		Restart = nil
		if err := Change(target.ID); err == nil || err.Error() != "restart unavailable" {
			t.Fatalf("Change(id) err = %v", err)
		}
		if err := Change(""); err == nil || err.Error() != "restart unavailable" {
			t.Fatalf("Change(\"\") err = %v", err)
		}
	})

	t.Run("clear clones isolated layer and preserves isolated flag", func(t *testing.T) {
		env := setupChat(t)
		if _, err := ParseLaunch([]string{"--isolated", `--config={"model":"private"}`, "new"}); err != nil {
			t.Fatal(err)
		}
		if err := Open(env.work); err != nil {
			t.Fatal(err)
		}
		if err := config.SetEnv("TEST_CHAT_ONLY", "enabled"); err != nil {
			t.Fatal(err)
		}
		oldID := ID()
		oldCfg, _ := os.ReadFile(filepath.Join(Dir(), "config.json"))
		oldEnv, _ := os.ReadFile(filepath.Join(Dir(), ".env"))
		var gotArgs []string
		Restart = func(args []string, resume bool) error {
			gotArgs = append([]string(nil), args...)
			return nil
		}
		if err := Change(""); err != nil {
			t.Fatal(err)
		}
		if len(gotArgs) != 3 || gotArgs[0] != "--isolated" || gotArgs[1] != "resume" {
			t.Fatalf("args = %v", gotArgs)
		}
		newID := gotArgs[2]
		if newID == oldID || !isAlnum(newID) {
			t.Fatalf("new id = %q", newID)
		}
		newDir := Folder(newID)
		if _, err := os.Stat(newDir); err != nil {
			t.Fatalf("cloned folder missing: %v", err)
		}
		cfg, _ := os.ReadFile(filepath.Join(newDir, "config.json"))
		envData, _ := os.ReadFile(filepath.Join(newDir, ".env"))
		if string(cfg) != string(oldCfg) || string(envData) != string(oldEnv) {
			t.Fatalf("cloned config/env mismatch")
		}
		if ID() != oldID {
			t.Fatal("Change should leave the running chat until the process is replaced")
		}
	})

	t.Run("clear clones saved isolated chat without isolated flag", func(t *testing.T) {
		env := setupChat(t)
		if _, err := ParseLaunch([]string{"--isolated", `--config={"model":"private"}`, "new"}); err != nil {
			t.Fatal(err)
		}
		if err := Open(env.work); err != nil {
			t.Fatal(err)
		}
		id := ID()
		Reset()
		config.ResetState()
		if _, err := ParseLaunch([]string{"resume", id}); err != nil {
			t.Fatal(err)
		}
		if err := Load(id, false); err != nil {
			t.Fatal(err)
		}
		if Isolated() {
			t.Fatal("resumed isolated chat without --isolated should not be flag-isolated")
		}
		var gotArgs []string
		Restart = func(args []string, resume bool) error {
			gotArgs = append([]string(nil), args...)
			return nil
		}
		if err := Change(""); err != nil {
			t.Fatal(err)
		}
		if len(gotArgs) != 2 || gotArgs[0] != "resume" || !isAlnum(gotArgs[1]) || gotArgs[1] == id {
			t.Fatalf("args = %v", gotArgs)
		}
		if _, err := os.Stat(filepath.Join(Folder(gotArgs[1]), "config.json")); err != nil {
			t.Fatalf("cloned config missing: %v", err)
		}
	})
}

func TestRestartArgsStayRule(t *testing.T) {
	t.Run("saved chat prepends resume", func(t *testing.T) {
		env := setupChat(t)
		ch, _ := New(env.work)
		if err := Save(); err != nil {
			t.Fatal(err)
		}
		got := RestartArgs([]string{"continue"}, true)
		if !reflect.DeepEqual(got, []string{"resume", ch.ID, "continue"}) {
			t.Fatalf("RestartArgs = %v", got)
		}
		if got := RestartArgs([]string{"help"}, false); !reflect.DeepEqual(got, []string{"help"}) {
			t.Fatalf("RestartArgs resume=false = %v", got)
		}
	})
	t.Run("isolated and hook", func(t *testing.T) {
		env := setupChat(t)
		if _, err := ParseLaunch([]string{"--isolated", "new"}); err != nil {
			t.Fatal(err)
		}
		if err := Open(env.work); err != nil {
			t.Fatal(err)
		}
		id := ID()
		got := RestartArgs(nil, true)
		if !reflect.DeepEqual(got, []string{"--isolated", "resume", id}) {
			t.Fatalf("RestartArgs = %v", got)
		}
		hook.After("extensions.chat.restart", 0, func(c *hook.Call) {
			args := c.Result.([]string)
			c.SetResult(append(args, "--extra"))
		})
		got = RestartArgs([]string{"x"}, true)
		if !reflect.DeepEqual(got, []string{"--isolated", "resume", id, "x", "--extra"}) {
			t.Fatalf("RestartArgs with hook = %v", got)
		}
	})
	t.Run("unsaved chat unchanged", func(t *testing.T) {
		env := setupChat(t)
		_, _ = New(env.work)
		got := RestartArgs([]string{"a", "b"}, true)
		if !reflect.DeepEqual(got, []string{"a", "b"}) {
			t.Fatalf("RestartArgs = %v", got)
		}
	})
}

func TestResumeSetsFirst(t *testing.T) {
	env := setupChat(t)
	ch, _ := New(env.work)
	if err := Save(); err != nil {
		t.Fatal(err)
	}
	id := ch.ID
	Reset()
	config.ResetState()
	if err := Resume(id, "/help"); err != nil {
		t.Fatal(err)
	}
	if First() != "/help" || ID() != id {
		t.Fatalf("first=%q id=%q", First(), ID())
	}
	if got := TakeFirst(); got != "/help" || First() != "" {
		t.Fatalf("TakeFirst = %q first=%q", got, First())
	}
}

func TestOpenNonTerminalAndResumeWord(t *testing.T) {
	env := setupChat(t)
	if _, err := ParseLaunch([]string{"resume"}); err != nil {
		t.Fatal(err)
	}
	if err := Open(env.work); err != nil {
		t.Fatal(err)
	}
	if Current() != nil {
		t.Fatal("resume without id should not open a chat in Open")
	}
	Reset()
	config.ResetState()
	if _, err := ParseLaunch(nil); err != nil {
		t.Fatal(err)
	}
	if err := Open(env.work); err != nil {
		t.Fatal(err)
	}
	if Current() != nil {
		t.Fatal("non-terminal Open should not create a chat")
	}
}
