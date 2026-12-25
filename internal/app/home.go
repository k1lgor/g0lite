package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/k1lgor/g0lite/internal/config"
)

// takeHomeFlag pulls a leading --home <folder> or --home=<folder> out of argv,
// sets G0LITE_HOME so restarts and child processes keep it, and returns the
// remaining arguments.
func takeHomeFlag(argv []string) ([]string, error) {
	out := make([]string, 0, len(argv))
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			out = append(out, argv[i:]...)
			return out, nil
		}
		switch {
		case arg == "--home":
			if i+1 >= len(argv) {
				return nil, errors.New("--home needs a folder")
			}
			i++
			if err := setInstanceHome(argv[i]); err != nil {
				return nil, err
			}
		case strings.HasPrefix(arg, "--home="):
			if err := setInstanceHome(strings.TrimPrefix(arg, "--home=")); err != nil {
				return nil, err
			}
		default:
			out = append(out, arg)
		}
	}
	return out, nil
}

func setInstanceHome(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("--home needs a folder")
	}
	path = expandUser(path)
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	return os.Setenv("G0LITE_HOME", abs)
}

// ensureGlobalRoot creates the user's global config root (and its extension and
// skill folders) on first run, so ~/.g0lite is complete right after start.
func ensureGlobalRoot() error {
	root := config.Personal("")
	for _, name := range []string{"", "extensions", "skills"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			return err
		}
	}
	return nil
}
