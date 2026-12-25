// Package image ports the bundled g0lite image plugin: `/image` shows the
// model an image file, and images a model refuses are taken out of the
// conversation so the request can go on.
//
// Hooks and commands:
//
//	image                           command; show the model an image file
//	extensions.agent.sections       after; adds the "image" section from
//	                                config.Prompt("image")
//	extensions.llm.complete         after at order -1 (ahead of other after
//	                                hooks); removes images a provider refused
//	                                and asks again (see refused.go)
package image

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/k1lgor/g0lite/internal/agent"
	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/paste"
	"github.com/k1lgor/g0lite/internal/ui"
)

// IMAGES maps a lower-case file extension to its media type.
var IMAGES = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
}

// pythonSuffix mirrors pathlib.Path.suffix: the last suffix of the final
// component, empty for dotfiles like ".png", names ending in a dot, and names
// without a dot.
func pythonSuffix(path string) string {
	base := filepath.Base(path)
	i := strings.LastIndex(base, ".")
	if i <= 0 || i >= len(base)-1 {
		return ""
	}
	return base[i:]
}

func expandUser(path string) string {
	if path == "~" {
		if home := config.UserHome(); home != "" {
			return home
		}
		return path
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		if home := config.UserHome(); home != "" {
			return filepath.Join(home, path[2:])
		}
	}
	return path
}

func imageCommand(args string) (int, error) {
	cleaned := strings.Trim(strings.TrimSpace(args), "\"'")
	path := filepath.Clean(expandUser(cleaned))
	ext := strings.ToLower(pythonSuffix(path))
	media, known := IMAGES[ext]
	if !known {
		return 1, fmt.Errorf("Not an image file: %s", args)
	}
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		return 1, fmt.Errorf("Not an image file: %s", args)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 1, err
	}
	if err := agent.Attach(map[string]any{"type": "text", "text": fmt.Sprintf("Image %s:", path)}); err != nil {
		return 1, err
	}
	if err := agent.Attach(paste.Picture(media, data)); err != nil {
		return 1, err
	}
	ui.Write(fmt.Sprintf("Attached %s", path), false, "\n", "")
	return 0, nil
}

func promptSection(c *hook.Call) {
	if c.Extras == nil {
		c.Extras = map[string]any{}
	}
	if c.Extras["image.section"] == true {
		return
	}
	c.Extras["image.section"] = true
	if c.Err != nil {
		return
	}
	text, err := config.Prompt("image")
	if err != nil {
		c.SetError(err)
		return
	}
	switch parts := c.Result.(type) {
	case map[string]string:
		parts["image"] = text
	case map[string]any:
		parts["image"] = text
	default:
		c.SetResult(map[string]string{"image": text})
	}
}

// Register installs the image command, prompt section and refused-image
// recovery. Calling it again is safe, also after hook.Reset: the hooks
// de-duplicate within a call.
func Register() {
	command.Register(command.Command{
		Name:        "image",
		Description: "Show the model an image file: image <path>",
		Run:         imageCommand,
	})
	hook.After("extensions.agent.sections", 0, promptSection)
	hook.After("extensions.llm.complete", -1, recoverRefused)
}
