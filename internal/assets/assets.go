// Package assets embeds the bundled g0lite configuration, prompts, skills and
// plugin metadata. On boot it materializes them into the installation root
// (G0LITE_HOME/app), mirroring an installed g0lite copy.
package assets

import (
	"embed"
	"io/fs"
	"os"
	"path/filepath"
)

//go:embed all:files
var embedded embed.FS

// Materialize writes the embedded installation files under root.
func Materialize(root string) error {
	return fs.WalkDir(embedded, "files", func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == "files" {
			return err
		}
		rel, err := filepath.Rel("files", filepath.FromSlash(path))
		if err != nil {
			return err
		}
		target := filepath.Join(root, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := embedded.ReadFile(path)
		if err != nil {
			return err
		}
		if old, err := os.ReadFile(target); err == nil && string(old) == string(data) {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}
