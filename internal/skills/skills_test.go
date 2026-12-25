package skills

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/k1lgor/g0lite/internal/config"
)

type testEnv struct {
	t        *testing.T
	userHome string // HOME / USERPROFILE
	home     string // config.Home (~/.g0lite)
	root     string // installation root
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
	config.SetPluginFolders(nil)
	Reset()
	t.Cleanup(func() {
		Reset()
		config.SetPluginFolders(nil)
		config.Home, config.Root = oldHome, oldRoot
	})
	return &testEnv{t: t, userHome: userHome, home: home, root: root}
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

func names(list []Skill) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = s.Name
	}
	return out
}

func byName(t *testing.T, list []Skill, name string) Skill {
	t.Helper()
	for _, s := range list {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("skill %q not found in %v", name, names(list))
	return Skill{}
}

func TestDiscoverClosestWinsAndFrontmatter(t *testing.T) {
	e := newEnv(t)
	cwd := filepath.Join(e.userHome, "work", "project")
	e.write(".g0lite/config/.g0lite/skills/pdf/SKILL.md", "---\nname: PDF\ndescription: far\n---\nbody")
	e.write(".g0lite/config/.g0lite/skills/pdf/nested/SKILL.md", "---\nname: Nested\n---")
	e.write(".g0lite/config/.g0lite/skills/plain/SKILL.md", "no frontmatter")
	e.write(".g0lite/config/.g0lite/plugins/acme/tools/skills/pdf/SKILL.md", "---\ndescription: plugin\n---")
	e.write(".g0lite/config/.g0lite/plugins/acme/tools/skills/long/SKILL.md", "---\ndescription: >\n  two\n  lines "+strings.Repeat("x", 600)+"\n---")
	e.write(".agents/skills/pdf/SKILL.md", "---\ndescription: shared\n---")
	e.abs(filepath.Join(e.root, "skills", "pdf", "SKILL.md"), "---\ndescription: built-in\n---")
	e.abs(filepath.Join(e.root, "skills", "onlyroot", "SKILL.md"), "---\nname: Root Skill\n---")
	near := e.write("work/project/.g0lite/skills/pdf/SKILL.md", "---\nname: PDF\ndescription: \"near: yes\"\n---")
	pluginSkills := filepath.Join(e.home, "config", ".g0lite", "plugins", "acme", "tools", "skills")
	config.SetPluginFolders(func(name string) []string {
		if name == "skills" {
			return []string{pluginSkills}
		}
		return nil
	})
	if err := config.SetTrust(cwd, true); err != nil {
		t.Fatal(err)
	}

	found, err := Discover(cwd)
	if err != nil {
		t.Fatal(err)
	}
	wantOrder := []string{"long", "pdf", "onlyroot", "plain"}
	if got := names(found); !reflect.DeepEqual(got, wantOrder) {
		t.Fatalf("order = %v, want %v", got, wantOrder)
	}
	pdf := byName(t, found, "pdf")
	if pdf.Path != near || pdf.Title != "PDF" || pdf.Description != "near: yes" {
		t.Errorf("pdf = %+v, want the project's copy", pdf)
	}
	if len(pdf.Title) != 3 {
		t.Errorf("pdf title = %q", pdf.Title)
	}
	plain := byName(t, found, "plain")
	if plain.Path != filepath.Join(e.home, "config", ".g0lite", "skills", "plain", "SKILL.md") || plain.Title != "plain" || plain.Description != "" {
		t.Errorf("plain = %+v", plain)
	}
	long := byName(t, found, "long")
	if !strings.HasPrefix(long.Description, "two lines xxx") || utf8.RuneCountInString(long.Description) != 500 {
		t.Errorf("long description = %d chars: %q", utf8.RuneCountInString(long.Description), long.Description)
	}
	root := byName(t, found, "onlyroot")
	if root.Title != "Root Skill" || root.Path != filepath.Join(e.root, "skills", "onlyroot", "SKILL.md") {
		t.Errorf("onlyroot = %+v", root)
	}
	if !filepath.IsAbs(pdf.Path) || !filepath.IsAbs(root.Path) {
		t.Errorf("paths are not absolute: %q, %q", pdf.Path, root.Path)
	}
}

func TestDiscoverSharedFollowsTrustAndPrecedence(t *testing.T) {
	e := newEnv(t)
	cwd := filepath.Join(e.userHome, "work", "project")
	if err := config.SetTrust(cwd, true); err != nil { // trusted from the start, as a session would have it
		t.Fatal(err)
	}
	homeShared := e.write(".agents/skills/shared/SKILL.md", "")
	parent := e.write("work/.agents/skills/shared/SKILL.md", "")

	outside := t.TempDir()
	sharedPath := func(dir string) (string, bool) {
		t.Helper()
		found, err := Discover(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range found {
			if s.Name == "shared" {
				return s.Path, true
			}
		}
		return "", false
	}
	if got, ok := sharedPath(outside); !ok || got != homeShared {
		t.Fatalf("outside shared = %q, %v; want %q", got, ok, homeShared)
	}

	global := e.write(".g0lite/config/.g0lite/skills/shared/SKILL.md", "")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, _ := sharedPath(cwd); got != global {
		t.Fatalf("untrusted shared = %q, want global %q", got, global)
	}
	work := filepath.Join(e.userHome, "work")
	if err := config.SetTrust(work, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := sharedPath(cwd); got != parent {
		t.Fatalf("trusted work shared = %q, want %q", got, parent)
	}
	native := e.write("work/.g0lite/skills/shared/SKILL.md", "")
	if got, _ := sharedPath(cwd); got != native {
		t.Fatalf("native shared = %q, want %q", got, native)
	}
	near := e.write("work/project/.agents/skills/shared/SKILL.md", "")
	if got, _ := sharedPath(cwd); got != near {
		t.Fatalf("project shared = %q, want %q", got, near)
	}
	projectNative := e.write("work/project/.g0lite/skills/shared/SKILL.md", "")
	if got, _ := sharedPath(cwd); got != projectNative {
		t.Fatalf("project native shared = %q, want %q", got, projectNative)
	}
	// disable-model-invocation in the closest copy hides every farther copy.
	e.write("work/project/.g0lite/skills/shared/SKILL.md", "---\ndisable-model-invocation: true\n---")
	if got, ok := sharedPath(cwd); ok {
		t.Fatalf("hidden shared leaked through: %q", got)
	}
	if found, _ := Discover(cwd); len(found) != 0 {
		t.Fatalf("hidden shared leaked through: %v", names(found))
	}
	// The user's own root for the project is closer still, and wins.
	personal := e.abs(filepath.Join(config.Personal(cwd), "skills", "shared", "SKILL.md"), "---\nname: Personal\n---")
	found, err := Discover(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if s := byName(t, found, "shared"); s.Path != personal {
		t.Fatalf("personal shared = %q, want %q", s.Path, personal)
	}
	// Hiding it there hides it everywhere.
	e.abs(filepath.Join(config.Personal(cwd), "skills", "shared", "SKILL.md"), "---\ndisable-model-invocation: TRUE\n---")
	if got, ok := sharedPath(cwd); ok {
		t.Fatalf("hidden personal shared leaked through: %q", got)
	}
}

func TestDiscoverDescriptionCutByCharacters(t *testing.T) {
	e := newEnv(t)
	cwd := filepath.Join(e.userHome, "work", "project")
	desc := strings.Repeat("é", 600)
	e.write(".g0lite/config/.g0lite/skills/wide/SKILL.md", "---\ndescription: "+desc+"\n---")
	found, err := Discover(cwd)
	if err != nil {
		t.Fatal(err)
	}
	s := byName(t, found, "wide")
	if utf8.RuneCountInString(s.Description) != 500 {
		t.Fatalf("description = %d chars", utf8.RuneCountInString(s.Description))
	}
	if s.Description != strings.Repeat("é", 500) {
		t.Fatalf("description is not the first 500 characters")
	}
}

func TestFrontmatter(t *testing.T) {
	cases := []struct {
		text string
		want map[string]string
	}{
		{"no frontmatter", map[string]string{}},
		{"---\nname: PDF\ndescription: far\n---\nbody", map[string]string{"name": "PDF", "description": "far"}},
		{"---\nname: PDF\ndescription: \"near: yes\"\n---", map[string]string{"name": "PDF", "description": "near: yes"}},
		{"---\nname: 'Single'\n---", map[string]string{"name": "Single"}},
		{"---\ndescription: >\n  two\n  lines xxx\n---", map[string]string{"description": "two lines xxx"}},
		{"---\ndescription: |-\n  kept\n  lines\n---", map[string]string{"description": "kept lines"}},
		{"---\ndescription: |+ \n  kept\n---", map[string]string{"description": "kept"}},
		{"---\ndescription: first\n  second\n  third\n---", map[string]string{"description": "first second third"}},
		{"---\ndescription: | not marker\n---", map[string]string{"description": "| not marker"}},
		{"---\ndescription: '>'\n---", map[string]string{"description": ">"}},
		{"---\nname: A\n\ndescription: B\n---", map[string]string{"name": "A", "description": "B"}},
		{"---\n  indented: ignored\n---", map[string]string{"indented": "ignored"}},
		{"---\r\nname: X\r\ndescription: Y\r\n---", map[string]string{"name": "X", "description": "Y"}},
		{"---\nname: A", map[string]string{"name": "A"}},
		{"---\nname: A\nname: B\n---", map[string]string{"name": "B"}},
		{"---\nname: A---B\n---", map[string]string{"name": "A"}},
		{"---\nname: a: b\n---", map[string]string{"name": "a: b"}},
		{"---\nname:   spaced   out  \n---", map[string]string{"name": "spaced out"}},
		{"---\nname: \"\"x\"\"\n---", map[string]string{"name": "x"}},
		{"---\nname : x\n---", map[string]string{"name": "x"}},
		{"---\ndisable-model-invocation: true\n---", map[string]string{"disable-model-invocation": "true"}},
		{"----\nname: X\n---", map[string]string{"name": "X"}},
		{"---", map[string]string{}},
		{"---\n---", map[string]string{}},
		{"---\nname:\n---", map[string]string{"name": ""}},
	}
	for _, tc := range cases {
		if got := frontmatter(tc.text); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("frontmatter(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestLoadOnceListingAndReset(t *testing.T) {
	e := newEnv(t)
	cwd := filepath.Join(e.userHome, "work", "project")
	pdf := e.write(".g0lite/config/.g0lite/skills/pdf/SKILL.md", "---\nname: PDF\ndescription: Read PDFs\n---")
	plain := e.write(".g0lite/config/.g0lite/skills/plain/SKILL.md", "no frontmatter")

	if len(Loaded()) != 0 || Listing() != "" {
		t.Fatalf("cache not empty before Load: %v %q", Loaded(), Listing())
	}
	if err := Load(cwd); err != nil {
		t.Fatal(err)
	}
	want := []Skill{
		{Name: "pdf", Title: "PDF", Description: "Read PDFs", Path: pdf},
		{Name: "plain", Title: "plain", Description: "", Path: plain},
	}
	if got := Loaded(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Loaded = %+v, want %+v", got, want)
	}
	wantListing := pdf + " | PDF | Read PDFs\n" + plain + " | plain | "
	if got := Listing(); got != wantListing {
		t.Fatalf("Listing = %q, want %q", got, wantListing)
	}

	// Filled once: a skill added later shows only after Reset and Load.
	extra := e.write(".g0lite/config/.g0lite/skills/extra/SKILL.md", "---\ndescription: Extra\n---")
	if err := Load(cwd); err != nil {
		t.Fatal(err)
	}
	if got := Loaded(); !reflect.DeepEqual(got, want) {
		t.Fatalf("second Load changed the cache: %+v", got)
	}
	// Loaded hands out a copy.
	got := Loaded()
	got[0].Title = "changed"
	if Loaded()[0].Title != "PDF" {
		t.Fatalf("Loaded shares the cache slice")
	}
	Reset()
	if len(Loaded()) != 0 || Listing() != "" {
		t.Fatalf("Reset left skills: %v %q", Loaded(), Listing())
	}
	if err := Load(cwd); err != nil {
		t.Fatal(err)
	}
	if n := len(Loaded()); n != 3 {
		t.Fatalf("Loaded after Reset = %d skills, want 3", n)
	}
	if got := Listing(); !strings.Contains(got, extra+" | extra | Extra") {
		t.Fatalf("Listing after Reset = %q", got)
	}
}

func TestSkillWithoutNameTakesFolderName(t *testing.T) {
	e := newEnv(t)
	cwd := filepath.Join(e.userHome, "work", "project")
	e.write(".g0lite/config/.g0lite/skills/folder/SKILL.md", "---\nname:\ndescription: \"  quoted  \"\n---")
	found, err := Discover(cwd)
	if err != nil {
		t.Fatal(err)
	}
	s := byName(t, found, "folder")
	if s.Title != "folder" || s.Description != " quoted " { // quotes stripped after words are joined, as in g0lite
		t.Fatalf("skill = %+v", s)
	}
}
