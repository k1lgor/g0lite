// Package config owns the config hierarchy: roots, config.json, .env, trust and
// prompts, closest root winning.
package config

import (
	"os"
	"path/filepath"
	"strings"
)

var (
	// Root is the installation root (folder holding prompts/, skills/, plugins/, config.json).
	Root string
	// Home is the instance home (~/.g0lite or G0LITE_HOME).
	Home string
	// Command is how a shell reaches this installation in user-facing text.
	Command = "g0lite"
)

// DefaultHome returns G0LITE_HOME or ~/.g0lite.
func DefaultHome() string {
	if h := os.Getenv("G0LITE_HOME"); h != "" {
		if abs, err := filepath.Abs(h); err == nil {
			return abs
		}
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".g0lite"
	}
	return filepath.Join(home, ".g0lite")
}

// SetDirs sets the instance home and installation root (used at boot and in tests).
func SetDirs(home, root string) {
	if abs, err := filepath.Abs(home); err == nil {
		home = abs
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	Home, Root = home, root
}

// UserHome returns the OS user home directory.
func UserHome() string {
	h, _ := os.UserHomeDir()
	return h
}

func clean(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(p)
}

// Personal returns the user's own config root for folder:
// ~/.g0lite/config/<folder without anchor>/.g0lite. Empty folder is the global root.
func Personal(folder string) string {
	if folder == "" || folder == string(filepath.Separator) || folder == "/" {
		return filepath.Join(Home, "config", ".g0lite")
	}
	folder = clean(folder)
	vol := filepath.VolumeName(folder)
	rest := folder[len(vol):]
	rest = strings.TrimLeft(rest, `/\`)
	return filepath.Join(Home, "config", rest, ".g0lite")
}

// walkUp returns cwd and each parent up to the volume root.
func walkUp(cwd string) []string {
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return nil
		}
	}
	cwd = clean(cwd)
	out := []string{cwd}
	for {
		parent := filepath.Dir(cwd)
		if parent == cwd {
			break
		}
		out = append(out, parent)
		cwd = parent
	}
	return out
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// Projects lists folders from cwd upwards that bring instructions, config or shared skills.
func Projects(cwd string) []string {
	homeDir := clean(UserHome())
	home := Home
	var out []string
	for _, d := range walkUp(cwd) {
		a0 := filepath.Join(d, ".g0lite")
		if isFile(filepath.Join(d, "AGENTS.md")) ||
			(a0 != home && isDir(a0)) ||
			(d != homeDir && isDir(filepath.Join(d, ".agents", "skills"))) {
			out = append(out, d)
		}
	}
	return out
}

func trustFile() string { return filepath.Join(Home, "trust.json") }

// Trust returns the saved answer for project: (value, known).
func Trust(project string) (bool, bool) {
	project = clean(project)
	data, err := Read(trustFile())
	if err != nil {
		return false, false
	}
	v, ok := data[project]
	if !ok {
		return false, false
	}
	b, ok := v.(bool)
	return b, ok
}

// SetTrust saves the user's answer about a project folder.
func SetTrust(project string, trusted bool) error {
	project = clean(project)
	return WithLock(func() error {
		known, err := Read(trustFile())
		if err != nil {
			known = map[string]any{}
		}
		known[project] = trusted
		data, err := jsonIndent(known)
		if err != nil {
			return err
		}
		return Write(trustFile(), string(data))
	})
}

// Roots lists config roots, closest first. Only skill discovery includes .agents.
func Roots(cwd string, skills bool) []string {
	homeDir := clean(UserHome())
	trusted := map[string]bool{}
	for _, d := range Projects(cwd) {
		if ok, known := Trust(d); known && ok {
			trusted[d] = true
		}
	}
	var found []string
	for _, d := range walkUp(cwd) {
		found = append(found, Personal(d))
		if trusted[d] {
			a0 := filepath.Join(d, ".g0lite")
			if a0 != Home {
				found = append(found, a0)
			}
			if skills && d != homeDir {
				found = append(found, filepath.Join(d, ".agents"))
			}
		}
	}
	if skills {
		found = append(found, filepath.Join(homeDir, ".agents"))
	}
	if Root != "" {
		found = append(found, Root)
	}
	out := found[:0]
	for _, root := range found {
		if root != "" && isDir(root) {
			out = append(out, root)
		}
	}
	return out
}

// Launcher returns how a shell reaches this installation.
func Launcher() string {
	exe, err := os.Executable()
	if err == nil {
		return exe
	}
	if len(os.Args) > 0 {
		return os.Args[0]
	}
	return "g0lite"
}
