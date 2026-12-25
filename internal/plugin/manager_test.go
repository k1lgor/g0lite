package plugin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/ui"
)

type repoData struct {
	revision string
	files    map[string]string
	secret   string
}

func buildTarGz(top string, files map[string]string) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		data := []byte(files[name])
		hdr := &tar.Header{Name: top + "/" + name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type testTarEntry struct {
	name     string
	typeflag byte
	linkname string
	body     string
}

func buildEntryTar(t *testing.T, entries []testTarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, entry := range entries {
		typ := entry.typeflag
		if typ == 0 {
			typ = tar.TypeReg
		}
		size := int64(len(entry.body))
		if typ != tar.TypeReg {
			size = 0
		}
		hdr := &tar.Header{Name: entry.name, Mode: 0o644, Size: size, Typeflag: typ, Linkname: entry.linkname}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := tw.Write([]byte(entry.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newGitHubServer(t *testing.T, repos map[string]*repoData) *httptest.Server {
	t.Helper()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		var repo, kind string
		if strings.HasPrefix(path, "/repos/") {
			rest := strings.TrimPrefix(path, "/repos/")
			i := strings.Index(rest, "/tarball/")
			if i < 0 {
				http.NotFound(w, r)
				return
			}
			repo = rest[:i]
			kind = "tar"
		} else {
			trimmed := strings.TrimPrefix(path, "/")
			const suffix = "/plugin.json"
			if !strings.HasSuffix(trimmed, suffix) {
				http.NotFound(w, r)
				return
			}
			trimmed = strings.TrimSuffix(trimmed, suffix)
			parts := strings.Split(trimmed, "/")
			if len(parts) < 3 {
				http.NotFound(w, r)
				return
			}
			repo = parts[0] + "/" + parts[1]
			kind = "raw"
		}
		data, ok := repos[repo]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if data.secret != "" && r.Header.Get("Authorization") != data.secret {
			http.NotFound(w, r)
			return
		}
		if kind == "raw" {
			pj, ok := data.files["plugin.json"]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(pj))
			return
		}
		top := strings.ReplaceAll(repo, "/", "-") + "-" + data.revision
		packed, err := buildTarGz(top, data.files)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		_, _ = w.Write(packed)
	})
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

func testRepos() map[string]*repoData {
	return map[string]*repoData{
		"Jack/Tools": {revision: "aaa1111", files: map[string]string{
			"plugin.json": `{"name":"jack/tools","version":"1.0","g0lite":">=99","dependencies":{"jack/library":">=2"}}`,
			"install.py":  "import pathlib\npathlib.Path('ran').write_text('x')\nprint('set up')\n",
		}},
		"jack/library": {revision: "bbb2222", secret: "token key", files: map[string]string{
			"plugin.json":       `{"version":"1.5"}`,
			"extensions/ext.py": "LOADED = True\n",
		}},
		"jack/bad-name": {revision: "ccc3333", files: map[string]string{
			"plugin.json": `{"name":"Bad Name"}`,
		}},
	}
}

func TestScanReportAndTokenFlow(t *testing.T) {
	env := setupEnv(t)
	srv := newGitHubServer(t, testRepos())
	m := env.manager
	m.RAW = srv.URL
	m.API = srv.URL
	ctx := context.Background()

	rows, err := m.ScanText(ctx, "Jack/Tools")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].Name != "jack/tools" || rows[0].Source != "github:Jack/Tools" || rows[0].Installed ||
		rows[0].Error != "" || rows[0].Depth != 0 {
		t.Errorf("row 0 = %+v", rows[0])
	}
	if !reflect.DeepEqual(rows[0].Warnings, []string{"needs g0lite >=99, this is 0.1.1"}) {
		t.Errorf("row 0 warnings = %v", rows[0].Warnings)
	}
	wantErr := "GitHub answered 404 for jack/library: no such repository or plugin.json, or it needs a token: GITHUB_TOKEN"
	if rows[1].Name != "jack/library" || rows[1].Depth != 1 || rows[1].Error != wantErr || rows[1].Installed {
		t.Errorf("row 1 = %+v", rows[1])
	}
	report := Report(rows)
	wantReport := "jack/tools  1.0  (not installed)\n" +
		"  Warning: needs g0lite >=99, this is 0.1.1\n" +
		"  jack/library    (cannot be installed: " + wantErr + ")"
	if report != wantReport {
		t.Errorf("Report =\n%s\nwant:\n%s", report, wantReport)
	}

	rows, err = m.ScanText(ctx, "jack/bad-name")
	if err != nil {
		t.Fatal(err)
	}
	if rows[0].Name != "Bad Name" ||
		rows[0].Error != "its name must be author/repo in lowercase letters, digits and _" {
		t.Errorf("bad-name row = %+v", rows[0])
	}
	if !strings.HasPrefix(Report(rows), "Bad Name ") {
		t.Errorf("bad-name report = %q", Report(rows))
	}

	// Token flow: asked once on 401/404, tried once, kept for the command.
	asked := 0
	m.Token = func(ctx context.Context) (string, error) {
		asked++
		return "key", nil
	}
	rows, err = m.ScanText(ctx, "jack/library")
	if err != nil {
		t.Fatal(err)
	}
	if rows[0].Error != "" || rows[0].Name != "jack/library" || Report(rows) != "jack/library  1.5  (not installed)" {
		t.Errorf("with token row = %+v report=%q", rows[0], Report(rows))
	}
	if asked != 1 {
		t.Errorf("token asked %d times, want 1", asked)
	}
	if _, err := m.ScanText(ctx, "jack/library"); err != nil {
		t.Fatal(err)
	}
	if asked != 1 {
		t.Errorf("token asked again within command: %d", asked)
	}
	m.ForgetToken()
	if _, err := m.ScanText(ctx, "jack/library"); err != nil {
		t.Fatal(err)
	}
	if asked != 2 {
		t.Errorf("after ForgetToken asked %d times, want 2", asked)
	}
}

func TestGitHubTokenFromEnvironment(t *testing.T) {
	env := setupEnv(t)
	t.Setenv("GITHUB_TOKEN", "key")
	srv := newGitHubServer(t, testRepos())
	m := env.manager
	m.RAW = srv.URL
	m.API = srv.URL
	m.Token = func(ctx context.Context) (string, error) {
		t.Fatal("token dialog should not be asked when GITHUB_TOKEN is set")
		return "", nil
	}
	rows, err := m.ScanText(context.Background(), "jack/library")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Error != "" || rows[0].Name != "jack/library" {
		t.Errorf("rows = %+v", rows)
	}
}

func TestInstallUpdateAndRemove(t *testing.T) {
	env := setupEnv(t)
	t.Setenv("GITHUB_TOKEN", "key")
	repos := testRepos()
	srv := newGitHubServer(t, repos)
	m := env.manager
	m.RAW = srv.URL
	m.API = srv.URL
	ctx := context.Background()

	writeTestFile(t, filepath.Join(env.root, "plugins", "g0lite", "goal", "plugin.json"), `{"name":"g0lite/goal"}`)

	rows, err := m.ScanText(ctx, "Jack/Tools")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[1].Error != "" ||
		!reflect.DeepEqual(rows[1].Warnings, []string{">=2 is asked for, this is 1.5"}) {
		t.Fatalf("scan rows = %+v", rows)
	}

	installed, warnings, err := m.Install(ctx, rows)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(installed, []string{"jack/tools", "jack/library"}) {
		t.Errorf("installed = %v", installed)
	}
	if !reflect.DeepEqual(warnings, []string{"install.py of jack/tools is not run by g0lite"}) {
		t.Errorf("warnings = %v", warnings)
	}
	toolsPath := filepath.Join(env.global, "plugins", "jack", "tools")
	if _, err := os.Stat(filepath.Join(toolsPath, "plugin.json")); err != nil {
		t.Errorf("plugin.json missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(toolsPath, "install.py")); err != nil {
		t.Errorf("install.py missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(toolsPath, "ran")); !os.IsNotExist(err) {
		t.Errorf("install.py must not be run by g0lite")
	}
	found, err := Found()
	if err != nil {
		t.Fatal(err)
	}
	tools, ok := found["jack/tools"]
	if !ok || tools.Path != toolsPath {
		t.Fatalf("found jack/tools = %+v (ok=%v)", tools, ok)
	}
	rec, err := Record(tools)
	if err != nil {
		t.Fatal(err)
	}
	if rec["source"] != "github:Jack/Tools" || rec["revision"] != "aaa1111" {
		t.Errorf("record = %v", rec)
	}
	if p, err := m.Installed("github:jack/tools@v2"); err != nil || p == nil || p.Name != "jack/tools" {
		t.Errorf("Installed = %+v, %v", p, err)
	}
	if got := Problems(tools); !reflect.DeepEqual(got, []string{
		"needs g0lite >=99, this is 0.1.1",
		"needs jack/library >=2, installed is 1.5",
	}) {
		t.Errorf("Problems(tools) = %v", got)
	}

	updated, err := m.Update(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(updated) != 0 {
		t.Errorf("nothing changed, updated = %v", updated)
	}

	repos["jack/library"] = &repoData{revision: "ddd4444", files: map[string]string{
		"plugin.json": `{"version":"2.0"}`,
	}}
	updated, err = m.Update(ctx, "jack/library")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(updated, []string{"jack/library"}) {
		t.Errorf("updated = %v", updated)
	}
	found, err = Found()
	if err != nil {
		t.Fatal(err)
	}
	lib := found["jack/library"]
	if lib.Meta["version"] != "2.0" {
		t.Errorf("library version = %v", lib.Meta["version"])
	}
	if _, err := os.Stat(filepath.Join(lib.Path, "extensions")); !os.IsNotExist(err) {
		t.Errorf("update should replace, not merge: extensions still exists")
	}
	if rec, err := Record(lib); err != nil || rec["revision"] != "ddd4444" {
		t.Errorf("library record = %v, %v", rec, err)
	}
	if got := Problems(tools); !reflect.DeepEqual(got, []string{"needs g0lite >=99, this is 0.1.1"}) {
		t.Errorf("Problems after update = %v", got)
	}

	if _, err := m.Update(ctx, "no/such"); err == nil || err.Error() != "No plugin no/such" {
		t.Errorf("Update unknown error = %v", err)
	}
	writeTestFile(t, filepath.Join(env.global, "plugins", "acme", "hand", "plugin.json"), `{}`)
	if _, err := m.Update(ctx, "acme/hand"); err == nil || err.Error() != "acme/hand was not installed from a source" {
		t.Errorf("Update hand-installed error = %v", err)
	}

	// Remove a bundled plugin is refused; a plugin from the global root is removed with its toggle.
	if err := m.Remove("g0lite/goal"); err == nil || !strings.Contains(err.Error(), "not installed: it can be turned off") {
		t.Errorf("Remove bundled error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.root, "plugins", "g0lite", "goal", "plugin.json")); err != nil {
		t.Errorf("bundled plugin was removed: %v", err)
	}
	if err := m.Switch("jack/tools", false); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove("jack/tools"); err != nil {
		t.Fatal(err)
	}
	found, err = Found()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := found["jack/tools"]; ok {
		t.Errorf("jack/tools still found after remove")
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	plugins, _ := cfg["plugins"].(map[string]any)
	if len(plugins) != 0 {
		t.Errorf("toggle not forgotten: %v", plugins)
	}
	if err := m.Remove("jack/tools"); err == nil || err.Error() != "No plugin jack/tools" {
		t.Errorf("Remove missing error = %v", err)
	}
	if err := m.Remove("jack/library"); err != nil {
		t.Fatal(err)
	}
	found, err = Found()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := found["jack/library"]; ok {
		t.Errorf("jack/library still found after remove")
	}
}

func TestListingChooseEntriesAndWarnings(t *testing.T) {
	env := setupEnv(t)
	writeTestFile(t, filepath.Join(env.root, "plugins", "g0lite", "goal", "plugin.json"),
		`{"name":"g0lite/goal","title":"Goal","description":"desc","version":"0.1.0","g0lite":">=0.1"}`)
	writeTestFile(t, filepath.Join(env.global, "plugins", "acme", "tools", "plugin.json"),
		`{"name":"acme/tools","title":"Tools","description":"Desc","version":"1.0","dependencies":{"acme/dep":""}}`)
	writeTestFile(t, filepath.Join(env.global, "config.json"),
		`{"plugins":{"g0lite/goal":false,"acme/missing":true}}`)
	config.ResetState()

	m := env.manager
	entries, err := m.Listing()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("entries = %+v", entries)
	}
	wantTools := "on   1.0     Tools ! needs acme/dep, which is not installed · Desc"
	if entries[0].Name != "acme/tools" || !entries[0].On || entries[0].Text != wantTools {
		t.Errorf("entry 0 = %+v, want text %q", entries[0], wantTools)
	}
	if entries[1].Name != "g0lite/goal" || entries[1].On || !entries[1].Found ||
		entries[1].Text != "off  0.1.0   Goal · desc" {
		t.Errorf("entry 1 = %+v", entries[1])
	}
	if entries[2].Name != "acme/missing" || entries[2].Found ||
		entries[2].Text != "not installed: plugins install acme/missing" {
		t.Errorf("entry 2 = %+v", entries[2])
	}

	rows := m.ListRows()
	wantRows := []string{
		"acme/tools" + strings.Repeat(" ", 15) + wantTools + ui.CUT,
		"g0lite/goal" + strings.Repeat(" ", 14) + "off  0.1.0   Goal · desc" + ui.CUT,
		"acme/missing" + strings.Repeat(" ", 13) + "not installed: plugins install acme/missing" + ui.CUT,
	}
	if !reflect.DeepEqual(rows, wantRows) {
		t.Errorf("ListRows = %#v\nwant %#v", rows, wantRows)
	}

	choices, on := m.ChooseEntries()
	if len(choices) != 3 {
		t.Fatalf("choices = %+v", choices)
	}
	if choices[0].Text != "acme/tools" || choices[0].Description != wantTools {
		t.Errorf("choice 0 = %+v", choices[0])
	}
	if choices[1].Text != "g0lite/goal" || choices[1].Description != "off  0.1.0   Goal · desc" {
		t.Errorf("choice 1 = %+v", choices[1])
	}
	if on["g0lite/goal"] || !on["acme/tools"] {
		t.Errorf("on map = %v", on)
	}
	if _, ok := on["acme/missing"]; ok {
		t.Errorf("absent plugin should not be in the on map: %v", on)
	}

	warnings, err := Warnings()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(warnings, []string{"Warning: acme/tools needs acme/dep, which is not installed"}) {
		t.Errorf("Warnings = %v", warnings)
	}
	missing, err := Absent()
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 1 || missing[0].Name != "acme/missing" || missing[0].Text != "not installed: plugins install acme/missing" {
		t.Errorf("Absent = %+v", missing)
	}
}

func TestManifestAndDownload(t *testing.T) {
	env := setupEnv(t)
	t.Setenv("GITHUB_TOKEN", "key")
	srv := newGitHubServer(t, testRepos())
	m := env.manager
	m.RAW = srv.URL
	m.API = srv.URL
	ctx := context.Background()

	src, err := ParseSource("jack/library@v2")
	if err != nil {
		t.Fatal(err)
	}
	meta, err := m.Manifest(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	if meta["version"] != "1.5" {
		t.Errorf("manifest = %v", meta)
	}

	dest := filepath.Join(t.TempDir(), "new", "plugin")
	revision, err := m.Download(ctx, src, dest)
	if err != nil {
		t.Fatal(err)
	}
	if revision != "bbb2222" {
		t.Errorf("revision = %q, want bbb2222", revision)
	}
	if data, err := os.ReadFile(filepath.Join(dest, "plugin.json")); err != nil || string(data) != `{"version":"1.5"}` {
		t.Errorf("plugin.json in download = %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(dest, "extensions", "ext.py")); err != nil || string(data) != "LOADED = True\n" {
		t.Errorf("nested file in download = %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "jack-library-bbb2222")); !os.IsNotExist(err) {
		t.Errorf("top-level GitHub folder should be stripped")
	}

	for _, kind := range []string{"gitlab"} {
		other := Source{Kind: kind, Author: "jack", Repo: "library"}
		if _, err := m.Manifest(ctx, other); err == nil || err.Error() != "Unknown plugin source: gitlab:jack/library" {
			t.Errorf("Manifest unknown kind error = %v", err)
		}
		if _, err := m.Download(ctx, other, filepath.Join(t.TempDir(), "x")); err == nil || err.Error() != "Unknown plugin source: gitlab:jack/library" {
			t.Errorf("Download unknown kind error = %v", err)
		}
	}
}

func TestDownloadRejectsUnsafeArchives(t *testing.T) {
	env := setupEnv(t)

	serveTar := func(t *testing.T, packed []byte) *httptest.Server {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(packed)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	download := func(t *testing.T, packed []byte) (string, string, error) {
		t.Helper()
		srv := serveTar(t, packed)
		m := env.manager
		m.API = srv.URL
		dest := filepath.Join(t.TempDir(), "plugin")
		rev, err := m.Download(context.Background(), Source{Kind: "github", Author: "jack", Repo: "evil"}, dest)
		return rev, dest, err
	}

	// Path traversal.
	packed, err := buildTarGz("jack-evil-abc", map[string]string{"../evil.txt": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := download(t, packed); err == nil || !strings.Contains(err.Error(), "unsafe path in archive") {
		t.Errorf("traversal error = %v", err)
	}

	// Absolute path.
	packed = buildEntryTar(t, []testTarEntry{{name: "/evil.txt", body: "x"}})
	if _, _, err := download(t, packed); err == nil || !strings.Contains(err.Error(), "unsafe path in archive") {
		t.Errorf("absolute path error = %v", err)
	}

	// Symlinks and special files are skipped, regular files are kept.
	packed = buildEntryTar(t, []testTarEntry{
		{name: "jack-evil-abc123/ok.txt", body: "ok"},
		{name: "jack-evil-abc123/link", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"},
		{name: "jack-evil-abc123/hard", typeflag: tar.TypeLink, linkname: "/etc/passwd"},
	})
	rev, dest, err := download(t, packed)
	if err != nil {
		t.Fatal(err)
	}
	if rev != "abc123" {
		t.Errorf("revision = %q, want abc123", rev)
	}
	if data, err := os.ReadFile(filepath.Join(dest, "ok.txt")); err != nil || string(data) != "ok" {
		t.Errorf("ok.txt = %q, %v", data, err)
	}
	for _, name := range []string{"link", "hard"} {
		if _, err := os.Lstat(filepath.Join(dest, name)); !os.IsNotExist(err) {
			t.Errorf("%s should not have been extracted", name)
		}
	}

	// Not one top-level folder.
	packed = buildEntryTar(t, []testTarEntry{
		{name: "a.txt", body: "x"},
		{name: "b.txt", body: "x"},
	})
	if _, _, err := download(t, packed); err == nil || !strings.Contains(err.Error(), "does not hold one folder") {
		t.Errorf("multiple roots error = %v", err)
	}
}

func TestScanErrorsAndInstalledState(t *testing.T) {
	env := setupEnv(t)
	srv := newGitHubServer(t, map[string]*repoData{
		"jack/other": {revision: "eee5555", files: map[string]string{
			"plugin.json": `{"name":"jack/taken"}`,
		}},
	})
	m := env.manager
	m.RAW = srv.URL
	m.API = srv.URL
	ctx := context.Background()

	rows, err := m.ScanText(ctx, "not a repo")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Error != "Not a plugin: not a repo. It is named author/repo" ||
		rows[0].Name != "not_a_repo" {
		t.Errorf("invalid source row = %+v", rows)
	}

	writeTestFile(t, filepath.Join(env.global, "plugins", "jack", "taken", "plugin.json"), `{}`)
	rows, err = m.ScanText(ctx, "jack/other")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Name != "jack/taken" || rows[0].Error != "another plugin has this name" {
		t.Errorf("duplicate row = %+v", rows)
	}

	// An installed plugin is read from disk and its dependency on itself is not rescanned;
	// a turned-off installed plugin gets the warning.
	libDir := filepath.Join(env.global, "plugins", "jack", "lib")
	writeTestFile(t, filepath.Join(libDir, "plugin.json"), `{"version":"1.5","dependencies":{"jack/lib":">=1"}}`)
	writeTestFile(t, filepath.Join(libDir, ".install.json"), `{"source":"github:Jack/Lib","revision":"abc"}`)
	writeTestFile(t, filepath.Join(env.global, "config.json"), `{"plugins":{"jack/lib":false}}`)
	config.ResetState()
	rows, err = m.ScanText(ctx, "github:jack/lib")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !rows[0].Installed || rows[0].Name != "jack/lib" || rows[0].Error != "" {
		t.Errorf("installed row = %+v", rows)
	}
	if !reflect.DeepEqual(rows[0].Warnings, []string{"is turned off"}) {
		t.Errorf("installed off warnings = %v", rows[0].Warnings)
	}
	if Report(rows) != "jack/lib  1.5  (installed)\n  Warning: is turned off" {
		t.Errorf("installed report = %q", Report(rows))
	}
}
