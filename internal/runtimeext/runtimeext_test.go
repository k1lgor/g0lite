package runtimeext

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/plugin"
	"github.com/k1lgor/g0lite/internal/tool"
)

const helperEnv = "G0LITE_TEST_EXT_HELPER"

// TestRuntimeExtHelperProcess is the child process of the extension tests. It
// speaks the protocol on stdin/stdout when helperEnv is set; otherwise it is a
// no-op test.
func TestRuntimeExtHelperProcess(t *testing.T) {
	if os.Getenv(helperEnv) != "1" {
		return
	}
	enc := json.NewEncoder(os.Stdout)
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 4096), 1<<20)
	for sc.Scan() {
		var req map[string]any
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			continue
		}
		id := 0
		if v, ok := req["id"].(float64); ok {
			id = int(v)
		}
		typ, _ := req["type"].(string)
		name, _ := req["name"].(string)
		reply := map[string]any{"id": id}
		switch typ {
		case "initialize":
			reply["protocol"] = 1
			if os.Getenv("GOLITE_TEST_EXT_DYNAMIC") == "1" {
				reply["commands"] = []map[string]any{{"name": "dynamic-cmd", "description": "dynamic command"}}
				reply["tools"] = []map[string]any{{
					"name":        "dynamic_tool",
					"description": "dynamic tool",
					"parameters":  map[string]any{"type": "object", "properties": map[string]any{"x": map[string]any{"type": "string"}}},
				}}
			}
		case "command":
			args, _ := req["args"].(string)
			switch name {
			case "demo", "dynamic-cmd":
				reply["output"] = "demo:" + args
				reply["code"] = 0
			case "code3":
				reply["output"] = "three"
				reply["code"] = 3
			case "fail":
				reply["error"] = "boom"
			default:
				reply["error"] = "unknown command " + name
			}
		case "tool":
			args, _ := req["args"].(map[string]any)
			switch name {
			case "echo_tool", "dynamic_tool":
				reply["text"] = "echo:" + args["x"].(string)
				reply["ok"] = true
			case "fail_tool":
				reply["error"] = "tool boom"
			default:
				reply["error"] = "unknown tool " + name
			}
		}
		_ = enc.Encode(reply)
	}
}

func setup(t *testing.T) (home, root, cwd string) {
	t.Helper()
	base := t.TempDir()
	home = filepath.Join(base, "home")
	root = filepath.Join(base, "app")
	cwd = filepath.Join(base, "work")
	for _, d := range []string{home, root, cwd} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(helperEnv, "1")
	t.Setenv("G0LITE_HOME", home)
	config.SetDirs(home, root)
	config.ResetState()
	command.Reset()
	hook.Reset()
	plugin.SetLoaded(nil)
	ResetForTest()
	t.Cleanup(func() {
		StopAll()
		ResetForTest()
		command.Reset()
		hook.Reset()
		config.ResetState()
		plugin.SetLoaded(nil)
	})
	return home, root, cwd
}

func helperCommand() []string {
	return []string{os.Args[0], "-test.run=^TestRuntimeExtHelperProcess$"}
}

func writeExtension(t *testing.T, base, name string, m Manifest) string {
	t.Helper()
	dir := filepath.Join(base, "extensions", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestName), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func captureUI(t *testing.T) *[]string {
	t.Helper()
	var lines []string
	hook.Before("core.ui.write", -1000, func(c *hook.Call) {
		if text, ok := c.Args[0].(string); ok {
			lines = append(lines, text)
		}
		c.SetResult(nil)
	})
	return &lines
}

func TestRuntimeExtensionStaticCommandsAndTools(t *testing.T) {
	home, _, _ := setup(t)
	global := filepath.Join(home, "config", ".g0lite")
	writeExtension(t, global, "demo", Manifest{
		Name:    "demo",
		Command: helperCommand(),
		Commands: &[]CommandSpec{
			{Name: "demo", Description: "demo command"},
			{Name: "code3", Description: "code three"},
			{Name: "fail", Description: "fails"},
		},
		Tools: &[]ToolSpec{
			{Name: "echo_tool", Description: "echo", Parameters: map[string]any{"type": "object"}},
			{Name: "fail_tool", Description: "fails"},
		},
	})
	Load()
	if got := Loaded(); len(got) != 1 || got[0] != "demo" {
		t.Fatalf("Loaded = %v", got)
	}
	out := captureUI(t)

	code, err := command.Run("demo hello world")
	if err != nil || code != 0 {
		t.Fatalf("demo = %d, %v", code, err)
	}
	if len(*out) != 1 || (*out)[0] != "demo:hello world" {
		t.Fatalf("demo output = %q", *out)
	}

	code, err = command.Run("code3")
	if err != nil || code != 3 {
		t.Fatalf("code3 = %d, %v", code, err)
	}

	code, err = command.Run("fail")
	if err == nil || code != 1 || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("fail = %d, %v", code, err)
	}

	tools := tool.List()
	et, ok := tools["echo_tool"]
	if !ok {
		t.Fatalf("echo_tool not registered: %v", tools)
	}
	res, err := et.Run(context.Background(), map[string]any{"x": "abc"})
	if err != nil || res.Text != "echo:abc" || res.OK == nil || !*res.OK {
		t.Fatalf("echo_tool = %+v, %v", res, err)
	}
	ft, ok := tools["fail_tool"]
	if !ok {
		t.Fatalf("fail_tool not registered")
	}
	if _, err := ft.Run(context.Background(), map[string]any{}); err == nil || !strings.Contains(err.Error(), "tool boom") {
		t.Fatalf("fail_tool err = %v", err)
	}

	// A second call reuses the running worker.
	code, err = command.Run("demo again")
	if err != nil || code != 0 {
		t.Fatalf("demo again = %d, %v", code, err)
	}
	if len(*out) != 3 || (*out)[2] != "demo:again" {
		t.Fatalf("second demo output = %q", *out)
	}
}

