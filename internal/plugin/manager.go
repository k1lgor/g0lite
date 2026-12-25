package plugin

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/ui"
)

// Record is the file an installed plugin carries: the source it came from and its revision there.
const RecordFile = ".install.json"

// Record returns what was noted when the plugin was installed; empty for one
// put there by hand or built in.
func Record(p Plugin) (map[string]any, error) {
	file := filepath.Join(p.Path, RecordFile)
	st, err := os.Stat(file)
	if err != nil || st.IsDir() {
		return map[string]any{}, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return jsonv.ParseObject(string(data), file)
}

// Row is one plugin of a scan: a source and as much of what it brings as could
// be read without installing it.
type Row struct {
	Source    string
	Name      string
	Depth     int
	Meta      map[string]any
	Installed bool
	Error     string
	Warnings  []string
}

// Entry is one row of the plugin listing, for the dialog and plain list.
type Entry struct {
	Name  string
	Text  string
	Found bool
	On    bool
}

// Choice is one dialog entry: text returned and its description.
type Choice struct {
	Text        string
	Description string
}

// Manager checks, installs, updates and removes plugins. Plugins are installed
// under GlobalRoot/plugins/<author>/<repo>; GlobalRoot defaults to the global
// config root, config.Personal("").
type Manager struct {
	Client     *http.Client
	GlobalRoot string
	// RAW is the GitHub raw files base (plugin.json); API is the GitHub API base (tarballs).
	RAW string
	API string
	// Token, when set, is asked for a GitHub token after a 401/404 without one.
	// The token it returns is used for the rest of the command and not saved;
	// call ForgetToken when the command ends.
	Token func(ctx context.Context) (string, error)

	mu    sync.Mutex
	token string
}

// NewManager returns a Manager for the global config root with a 60 second HTTP timeout.
func NewManager() *Manager {
	return &Manager{
		Client:     &http.Client{Timeout: 60 * time.Second},
		GlobalRoot: config.Personal(""),
		RAW:        RAW,
		API:        API,
	}
}

func (m *Manager) client() *http.Client {
	if m.Client != nil {
		return m.Client
	}
	return &http.Client{Timeout: 60 * time.Second}
}

func (m *Manager) rawURL() string {
	if m.RAW != "" {
		return m.RAW
	}
	return RAW
}

func (m *Manager) apiURL() string {
	if m.API != "" {
		return m.API
	}
	return API
}

func (m *Manager) root() string {
	if m.GlobalRoot != "" {
		return m.GlobalRoot
	}
	return config.Personal("")
}

// ForgetToken drops a token asked for during the command that needed it.
func (m *Manager) ForgetToken() {
	m.mu.Lock()
	m.token = ""
	m.mu.Unlock()
}

func (m *Manager) currentToken() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.token
}

func (m *Manager) setToken(token string) {
	m.mu.Lock()
	m.token = token
	m.mu.Unlock()
}

// fits reports what to say when a plugin.json asks for another version than this one.
func fits(meta map[string]any) []string {
	req := text(meta["g0lite"])
	if Satisfies(Version, req) {
		return nil
	}
	return []string{fmt.Sprintf("needs g0lite %s, this is %s", req, Version)}
}

