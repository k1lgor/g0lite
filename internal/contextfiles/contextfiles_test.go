package contextfiles

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/k1lgor/g0lite/internal/config"
)

type testEnv struct {
	t        *testing.T
	userHome string // HOME / USERPROFILE
	home     string // config.Home (~/.g0lite)
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	oldHome, oldRoot := config.Home, config.Root
	userHome := t.TempDir()
	home := filepath.Join(userHome, ".g0lite")
	root := filepath.Join(t.TempDir(), "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", userHome)
	t.Setenv("USERPROFILE", userHome)
	config.Home, config.Root = home, root
	t.Cleanup(func() { config.Home, config.Root = oldHome, oldRoot })
	return &testEnv{t: t, userHome: userHome, home: home}
}

func (e *testEnv) abs(path, text string) string {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		e.t.Fatal(err)
	}
	return path
}

func (e *testEnv) write(rel, text string) string {
	e.t.Helper()
	return e.abs(filepath.Join(e.userHome, filepath.FromSlash(rel)), text)
}

// mine returns the files of list that lie under the temporary user home.
func (e *testEnv) mine(list []string) []string {
	var out []string
	for _, file := range list {
		rel, err := filepath.Rel(e.userHome, file)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			out = append(out, file)
		}
	}
	return out
}

func block(path, content string) string {
	return `<file path="` + path + `">` + "\n" + content + "\n</file>"
}

func TestFilesAndText(t *testing.T) {
	e := newEnv(t)
	cwd := filepath.Join(e.userHome, "work", "project")
	outside := t.TempDir()
	projectConfig := e.write("work/project/.g0lite/AGENTS.md", "project config")
	projectAgents := e.write("work/project/AGENTS.md", "project")
	homeAgents := e.write("AGENTS.md", "home")
	globalAgents := e.write(".g0lite/config/.g0lite/AGENTS.md", "user config")
	if err := config.SetTrust(cwd, true); err != nil {
		t.Fatal(err)
	}
	want := []string{projectConfig, projectAgents, globalAgents}
	if got := e.mine(Files(cwd)); !reflect.DeepEqual(got, want) {
		t.Fatalf("files = %q, want %q", got, want)
	}
	if got := e.mine(Files(outside)); !reflect.DeepEqual(got, []string{globalAgents}) {
		t.Fatalf("outside files = %q, want [%q]", got, globalAgents)
	}

	// Trusting the home folder brings its own AGENTS.md and the .g0lite one;
	// the user's own root for the project is closest of all.
	if err := config.SetTrust(e.userHome, true); err != nil {
		t.Fatal(err)
	}
	mine := e.abs(filepath.Join(config.Personal(cwd), "AGENTS.md"), "mine")
	want = []string{mine, projectConfig, projectAgents, homeAgents, globalAgents}
	if got := e.mine(Files(cwd)); !reflect.DeepEqual(got, want) {
		t.Fatalf("files = %q, want %q", got, want)
	}
	if got := e.mine(Files(outside)); !reflect.DeepEqual(got, []string{globalAgents}) {
		t.Fatalf("outside files = %q, want [%q]", got, globalAgents)
	}

	// Text joins the files with the closest last, each in a file tag.
	text, err := Text(cwd)
	if err != nil {
		t.Fatal(err)
	}
	wantText := strings.Join([]string{
		block(globalAgents, "user config"),
		block(homeAgents, "home"),
		block(projectAgents, "project"),
		block(projectConfig, "project config"),
		block(mine, "mine"),
	}, "\n\n")
	if text != wantText {
		t.Fatalf("text = %q\nwant %q", text, wantText)
	}
	text, err = Text(outside)
	if err != nil {
		t.Fatal(err)
	}
	if want := block(globalAgents, "user config"); text != want {
		t.Fatalf("outside text = %q, want %q", text, want)
	}
}

func TestUntrustedFolderIsNotContext(t *testing.T) {
	e := newEnv(t)
	cwd := filepath.Join(e.userHome, "work", "project")
	e.write("work/project/.g0lite/AGENTS.md", "project config")
	e.write("work/project/AGENTS.md", "project")
	global := e.write(".g0lite/config/.g0lite/AGENTS.md", "global")
	mine := e.abs(filepath.Join(config.Personal(cwd), "AGENTS.md"), "mine")

	for _, trusted := range []*bool{nil, new(bool)} {
		if trusted != nil {
			if err := config.SetTrust(cwd, *trusted); err != nil {
				t.Fatal(err)
			}
		}
		want := []string{mine, global}
		if got := e.mine(Files(cwd)); !reflect.DeepEqual(got, want) {
			t.Fatalf("trusted=%v: files = %q, want %q", trusted, got, want)
		}
	}
	if err := config.SetTrust(cwd, true); err != nil {
		t.Fatal(err)
	}
	want := []string{mine, filepath.Join(cwd, ".g0lite", "AGENTS.md"), filepath.Join(cwd, "AGENTS.md"), global}
	if got := e.mine(Files(cwd)); !reflect.DeepEqual(got, want) {
		t.Fatalf("trusted files = %q, want %q", got, want)
	}
}

func TestTextTrimsContentAndEmptyFile(t *testing.T) {
	e := newEnv(t)
	cwd := filepath.Join(e.userHome, "work", "project")
	if err := config.SetTrust(cwd, true); err != nil {
		t.Fatal(err)
	}
	padded := e.write("work/project/AGENTS.md", "  \n  padded text \t\n\n")
	empty := e.write("work/project/.g0lite/AGENTS.md", "")
	global := e.write(".g0lite/config/.g0lite/AGENTS.md", "global\n")
	text, err := Text(cwd)
	if err != nil {
		t.Fatal(err)
	}
	want := block(global, "global") + "\n\n" + block(padded, "padded text") + "\n\n" + block(empty, "")
	if text != want {
		t.Fatalf("text = %q\nwant %q", text, want)
	}
}

func TestNothingToSay(t *testing.T) {
	e := newEnv(t)
	cwd := filepath.Join(e.userHome, "work", "project")
	if got := e.mine(Files(cwd)); len(got) != 0 {
		t.Fatalf("files = %q, want none", got)
	}
	if len(Files(cwd)) != 0 {
		t.Fatalf("files = %q, want none", Files(cwd))
	}
	text, err := Text(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if text != "" {
		t.Fatalf("text = %q, want empty", text)
	}
}

func TestCwdForms(t *testing.T) {
	e := newEnv(t)
	cwd := filepath.Join(e.userHome, "work", "project")
	if err := config.SetTrust(cwd, true); err != nil {
		t.Fatal(err)
	}
	global := e.write(".g0lite/config/.g0lite/AGENTS.md", "global")
	mine := e.abs(filepath.Join(config.Personal(cwd), "AGENTS.md"), "mine")
	project := e.write("work/project/AGENTS.md", "project")
	want := []string{mine, project, global}

	if got := e.mine(Files(cwd + string(filepath.Separator))); !reflect.DeepEqual(got, want) {
		t.Fatalf("trailing separator: files = %q, want %q", got, want)
	}
	if got := e.mine(Files(cwd + string(filepath.Separator) + "sub" + string(filepath.Separator) + "..")); !reflect.DeepEqual(got, want) {
		t.Fatalf("unclean path: files = %q, want %q", got, want)
	}
	t.Chdir(cwd)
	if got := e.mine(Files("")); !reflect.DeepEqual(got, want) {
		t.Fatalf("empty cwd: files = %q, want %q", got, want)
	}
	if got := e.mine(Files(".")); !reflect.DeepEqual(got, want) {
		t.Fatalf("relative cwd: files = %q, want %q", got, want)
	}
}
