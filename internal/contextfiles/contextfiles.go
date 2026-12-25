// Package contextfiles lists the AGENTS.md files that apply to the working
// directory and joins their text for the system prompt.
package contextfiles

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/k1lgor/g0lite/internal/config"
)

// walkUp returns cwd and each parent folder up to the root, closest first.
func walkUp(cwd string) []string {
	if cwd == "" {
		var err error
		if cwd, err = os.Getwd(); err != nil {
			return nil
		}
	}
	if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}
	cwd = filepath.Clean(cwd)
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

func isFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// Files lists the AGENTS.md files that apply to cwd, closest first: for the
// folder and each parent up to the root, the one in the user's own root for
// the folder, then, where the user trusts the folder, the one in its .g0lite
// and the one in the folder itself. The global root's is the last.
func Files(cwd string) []string {
	dirs := walkUp(cwd)
	trusted := map[string]bool{}
	for _, d := range config.Projects(cwd) {
		if ok, known := config.Trust(d); known && ok {
			trusted[d] = true
		}
	}
	var out []string
	seen := map[string]bool{}
	add := func(folder string) {
		file := filepath.Join(folder, "AGENTS.md")
		if !seen[file] && isFile(file) {
			seen[file] = true
			out = append(out, file)
		}
	}
	for _, d := range dirs {
		add(config.Personal(d))
		if trusted[d] {
			add(filepath.Join(d, ".g0lite"))
			add(d)
		}
	}
	return out
}

// Text joins the contents of the files that apply to cwd as one text for the
// system prompt, each in a tag with its path, the closest last.
func Text(cwd string) (string, error) {
	files := Files(cwd)
	blocks := make([]string, 0, len(files))
	for i := len(files) - 1; i >= 0; i-- {
		data, err := os.ReadFile(files[i])
		if err != nil {
			return "", err
		}
		blocks = append(blocks, `<file path="`+files[i]+`">`+"\n"+strings.TrimSpace(string(data))+"\n</file>")
	}
	return strings.Join(blocks, "\n\n"), nil
}
