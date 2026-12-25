// Package header renders the session header and names config roots.
package header

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/contextfiles"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/skills"
	"github.com/k1lgor/g0lite/internal/ui"
	"github.com/k1lgor/g0lite/internal/version"
)

const Untrusted = "Directory not trusted, run /trust to allow"

// Short shows a path with the home directory as ~.
func Short(path string) string {
	home := config.UserHome()
	if home == "" {
		return path
	}
	rel, err := filepath.Rel(home, path)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return path
	}
	if rel == "." {
		return "~"
	}
	return "~/" + filepath.ToSlash(rel)
}

func isUnder(path, base string) bool {
	if base == "" {
		return false
	}
	rel, err := filepath.Rel(base, path)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "..")
}

// Name shows a config root: ~ for the global root, the folder the user's own root is for, or a project's path.
func Name(root string) string {
	mirror := filepath.Join(config.Home, "config")
	if root == config.Personal("") {
		return "~"
	}
	if isUnder(root, mirror) {
		rel, err := filepath.Rel(mirror, root)
		if err == nil {
			rel = strings.TrimSuffix(rel, string(filepath.Separator)+".g0lite")
			rel = strings.TrimSuffix(rel, ".g0lite")
			root = string(filepath.Separator) + rel
		}
	}
	return Short(root)
}

// Shown lists config roots from furthest to closest; full includes the installation.
func Shown(full bool) []string {
	saved := config.Closest()
	roots := config.Roots("", false)
	var out []string
	for i := len(roots) - 1; i >= 0; i-- {
		if full || roots[i] != config.Root {
			out = append(out, roots[i])
		}
	}
	found := false
	for _, r := range out {
		if r == saved {
			found = true
			break
		}
	}
	if !found {
		out = append(out, saved)
	}
	return out
}

// Hierarchy returns one row per config root with read/read-write.
func Hierarchy(full bool) []string {
	saved := config.Closest()
	var rows []string
	for _, root := range Shown(full) {
		name := Name(root)
		if full {
			name = root
		}
		label := "(read)"
		if root == saved {
			label = "(read-write)"
		}
		rows = append(rows, name+" "+ui.Paint(label, "muted", false))
	}
	return rows
}

// Version is the version of this g0lite.
func Version() string { return version.Version }

// Row is one labelled header row.
type Row struct {
	Label string
	Value string
}

// Rows returns what the header says under the name: CWD, Configs, Context, Skills.
func Rows() []Row {
	saved := config.Closest()
	roots := Shown(false)
	files := contextfiles.Files("")
	shortFiles := make([]string, 0, len(files))
	for i := len(files) - 1; i >= 0; i-- {
		shortFiles = append(shortFiles, Short(files[i]))
	}
	cwd, _ := os.Getwd()
	home := config.UserHome()
	own := dirExists(config.Personal(cwd)) || dirExists(filepath.Join(cwd, ".g0lite"))
	hint := ""
	if !own {
		hint = "\n" + ui.Paint("Run /init to give this folder a custom config", "muted", false)
	}
	loaded := skills.Loaded()
	builtin := 0
	for _, s := range loaded {
		if isUnder(s.Path, config.Root) {
			builtin++
		}
	}
	cwdValue := ui.Paint(Short(cwd), "muted", false)
	allTrusted := true
	for _, p := range config.Projects("") {
		if v, known := config.Trust(p); !known || !v {
			allTrusted = false
			break
		}
	}
	if !allTrusted {
		cwdValue += "\n" + ui.Paint("▲ ", "warning", false) + ui.Paint(Untrusted, "muted", false)
	}
	names := make([]string, 0, len(roots))
	for _, root := range roots {
		if root == saved {
			names = append(names, ui.Paint(Name(root), "primary", true))
		} else {
			names = append(names, ui.Paint(Name(root), "muted", false))
		}
	}
	configs := strings.Join(names, ui.Paint(", ", "muted", false)) + hint
	context := strings.Join(shortFiles, ", ")
	if context == "" {
		context = "none"
	}
	_ = home
	return []Row{
		{"CWD", cwdValue},
		{"Configs", configs},
		{"Context", ui.Paint(context, "muted", false)},
		{"Skills", ui.Paint(itoa(builtin)+" built-in, "+itoa(len(loaded)-builtin)+" custom", "muted", false)},
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// Register installs the session header hook.
func Register() {
	hook.After("core.kernel.start", 0, func(c *hook.Call) {
		if !ui.StdinIsTTY() {
			return
		}
		ui.Write("", false, "\n", "")
		ui.Write(ui.Paint("g0lite", "go", true)+" "+ui.Paint(fmtVersion(), "goLight", false), false, "\n", "")
		for _, r := range Rows() {
			ui.Write(ui.Paint(r.Label+": ", "go", false)+r.Value, false, "\n", "")
		}
		ui.Write(ui.Paint("Run /info for more information", "muted", false), false, "\n", "")
	})
}

func fmtVersion() string { return "v" + Version() }