func depMap(meta map[string]any) map[string]any {
	if meta == nil {
		return nil
	}
	deps, ok := meta["dependencies"].(map[string]any)
	if !ok {
		return nil
	}
	return deps
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func versionOrMissing(meta map[string]any) string {
	if v := text(meta["version"]); v != "" {
		return v
	}
	return "without a version"
}

// installedFrom finds the plugin that came from this source, or else the one
// with the name the source would get.
func installedFrom(src string, found map[string]Plugin) *Plugin {
	repo := strings.ToLower(strings.SplitN(src, "@", 2)[0])
	for _, name := range sortedNames(found) {
		p := found[name]
		rec, err := Record(p)
		if err != nil {
			continue
		}
		noted := text(rec["source"])
		if noted != "" && strings.ToLower(strings.SplitN(noted, "@", 2)[0]) == repo {
			matched := p
			return &matched
		}
	}
	if p, ok := found[Slug(src)]; ok {
		return &p
	}
	return nil
}

// Installed returns the plugin that came from this source, or else the one
// with the name the source would get.
func Installed(src string) (*Plugin, error) {
	found, err := Found()
	if err != nil {
		return nil, err
	}
	return installedFrom(fullSource(src), found), nil
}

// Installed returns the plugin that came from this source, or else the one
// with the name the source would get.
func (m *Manager) Installed(src string) (*Plugin, error) {
	return Installed(src)
}

// Problems lists what may keep an installed plugin from working: the g0lite it
// asks for, and for each dependency a plugin that is missing, off or old.
func Problems(p Plugin) []string {
	out := []string{}
	out = append(out, fits(p.Meta)...)
	deps := depMap(p.Meta)
	if len(deps) == 0 {
		return out
	}
	found, _ := Found()
	if found == nil {
		found = map[string]Plugin{}
	}
	onSet := map[string]bool{}
	if enabled, err := Enabled(); err == nil {
		for _, e := range enabled {
			onSet[e.Name] = true
		}
	}
	for _, needed := range sortedMapKeys(deps) {
		wanted := text(deps[needed])
		other := installedFrom(fullSource(needed), found)
		switch {
		case other == nil:
			out = append(out, fmt.Sprintf("needs %s, which is not installed", needed))
		case !onSet[other.Name]:
			out = append(out, fmt.Sprintf("needs %s, which is off", other.Name))
		default:
			have := text(other.Meta["version"])
			if !Satisfies(have, wanted) {
				out = append(out, fmt.Sprintf("needs %s %s, installed is %s", other.Name, wanted, versionOrMissing(other.Meta)))
			}
		}
	}
	return out
}

// Warnings returns the problems of all plugins that are on, one line each.
func Warnings() ([]string, error) {
	enabled, err := Enabled()
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, p := range enabled {
		for _, problem := range Problems(p) {
			out = append(out, fmt.Sprintf("Warning: %s %s", p.Name, problem))
		}
	}
	return out, nil
}

// Absent lists plugins the config turns on that are not on disk.
func Absent() ([]Entry, error) {
	found, err := Found()
	if err != nil {
		return nil, err
	}
	togglesMap, err := toggles()
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(togglesMap))
	for name := range togglesMap {
		names = append(names, name)
	}
	sort.Strings(names)
	out := []Entry{}
	for _, name := range names {
		if !truthy(togglesMap[name]) {
			continue
		}
		if _, ok := found[name]; ok {
			continue
		}
		out = append(out, Entry{Name: name, Text: "not installed: plugins install " + name, Found: false, On: true})
	}
	return out, nil
}

// Report writes the rows of a scan as an indented tree: name, version, title
// and state, with the warnings of each beneath it.
func Report(rows []Row) string {
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		state := "not installed"
		if row.Error != "" {
			state = "cannot be installed: " + row.Error
		} else if row.Installed {
			state = "installed"
		}
		about := joinNonEmpty(" ", text(row.Meta["version"]), text(row.Meta["title"]))
		indent := strings.Repeat("  ", row.Depth)
		lines = append(lines, fmt.Sprintf("%s%s  %s  (%s)", indent, row.Name, about, state))
		for _, warning := range row.Warnings {
			lines = append(lines, fmt.Sprintf("%s  Warning: %s", indent, warning))
		}
	}
	return strings.Join(lines, "\n")
}

// Scan reads a plugin source and everything it depends on without installing,
// the plugin first and each source once. Rows carry per-row errors.
func (m *Manager) Scan(ctx context.Context, src Source) ([]Row, error) {
	return m.scanText(ctx, src.String())
}

// ScanText parses a source given as text and scans it, like Scan.
func (m *Manager) ScanText(ctx context.Context, src string) ([]Row, error) {
	return m.scanText(ctx, src)
}

func (m *Manager) scanText(ctx context.Context, src string) ([]Row, error) {
	found, err := Found()
	if err != nil {
		return nil, err
	}
	enabled, err := Enabled()
	if err != nil {
		return nil, err
	}
	onSet := map[string]bool{}
	for _, p := range enabled {
		onSet[p.Name] = true
	}
	rows := []Row{}
	if err := m.scan(ctx, fullSource(src), "", 0, &rows, found, onSet); err != nil {
		return rows, err
	}
	return rows, nil
}

