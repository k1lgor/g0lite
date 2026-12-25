package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/k1lgor/g0lite/internal/config"
)

type testEnv struct {
	home    string // instance home (G0LITE_HOME)
	root    string // installation root
	cwd     string // working directory
	global  string // global config root (config.Personal(""))
	manager *Manager
}

func setupEnv(t *testing.T) *testEnv {
	t.Helper()
	oldHome, oldRoot := config.Home, config.Root
	oldwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	home := filepath.Join(base, "home", ".g0lite")
	root := filepath.Join(base, "app")
	cwd := filepath.Join(base, "home", "work")
	global := filepath.Join(home, "config", ".g0lite")
	for _, dir := range []string{home, root, cwd, filepath.Join(cwd, ".g0lite"), global} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	config.SetDirs(home, root)
	config.ResetState()
	if err := os.Chdir(cwd); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_TOKEN", "")
	t.Cleanup(func() {
		_ = os.Chdir(oldwd)
		config.ResetState()
		config.SetDirs(oldHome, oldRoot)
		Loaded = nil
	})
	return &testEnv{home: home, root: root, cwd: cwd, global: global, manager: NewManager()}
}

func writeTestFile(t *testing.T, file, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSatisfies(t *testing.T) {
	cases := []struct {
		have, wanted string
		met          bool
	}{
		{"1.2", ">=1.2,<2", true},
		{"2.0", ">=1.2,<2", false},
		{"1.2.0", "==1.2", true},
		{"1.3", "1.2", true},
		{"1.1", "1.2", false},
		{"0.1", "", true},
		{"0.1", "*", true},
		{"1.0", "!=1", false},
		{"1", "what", false},
		{"1.2.0", ">=1.2.0", true},
		{"1.2", "<=1.2.0", true},
		{"1.2.1", ">1.2", true},
		{"1.2", ">1.2", false},
		{"1.2", "<1.2.1", true},
		{"1.2", ">=1.0,<2,!=1.5", true},
		{"1.5", ">=1.0,<2,!=1.5", false},
		{"0.1.0", ">=0.1", true},
		{"0.1.0", ">=99", false},
		{"1.0", ">=1.0,", true},
		{"1.0", ">=1.0,  ", true},
		{"1.0", "==1.0.0.0", true},
		{"1.2", ">=1.2 <2", false},
	}
	for _, c := range cases {
		if got := Satisfies(c.have, c.wanted); got != c.met {
			t.Errorf("Satisfies(%q, %q) = %v, want %v", c.have, c.wanted, got, c.met)
		}
	}
}

func TestParseSourceAndSlug(t *testing.T) {
	src, err := ParseSource("Jack/Tools")
	if err != nil {
		t.Fatal(err)
	}
	want := Source{Kind: "github", Author: "Jack", Repo: "Tools"}
	if src != want || src.String() != "github:Jack/Tools" {
		t.Errorf("ParseSource(Jack/Tools) = %+v (%s), want %+v", src, src.String(), want)
	}

	src, err = ParseSource("github:jack/library@v2")
	if err != nil {
		t.Fatal(err)
	}
	if src.Kind != "github" || src.Author != "jack" || src.Repo != "library" || src.Ref != "v2" || src.String() != "github:jack/library@v2" {
		t.Errorf("ParseSource with ref = %+v", src)
	}

	src, err = ParseSource("gitlab:jacob/lib@main")
	if err != nil {
		t.Fatal(err)
	}
	if src.Kind != "gitlab" || src.Ref != "main" {
		t.Errorf("ParseSource other kind = %+v", src)
	}

	for _, bad := range []string{"what", "a/b/c", "Jack/", "/Tools", "Jack//Tools"} {
		if _, err := ParseSource(bad); err == nil || !strings.HasPrefix(err.Error(), "Not a plugin: ") {
			t.Errorf("ParseSource(%q) error = %v, want Not a plugin", bad, err)
		}
	}
	if src, err := ParseSource("Jack/Tools@v2 extra"); err != nil || src.Ref != "v2 extra" {
		t.Errorf("ParseSource with arbitrary ref = %+v, %v", src, err)
	}

	slugs := map[string]string{
		"Jack/My-Lib":             "jack/my_lib",
		"github:Jack/Tools@v2":    "jack/tools",
		"Jack/Tools":              "jack/tools",
		"author/repo with space":  "author/repo_with_space",
		"kind:Author/Repo_name-1": "author/repo_name_1",
	}
	for input, want := range slugs {
		if got := Slug(input); got != want {
			t.Errorf("Slug(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestFoundEnabledClosestWinsAndFolders(t *testing.T) {
	env := setupEnv(t)
	rootGoal := filepath.Join(env.root, "plugins", "g0lite", "goal")
	globalTools := filepath.Join(env.global, "plugins", "acme", "tools")
	projectTools := filepath.Join(env.cwd, ".g0lite", "plugins", "acme", "tools")
	offDir := filepath.Join(env.global, "plugins", "acme", "off")
	writeTestFile(t, filepath.Join(rootGoal, "plugin.json"), `{"name":"g0lite/goal","title":"Goal","version":"0.1.0","g0lite":">=0.1"}`)
	writeTestFile(t, filepath.Join(globalTools, "plugin.json"), `{"title":"home"}`)
	writeTestFile(t, filepath.Join(globalTools, "helpers", "old.py"), "")
	writeTestFile(t, filepath.Join(projectTools, "plugin.json"), `{"title":"project"}`)
	writeTestFile(t, filepath.Join(offDir, "plugin.json"), `{"disabled":true,"dependencies":{"acme/Tools":">=1","x/y":""}}`)
	writeTestFile(t, filepath.Join(offDir, "skills", "hidden", "SKILL.md"), "")
	writeTestFile(t, filepath.Join(offDir, "prompts", "hidden.md"), "hidden")

	found, err := Found()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, name := range sortedNames(found) {
		names = append(names, name)
	}
	if !reflect.DeepEqual(names, []string{"acme/off", "acme/tools", "g0lite/goal"}) {
		t.Fatalf("Found names = %v", names)
	}
	if found["acme/tools"].Path != globalTools || found["acme/tools"].Meta["title"] != "home" {
		t.Errorf("before trust, closest copy = %+v", found["acme/tools"])
	}
	if found["acme/off"].Path != offDir || found["acme/off"].Meta["disabled"] != true {
		t.Errorf("meta without plugin.json or with disabled = %+v", found["acme/off"])
	}
	if _, err := os.Stat(filepath.Join(found["acme/tools"].Path, "helpers", "old.py")); err != nil {
		t.Errorf("global copy should include helpers/old.py: %v", err)
	}

	if err := config.SetTrust(env.cwd, true); err != nil {
		t.Fatal(err)
	}
	found, err = Found()
	if err != nil {
		t.Fatal(err)
	}
	if found["acme/tools"].Path != projectTools || found["acme/tools"].Meta["title"] != "project" {
		t.Errorf("after trust, closest copy = %+v", found["acme/tools"])
	}
	if _, err := os.Stat(filepath.Join(found["acme/tools"].Path, "helpers", "old.py")); !os.IsNotExist(err) {
		t.Errorf("project copy should not include the further copy's files")
	}

	// Enabled follows config toggles and plugin.json disabled.
	writeTestFile(t, filepath.Join(env.global, "config.json"), `{"plugins":{"g0lite/goal":false,"acme/off":true,"acme/tools":false}}`)
	config.ResetState()
	enabled, err := Enabled()
	if err != nil {
		t.Fatal(err)
	}
	var enabledNames []string
	for _, p := range enabled {
		enabledNames = append(enabledNames, p.Name)
	}
	if !reflect.DeepEqual(enabledNames, []string{"acme/off"}) {
		t.Errorf("Enabled = %v, want [acme/off]", enabledNames)
	}

	// Invalid plugins config is an error.
	writeTestFile(t, filepath.Join(env.global, "config.json"), `{"plugins":[]}`)
	config.ResetState()
	if _, err := Enabled(); err == nil || err.Error() != "plugins must be a JSON object" {
		t.Errorf("Enabled invalid config error = %v", err)
	}
	writeTestFile(t, filepath.Join(env.global, "config.json"), `{}`)
	config.ResetState()

	// Folders of loaded plugins, and config hooks seeing plugin prompt folders.
	SetLoaded([]Plugin{{Name: "acme/off", Path: offDir}, {Name: "g0lite/goal", Path: rootGoal}})
	if got := Folders("skills"); !reflect.DeepEqual(got, []string{filepath.Join(offDir, "skills")}) {
		t.Errorf("Folders(skills) = %v", got)
	}
	if got := Folders("prompts"); !reflect.DeepEqual(got, []string{filepath.Join(offDir, "prompts")}) {
		t.Errorf("Folders(prompts) = %v", got)
	}
	if got := Folders("missing"); len(got) != 0 {
		t.Errorf("Folders(missing) = %v", got)
	}
	if got := config.PluginFolders("skills"); !reflect.DeepEqual(got, []string{filepath.Join(offDir, "skills")}) {
		t.Errorf("config.PluginFolders(skills) = %v", got)
	}
	if prompt, err := config.Prompt("hidden"); err != nil || prompt != "hidden" {
		t.Errorf("config.Prompt(hidden) = %q, %v", prompt, err)
	}
}

func TestSwitchSavesOnlyDifferences(t *testing.T) {
	env := setupEnv(t)
	offDir := filepath.Join(env.global, "plugins", "acme", "off")
	toolsDir := filepath.Join(env.global, "plugins", "acme", "tools")
	writeTestFile(t, filepath.Join(offDir, "plugin.json"), `{"disabled":true}`)
	writeTestFile(t, filepath.Join(toolsDir, "plugin.json"), `{}`)
	writeTestFile(t, filepath.Join(env.root, "plugins", "g0lite", "goal", "plugin.json"), `{"name":"g0lite/goal"}`)
	saved := filepath.Join(env.global, "config.json")

	m := env.manager
	readPlugins := func() map[string]any {
		t.Helper()
		data, err := os.ReadFile(saved)
		if err != nil {
			if os.IsNotExist(err) {
				return map[string]any{}
			}
			t.Fatal(err)
		}
		var obj map[string]any
		if err := json.Unmarshal(data, &obj); err != nil {
			t.Fatal(err)
		}
		plugins, _ := obj["plugins"].(map[string]any)
		if plugins == nil {
			plugins = map[string]any{}
		}
		return plugins
	}

	// Already off by its own plugin.json: nothing to save.
	if err := m.Switch("acme/off", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(saved); !os.IsNotExist(err) {
		t.Errorf("switching a plugin to its default should not write config")
	}

	// Turn on a plugin disabled by plugin.json: saved.
	if err := m.Switch("acme/off", true); err != nil {
		t.Fatal(err)
	}
	if got := readPlugins(); !reflect.DeepEqual(got, map[string]any{"acme/off": true}) {
		t.Errorf("after on = %v", got)
	}

	// Back to default: key is taken out.
	if err := m.Switch("acme/off", false); err != nil {
		t.Fatal(err)
	}
	if got := readPlugins(); !reflect.DeepEqual(got, map[string]any{}) {
		t.Errorf("after off = %v", got)
	}

	// Turn off a plugin on by default, then back on: key comes and goes.
	if err := m.Switch("acme/tools", false); err != nil {
		t.Fatal(err)
	}
	if got := readPlugins(); !reflect.DeepEqual(got, map[string]any{"acme/tools": false}) {
		t.Errorf("after tools off = %v", got)
	}
	if err := m.Switch("acme/tools", true); err != nil {
		t.Fatal(err)
	}
	if got := readPlugins(); !reflect.DeepEqual(got, map[string]any{}) {
		t.Errorf("after tools on = %v", got)
	}

	// Unknown plugin.
	if err := m.Switch("acme/nope", true); err == nil || err.Error() != "No plugin acme/nope" {
		t.Errorf("Switch unknown error = %v", err)
	}

	// In a trusted project, the toggle is saved to the user's root for the cwd.
	if err := config.SetTrust(env.cwd, true); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(env.cwd, ".g0lite", "plugins", "acme", "tools", "plugin.json"), `{}`)
	config.ResetState()
	if err := m.Switch("acme/tools", false); err != nil {
		t.Fatal(err)
	}
	projectSaved := filepath.Join(config.Personal(env.cwd), "config.json")
	data, err := os.ReadFile(projectSaved)
	if err != nil {
		t.Fatalf("expected save at %s: %v", projectSaved, err)
	}
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(obj, map[string]any{"plugins": map[string]any{"acme/tools": false}}) {
		t.Errorf("project save = %v", obj)
	}
}

func TestProblems(t *testing.T) {
	env := setupEnv(t)
	globalPlugins := filepath.Join(env.global, "plugins")
	writeTestFile(t, filepath.Join(globalPlugins, "acme", "tools", "plugin.json"), `{}`)
	writeTestFile(t, filepath.Join(globalPlugins, "acme", "versioned", "plugin.json"), `{"version":"1.0"}`)
	writeTestFile(t, filepath.Join(globalPlugins, "acme", "off", "plugin.json"),
		`{"disabled":true,"dependencies":{"acme/Tools":">=1","x/y":""}}`)
	writeTestFile(t, filepath.Join(globalPlugins, "acme", "needs-off", "plugin.json"),
		`{"dependencies":{"acme/off":""}}`)
	writeTestFile(t, filepath.Join(globalPlugins, "acme", "needs-new", "plugin.json"),
		`{"dependencies":{"acme/versioned":">=2"}}`)
	writeTestFile(t, filepath.Join(globalPlugins, "other", "lib", "plugin.json"), `{"version":"2.1"}`)
	writeTestFile(t, filepath.Join(globalPlugins, "other", "lib", ".install.json"),
		`{"source":"github:Jack/Lib","revision":"abc"}`)
	writeTestFile(t, filepath.Join(globalPlugins, "acme", "by-source", "plugin.json"),
		`{"dependencies":{"Jack/Lib":">=2"}}`)

	found, err := Found()
	if err != nil {
		t.Fatal(err)
	}
	if got := Problems(found["acme/off"]); !reflect.DeepEqual(got, []string{
		"needs acme/tools >=1, installed is without a version",
		"needs x/y, which is not installed",
	}) {
		t.Errorf("Problems(acme/off) = %v", got)
	}
	if got := Problems(found["acme/needs-off"]); !reflect.DeepEqual(got, []string{"needs acme/off, which is off"}) {
		t.Errorf("Problems(acme/needs-off) = %v", got)
	}
	if got := Problems(found["acme/needs-new"]); !reflect.DeepEqual(got, []string{"needs acme/versioned >=2, installed is 1.0"}) {
		t.Errorf("Problems(acme/needs-new) = %v", got)
	}
	if got := Problems(found["acme/by-source"]); len(got) != 0 {
		t.Errorf("Problems(acme/by-source) = %v, want none (record source finds other/lib 2.1)", got)
	}

	old := found["acme/off"]
	old.Meta = map[string]any{"version": "1.0", "g0lite": ">=99"}
	if got := Problems(old); !reflect.DeepEqual(got, []string{"needs g0lite >=99, this is 0.1.0"}) {
		t.Errorf("Problems(g0lite fit) = %v", got)
	}

	// Missing version reads as without a version.
	writeTestFile(t, filepath.Join(globalPlugins, "acme", "noversion", "plugin.json"), `{}`)
	found, err = Found()
	if err != nil {
		t.Fatal(err)
	}
	if got := Problems(found["acme/noversion"]); len(got) != 0 {
		t.Errorf("Problems(noversion) = %v", got)
	}
	noVersion := found["acme/noversion"]
	noVersion.Meta = map[string]any{"dependencies": map[string]any{"acme/off": ">=1"}}
	// acme/off is off, so that wins over its missing version.
	if got := Problems(noVersion); !reflect.DeepEqual(got, []string{"needs acme/off, which is off"}) {
		t.Errorf("Problems(dep off) = %v", got)
	}
	noVersion.Meta = map[string]any{"dependencies": map[string]any{"acme/versioned": ">=1"}}
	if got := Problems(noVersion); len(got) != 0 {
		t.Errorf("Problems(satisfied) = %v", got)
	}
	noVersion.Meta = map[string]any{"dependencies": map[string]any{"acme/versioned": "what"}}
	if got := Problems(noVersion); !reflect.DeepEqual(got, []string{"needs acme/versioned what, installed is 1.0"}) {
		t.Errorf("Problems(unreadable requirement) = %v", got)
	}
}
