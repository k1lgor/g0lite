// Package skills finds skills from enabled plugins and config roots, read once
// at boot: skills/<name>/SKILL.md, the closest copy winning by folder name.
package skills

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/k1lgor/g0lite/internal/config"
)

// descriptionLimit is how many characters of a description are kept.
const descriptionLimit = 500

// Skill is one top-level skill.
type Skill struct {
	Name        string // folder name, the key a closer copy overrides
	Title       string // frontmatter name, or the folder name without one
	Description string // frontmatter description, cut to descriptionLimit characters
	Path        string // absolute path of its SKILL.md
}

var (
	cacheMu sync.RWMutex
	cache   []Skill
	ready   bool
)

// Discover lists top-level skills by folder name from enabled plugins, then
// config roots from furthest to closest. The closest copy wins, and a closer
// copy with disable-model-invocation: true hides farther ones.
func Discover(cwd string) ([]Skill, error) {
	folders := append([]string(nil), config.PluginFolders("skills")...)
	roots := config.Roots(cwd, true)
	for i := len(roots) - 1; i >= 0; i-- {
		folders = append(folders, filepath.Join(roots[i], "skills"))
	}
	var names []string
	byName := map[string]Skill{}
	for _, folder := range folders {
		for _, file := range skillFiles(folder) {
			data, err := os.ReadFile(file)
			if err != nil {
				return nil, err
			}
			path := file
			if abs, err := filepath.Abs(file); err == nil {
				path = abs
			}
			name := filepath.Base(filepath.Dir(path))
			meta := frontmatter(string(data))
			if strings.ToLower(meta["disable-model-invocation"]) == "true" {
				if _, ok := byName[name]; ok { // a closer hidden skill also hides the farther copy
					delete(byName, name)
					for i, n := range names {
						if n == name {
							names = append(names[:i], names[i+1:]...)
							break
						}
					}
				}
				continue
			}
			title := meta["name"]
			if title == "" {
				title = name
			}
			description := meta["description"]
			if utf8.RuneCountInString(description) > descriptionLimit {
				description = string([]rune(description)[:descriptionLimit])
			}
			if _, ok := byName[name]; !ok {
				names = append(names, name)
			}
			byName[name] = Skill{Name: name, Title: title, Description: description, Path: path}
		}
	}
	found := make([]Skill, 0, len(names))
	for _, name := range names {
		found = append(found, byName[name])
	}
	return found, nil
}

// skillFiles returns the SKILL.md files one level down from folder, sorted.
func skillFiles(folder string) []string {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	var files []string
	for _, name := range names {
		dir := filepath.Join(folder, name)
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			continue
		}
		file := filepath.Join(dir, "SKILL.md")
		if st, err := os.Stat(file); err == nil && !st.IsDir() {
			files = append(files, file)
		}
	}
	return files
}

// frontmatter reads the key: value pairs between the --- lines a markdown
// file starts with; indented lines continue the value above them. It is not
// full YAML, and a block marker (> or |) is not text.
func frontmatter(text string) map[string]string {
	found := map[string]string{}
	var keys []string
	key := ""
	if strings.HasPrefix(text, "---") {
		parts := strings.SplitN(text, "---", 3)
		if len(parts) > 1 {
			body := strings.ReplaceAll(parts[1], "\r\n", "\n")
			body = strings.ReplaceAll(body, "\r", "\n")
			for _, line := range strings.Split(body, "\n") {
				if line != "" {
					if first, _ := utf8.DecodeRuneInString(line); unicode.IsSpace(first) && key != "" {
						found[key] += " " + line
						continue
					}
				}
				if k, value, ok := strings.Cut(line, ":"); ok {
					key = k
					if _, seen := found[key]; !seen {
						keys = append(keys, key)
					}
					if isBlockMarker(value) {
						found[key] = ""
					} else {
						found[key] = value
					}
				}
			}
		}
	}
	out := make(map[string]string, len(found))
	for _, k := range keys {
		out[strings.TrimSpace(k)] = strings.Trim(strings.Join(strings.Fields(found[k]), " "), "\"'")
	}
	return out
}

// isBlockMarker matches \s*[>|][+-]?\s*: a block marker, not text.
func isBlockMarker(value string) bool {
	switch strings.TrimSpace(value) {
	case ">", "|", ">+", ">-", "|+", "|-":
		return true
	}
	return false
}

// Load fills the package cache once at boot.
func Load(cwd string) error {
	cacheMu.RLock()
	if ready {
		cacheMu.RUnlock()
		return nil
	}
	cacheMu.RUnlock()
	found, err := Discover(cwd)
	if err != nil {
		return err
	}
	cacheMu.Lock()
	defer cacheMu.Unlock()
	if ready {
		return nil
	}
	cache, ready = found, true
	return nil
}

// Loaded returns the skills found at boot, in discovery order.
func Loaded() []Skill {
	cacheMu.RLock()
	defer cacheMu.RUnlock()
	out := make([]Skill, len(cache))
	copy(out, cache)
	return out
}

// Listing is the skills as text for the system prompt, one per line: path of
// the SKILL.md, title, description, separated by " | ".
func Listing() string {
	cacheMu.RLock()
	defer cacheMu.RUnlock()
	lines := make([]string, len(cache))
	for i, skill := range cache {
		lines[i] = fmt.Sprintf("%s | %s | %s", skill.Path, skill.Title, skill.Description)
	}
	return strings.Join(lines, "\n")
}

// Reset empties the package cache, so the next Load discovers again.
func Reset() {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	cache, ready = nil, false
}