func TestRuntimeExtensionDynamicHandshake(t *testing.T) {
	home, _, _ := setup(t)
	t.Setenv("GOLITE_TEST_EXT_DYNAMIC", "1")
	global := filepath.Join(home, "config", ".g0lite")
	writeExtension(t, global, "dyn", Manifest{
		Name:    "dyn",
		Command: helperCommand(),
	})
	Load()
	if _, ok := command.Find("dynamic-cmd"); !ok {
		t.Fatalf("dynamic-cmd not registered")
	}
	out := captureUI(t)
	code, err := command.Run("dynamic-cmd")
	if err != nil || code != 0 {
		t.Fatalf("dynamic-cmd = %d, %v", code, err)
	}
	if len(*out) != 1 || (*out)[0] != "demo:" {
		t.Fatalf("dynamic-cmd output = %q", *out)
	}
	dt, ok := tool.List()["dynamic_tool"]
	if !ok {
		t.Fatalf("dynamic_tool not registered")
	}
	res, err := dt.Run(context.Background(), map[string]any{"x": "q"})
	if err != nil || res.Text != "echo:q" {
		t.Fatalf("dynamic_tool = %+v, %v", res, err)
	}
}

func TestRuntimeExtensionConfigDisablesLoad(t *testing.T) {
	home, _, _ := setup(t)
	global := filepath.Join(home, "config", ".g0lite")
	writeExtension(t, global, "demo", Manifest{
		Name:     "demo",
		Command:  helperCommand(),
		Commands: &[]CommandSpec{{Name: "demo"}},
	})
	if err := os.WriteFile(filepath.Join(global, "config.json"), []byte(`{"runtime_extensions": false}`), 0o644); err != nil {
		t.Fatal(err)
	}
	config.ResetState()
	Load()
	if len(Loaded()) != 0 {
		t.Fatalf("loaded despite runtime_extensions false: %v", Loaded())
	}
	if _, ok := command.Find("demo"); ok {
		t.Fatalf("demo command registered while disabled")
	}
}

func TestRuntimeExtensionClosestRootWins(t *testing.T) {
	home, root, _ := setup(t)
	// Installation root (farther) and global root (closer) both define "demo".
	writeExtension(t, root, "demo", Manifest{
		Name:     "demo",
		Command:  helperCommand(),
		Commands: &[]CommandSpec{{Name: "demo", Description: "from root"}},
	})
	global := filepath.Join(home, "config", ".g0lite")
	writeExtension(t, global, "demo", Manifest{
		Name:     "demo",
		Command:  helperCommand(),
		Commands: &[]CommandSpec{{Name: "demo", Description: "from global"}},
	})
	Load()
	cmd, ok := command.Find("demo")
	if !ok || cmd.Description != "from global" {
		t.Fatalf("closest root should win: %+v, %v", cmd, ok)
	}
}

func TestRuntimeExtensionEnabledFalseAndBadManifest(t *testing.T) {
	home, _, _ := setup(t)
	global := filepath.Join(home, "config", ".g0lite")
	disabled := false
	writeExtension(t, global, "off", Manifest{
		Name:     "off",
		Enabled:  &disabled,
		Command:  helperCommand(),
		Commands: &[]CommandSpec{{Name: "off-cmd"}},
	})
	writeExtension(t, global, "bad", Manifest{Name: "bad"}) // no command
	Load()
	if len(Loaded()) != 0 {
		t.Fatalf("loaded = %v, want none", Loaded())
	}
}
