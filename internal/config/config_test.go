package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVariableParsing(t *testing.T) {
	cases := map[string][2]string{
		"NAME=value":            {"NAME", "value"},
		`export FOO="bar baz"`:  {"FOO", "bar baz"},
		"  Q='x'  ":             {"Q", "x"},
		"# comment=not a value": {"", ""},
		"no equals":             {"", ""},
	}
	for line, want := range cases {
		k, v := Variable(line)
		if k != want[0] || v != want[1] {
			t.Errorf("Variable(%q) = (%q,%q), want %v", line, k, v, want)
		}
	}
}

func TestMergeRecursesAndOverrides(t *testing.T) {
	base := map[string]any{"a": map[string]any{"x": 1, "y": 2}, "b": "old"}
	newv := map[string]any{"a": map[string]any{"y": 3, "z": 4}, "b": "new"}
	got := Merge(base, newv)
	am := got["a"].(map[string]any)
	if am["x"] != 1 || am["y"] != 3 || am["z"] != 4 || got["b"] != "new" {
		t.Fatalf("merge = %#v", got)
	}
}

func TestRootsConfigHierarchyLoadSaveForgetAndPrompt(t *testing.T) {
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	t.Setenv("USERPROFILE", userHome)
	project := filepath.Join(userHome, "work", "proj")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	oldWD, _ := os.Getwd()
	if err := os.Chdir(project); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })
	instance := filepath.Join(userHome, ".g0lite")
	app := filepath.Join(instance, "app")
	SetDirs(instance, app)
	ResetState()
	t.Cleanup(ResetState)

	if err := os.MkdirAll(filepath.Join(app, "prompts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "prompts", "x.md"), []byte("app prompt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	global := Personal("")
	if err := os.MkdirAll(global, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Write(filepath.Join(global, "config.json"), `{"a": 1, "nested": {"x": 1, "y": 1}}`); err != nil {
		t.Fatal(err)
	}
	// A trusted project .g0lite root overrides the global root.
	if err := os.MkdirAll(filepath.Join(project, ".g0lite"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(project, ".g0lite", "prompts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".g0lite", "prompts", "x.md"), []byte("project prompt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Write(filepath.Join(project, ".g0lite", "config.json"), `{"nested": {"y": 2}, "b": "project"}`); err != nil {
		t.Fatal(err)
	}
	if err := SetTrust(project, true); err != nil {
		t.Fatal(err)
	}

	// The personal root for the project is the closest and writable; create it to see it.
	if err := os.MkdirAll(Personal(project), 0o755); err != nil {
		t.Fatal(err)
	}
	roots := Roots(project, false)
	if len(roots) < 2 {
		t.Fatalf("roots = %v", roots)
	}
	if roots[0] != Personal(project) || roots[1] != filepath.Join(project, ".g0lite") {
		t.Fatalf("closest roots = %v", roots[:2])
	}
	ResetState()
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg["a"] == nil || cfg["b"] != "project" {
		t.Fatalf("merged cfg = %#v", cfg)
	}
	nested := cfg["nested"].(map[string]any)
	if nested["x"] == nil || nested["y"] == nil {
		t.Fatalf("nested = %#v", nested)
	}
	prompt, err := Prompt("x")
	if err != nil || prompt != "project prompt" {
		t.Fatalf("prompt = %q, %v", prompt, err)
	}
	if err := Save(map[string]any{"c": 3}, true); err != nil {
		t.Fatal(err)
	}
	cfg, _ = Load()
	if cfg["c"] == nil {
		t.Fatalf("save not visible: %#v", cfg)
	}
	if err := Forget("c"); err != nil {
		t.Fatal(err)
	}
	cfg, _ = Load()
	if _, ok := cfg["c"]; ok {
		t.Fatalf("forget failed: %#v", cfg)
	}
}

func TestEnvRoundTrip(t *testing.T) {
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	t.Setenv("USERPROFILE", userHome)
	instance := filepath.Join(userHome, ".g0lite")
	SetDirs(instance, filepath.Join(instance, "app"))
	ResetState()
	t.Cleanup(ResetState)
	if err := os.MkdirAll(Personal(""), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Write(filepath.Join(Personal(""), ".env"), "# comment\nA=1\nexport B='two words'\n"); err != nil {
		t.Fatal(err)
	}
	vars, err := Env()
	if err != nil || vars["A"] != "1" || vars["B"] != "two words" {
		t.Fatalf("Env = %#v, %v", vars, err)
	}
	if err := SetEnv("C", "3"); err != nil {
		t.Fatal(err)
	}
	vars, _ = Env()
	if vars["C"] != "3" || vars["A"] != "1" {
		t.Fatalf("after SetEnv = %#v", vars)
	}
	if Resolve("$C") != "3" || Resolve("plain") != "plain" {
		t.Fatalf("Resolve failed")
	}
}