func (m *Manager) scan(ctx context.Context, src, wanted string, depth int, rows *[]Row, found map[string]Plugin, onSet map[string]bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, row := range *rows {
		if row.Source == src {
			return nil
		}
	}
	have := installedFrom(src, found)
	row := Row{Source: src, Name: Slug(src), Depth: depth, Meta: map[string]any{}, Installed: have != nil, Warnings: []string{}}
	idx := len(*rows)
	*rows = append(*rows, row)
	if have != nil {
		(*rows)[idx].Name = have.Name
		(*rows)[idx].Meta = have.Meta
	} else {
		parsed, err := ParseSource(src)
		if err != nil {
			(*rows)[idx].Error = err.Error()
			return nil
		}
		meta, err := m.Manifest(ctx, parsed)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			(*rows)[idx].Error = err.Error()
			return nil
		}
		(*rows)[idx].Meta = meta
	}
	meta := (*rows)[idx].Meta
	if have == nil {
		name := text(meta["name"])
		if name == "" {
			name = Slug(src)
		}
		(*rows)[idx].Name = name
		if !nameRe.MatchString(name) {
			(*rows)[idx].Error = "its name must be author/repo in lowercase letters, digits and _"
		} else if _, exists := found[name]; exists {
			(*rows)[idx].Error = "another plugin has this name"
		}
	}
	rowWarnings := fits(meta)
	if have != nil && !onSet[(*rows)[idx].Name] {
		rowWarnings = append(rowWarnings, "is turned off")
	}
	if !Satisfies(text(meta["version"]), wanted) {
		rowWarnings = append(rowWarnings, fmt.Sprintf("%s is asked for, this is %s", wanted, versionOrMissing(meta)))
	}
	(*rows)[idx].Warnings = append((*rows)[idx].Warnings, rowWarnings...)

	deps := depMap(meta)
	for _, needed := range sortedMapKeys(deps) {
		if err := m.scan(ctx, fullSource(needed), text(deps[needed]), depth+1, rows, found, onSet); err != nil {
			return err
		}
	}
	return nil
}

// Place downloads a plugin into plugins/<name> of the global root, replacing
// what is there, and writes .install.json. install.py is not executed by
// g0lite; when present a warning saying so is returned.
func (m *Manager) Place(ctx context.Context, src Source, name string) ([]string, error) {
	_, warnings, err := m.place(ctx, src, name, "")
	return warnings, err
}

func (m *Manager) place(ctx context.Context, src Source, name, known string) (string, []string, error) {
	if !nameRe.MatchString(name) {
		return "", nil, fmt.Errorf("its name must be author/repo in lowercase letters, digits and _")
	}
	pluginsRoot := filepath.Join(m.root(), "plugins")
	target := filepath.Join(pluginsRoot, filepath.FromSlash(name))
	if rel, err := filepath.Rel(pluginsRoot, target); err != nil || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", nil, fmt.Errorf("invalid plugin name: %s", name)
	}
	tmp, err := os.MkdirTemp("", "g0lite-plugin-*")
	if err != nil {
		return "", nil, err
	}
	defer os.RemoveAll(tmp)
	fresh := filepath.Join(tmp, "plugin")
	revision, err := m.Download(ctx, src, fresh)
	if err != nil {
		return "", nil, err
	}
	if revision == known {
		return revision, nil, nil
	}
	record := struct {
		Source   string `json:"source"`
		Revision string `json:"revision"`
	}{Source: src.String(), Revision: revision}
	data, err := jsonv.Marshal(record)
	if err != nil {
		return "", nil, err
	}
	if err := os.WriteFile(filepath.Join(fresh, RecordFile), append(data, '\n'), 0o644); err != nil {
		return "", nil, err
	}
	if err := os.RemoveAll(target); err != nil {
		return "", nil, err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", nil, err
	}
	if err := copyTree(fresh, target); err != nil {
		return "", nil, err
	}
	var warnings []string
	if st, err := os.Stat(filepath.Join(target, "install.py")); err == nil && !st.IsDir() {
		warnings = append(warnings, fmt.Sprintf("install.py of %s is not run by g0lite", name))
	}
	return revision, warnings, nil
}

// Install places every row that is neither installed nor in error, in row
// order, and returns the names installed and any warnings.
func (m *Manager) Install(ctx context.Context, rows []Row) ([]string, []string, error) {
	installed := []string{}
	warnings := []string{}
	for _, row := range rows {
		if row.Installed || row.Error != "" {
			continue
		}
		src, err := ParseSource(row.Source)
		if err != nil {
			return installed, warnings, err
		}
		_, w, err := m.place(ctx, src, row.Name, "")
		if err != nil {
			return installed, warnings, err
		}
		installed = append(installed, row.Name)
		warnings = append(warnings, w...)
	}
	return installed, warnings, nil
}

