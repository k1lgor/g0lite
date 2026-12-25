// Package plugin owns the plugins of all config roots: which are there and
// which are on, and checking, installing, updating and removing them from
// GitHub sources.
package plugin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/version"
)

// Version is the version plugins' plugin.json "g0lite" requirement is checked against.
const Version = version.Version

// Plugin is one plugin folder: its name `author/repo`, its path, its plugin.json
// and free space for extensions.
type Plugin struct {
	Name   string
	Path   string
	Meta   map[string]any
	Extras map[string]any
}

// Loaded are the plugins that are on, as the process found them at boot.
// Fixed until the process starts again.
var Loaded []Plugin

// Found returns all plugins by name, in alphabetical order by key. Of one that
// several roots hold, the closest root's folder is the plugin.
func Found() (map[string]Plugin, error) {
	plugins := map[string]Plugin{}
	roots := config.Roots("", false)
	// Furthest root first so a closer copy overwrites a further one.
	for i := len(roots) - 1; i >= 0; i-- {
		base := filepath.Join(roots[i], "plugins")
		authors, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		for _, author := range authors {
			if strings.HasPrefix(author.Name(), ".") {
				continue
			}
			authorPath := filepath.Join(base, author.Name())
			if st, err := os.Stat(authorPath); err != nil || !st.IsDir() {
				continue
			}
			repos, err := os.ReadDir(authorPath)
			if err != nil {
				continue
			}
			for _, repo := range repos {
				if strings.HasPrefix(repo.Name(), ".") {
					continue
				}
				folder := filepath.Join(authorPath, repo.Name())
				if st, err := os.Stat(folder); err != nil || !st.IsDir() {
					continue
				}
				meta := map[string]any{}
				file := filepath.Join(folder, "plugin.json")
				if st, err := os.Stat(file); err == nil && !st.IsDir() {
					data, err := os.ReadFile(file)
					if err != nil {
						return nil, err
					}
					parsed, err := jsonv.ParseObject(string(data), file)
					if err != nil {
						return nil, err
					}
					meta = parsed
				}
				name := author.Name() + "/" + repo.Name()
				plugins[name] = Plugin{Name: name, Path: folder, Meta: meta, Extras: map[string]any{}}
			}
		}
	}
	return plugins, nil
}

// Enabled returns the plugins that are on in alphabetical order: `plugins` in
// the merged config decides, and where it says nothing the plugin is on unless
// its own plugin.json says disabled.
func Enabled() ([]Plugin, error) {
	found, err := Found()
	if err != nil {
		return nil, err
	}
	togglesMap, err := toggles()
	if err != nil {
		return nil, err
	}
	out := []Plugin{}
	for _, name := range sortedNames(found) {
		p := found[name]
		on := !truthy(p.Meta["disabled"])
		if v, ok := togglesMap[name]; ok {
			on = truthy(v)
		}
		if on {
			out = append(out, p)
		}
	}
	return out, nil
}

// Folders returns the existing subfolders of name (such as `skills` or
// `prompts`) of the loaded plugins, in loaded order.
func Folders(name string) []string {
	res, err := hook.Do("extensions.plugins.folders", []any{name}, func(c *hook.Call) error {
		c.SetResult(foldersImpl(name))
		return nil
	})
	if err == nil {
		if list, ok := res.([]string); ok {
			return list
		}
	}
	return foldersImpl(name)
}

func foldersImpl(name string) []string {
	out := []string{}
	for _, p := range Loaded {
		folder := filepath.Join(p.Path, name)
		if st, err := os.Stat(folder); err == nil && st.IsDir() {
			out = append(out, folder)
		}
	}
	return out
}

// SetLoaded sets the plugins the process loaded at boot.
func SetLoaded(ps []Plugin) {
	Loaded = append([]Plugin(nil), ps...)
}

// RegisterConfigHooks registers plugin folder lookup with the config package so
// skills and prompts see the folders of loaded plugins.
func RegisterConfigHooks() {
	config.SetPluginFolders(Folders)
	config.SetPromptFolders(func() []string { return Folders("prompts") })
}

func init() {
	RegisterConfigHooks()
}

func sortedNames(m map[string]Plugin) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func toggles() (map[string]any, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	raw, ok := cfg["plugins"]
	if !ok {
		return map[string]any{}, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("plugins must be a JSON object")
	}
	return m, nil
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		f, err := x.Float64()
		return err != nil || f != 0
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

func text(v any) string { return config.String(v) }

func joinNonEmpty(sep string, parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, sep)
}