// Update downloads installed plugins again (one named plugin, or all when
// name is empty) and replaces those whose revision differs. It returns the
// names updated.
func (m *Manager) Update(ctx context.Context, name string) ([]string, error) {
	found, err := Found()
	if err != nil {
		return nil, err
	}
	if name != "" {
		if _, ok := found[name]; !ok {
			return nil, fmt.Errorf("No plugin %s", name)
		}
	}
	updated := []string{}
	for _, n := range sortedNames(found) {
		if name != "" && n != name {
			continue
		}
		p := found[n]
		rec, err := Record(p)
		if err != nil {
			return updated, err
		}
		srcText := text(rec["source"])
		if srcText == "" {
			if name != "" {
				return updated, fmt.Errorf("%s was not installed from a source", name)
			}
			continue
		}
		src, err := ParseSource(srcText)
		if err != nil {
			return updated, err
		}
		known := text(rec["revision"])
		revision, _, err := m.place(ctx, src, p.Name, known)
		if err != nil {
			return updated, err
		}
		if revision != known {
			updated = append(updated, p.Name)
		}
	}
	return updated, nil
}

// Remove deletes a plugin installed under the global root and forgets its saved
// toggle. A plugin from elsewhere, such as a bundled one, can only be turned off.
func (m *Manager) Remove(name string) error {
	found, err := Found()
	if err != nil {
		return err
	}
	p, ok := found[name]
	if !ok {
		return fmt.Errorf("No plugin %s", name)
	}
	pluginsRoot := filepath.Join(m.root(), "plugins")
	rel, err := filepath.Rel(pluginsRoot, p.Path)
	if err != nil || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("%s is in %s, not installed: it can be turned off", name, filepath.Dir(filepath.Dir(p.Path)))
	}
	if err := os.RemoveAll(p.Path); err != nil {
		return err
	}
	return config.Forget("plugins", name)
}

// Switch turns a plugin on or off. Only what differs from the further roots
// and the plugin's own disabled flag is saved; the rest is taken out.
func (m *Manager) Switch(name string, on bool) error {
	found, err := Found()
	if err != nil {
		return err
	}
	if _, ok := found[name]; !ok {
		return fmt.Errorf("No plugin %s", name)
	}
	if err := config.Forget("plugins", name); err != nil {
		return err
	}
	enabled, err := Enabled()
	if err != nil {
		return err
	}
	currently := false
	for _, p := range enabled {
		if p.Name == name {
			currently = true
			break
		}
	}
	if currently != on {
		if err := config.Save(map[string]any{"plugins": map[string]any{name: on}}, true); err != nil {
			return err
		}
	}
	return nil
}

// Listing returns every plugin as an entry: the ones on disk in alphabetical
// order, then plugins the config turns on that are not there.
func (m *Manager) Listing() ([]Entry, error) {
	found, err := Found()
	if err != nil {
		return nil, err
	}
	enabled, err := Enabled()
	if err != nil {
		return nil, err
	}
	onSet := map[string]bool{}
	for _, p := range enabled {
		onSet[p.Name] = true
	}
	out := []Entry{}
	for _, name := range sortedNames(found) {
		p := found[name]
		isOn := onSet[name]
		state := "off"
		if isOn {
			state = "on "
		}
		trouble := ""
		if isOn {
			for _, problem := range Problems(p) {
				trouble += " ! " + problem
			}
		}
		about := joinNonEmpty(" · ", text(p.Meta["title"])+trouble, text(p.Meta["description"]))
		rowText := fmt.Sprintf("%s  %-8s%s", state, text(p.Meta["version"]), about)
		out = append(out, Entry{Name: name, Text: rowText, Found: true, On: isOn})
	}
	missing, err := Absent()
	if err != nil {
		return nil, err
	}
	return append(out, missing...), nil
}

// ListRows returns the plain `/plugins list` rows: name, on/off, version, title,
// problems and description, each ending in ui.CUT.
func (m *Manager) ListRows() []string {
	entries, err := m.Listing()
	if err != nil {
		return nil
	}
	rows := make([]string, 0, len(entries))
	for _, entry := range entries {
		rows = append(rows, fmt.Sprintf("%-24s %s%s", entry.Name, entry.Text, ui.CUT))
	}
	return rows
}

// ChooseEntries returns dialog choices (plugin name, listing text) and the
// current on/off state of every plugin found on disk.
func (m *Manager) ChooseEntries() ([]Choice, map[string]bool) {
	entries, err := m.Listing()
	if err != nil {
		return nil, map[string]bool{}
	}
	choices := make([]Choice, 0, len(entries))
	on := map[string]bool{}
	for _, entry := range entries {
		choices = append(choices, Choice{Text: entry.Name, Description: entry.Text})
		if entry.Found {
			on[entry.Name] = entry.On
		}
	}
	return choices, on
}
