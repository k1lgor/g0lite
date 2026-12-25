package app

import (
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/compact"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/header"
	"github.com/k1lgor/g0lite/internal/promptcache"
	"github.com/k1lgor/g0lite/internal/statusline"
	"github.com/k1lgor/g0lite/internal/ui"
	"github.com/k1lgor/g0lite/internal/wait"
)

func goVersion() string {
	return strings.TrimPrefix(runtime.Version(), "go")
}

// registerStatusItems registers the bundled status line items in default order.
func registerStatusItems() {
	statusline.RegisterItem("cwd", -5, func() statusline.Item {
		cwd, _ := os.Getwd()
		return statusline.Item{Text: header.Short(cwd), Title: "Working directory"}
	})
	statusline.RegisterItem("model", -4, func() statusline.Item {
		settings, _ := config.Load()
		model, _ := settings["model"].(string)
		if idx := strings.LastIndex(model, "/"); idx >= 0 {
			model = model[idx+1:]
		}
		text := "No model is selected"
		if model != "" {
			text = "✻ " + model
		}
		return statusline.Item{Text: text, Title: "Model"}
	})
	statusline.RegisterItem("context", -3, func() statusline.Item {
		return statusline.Item{Text: "⊞ " + ui.Number(int64(compact.Size())), Title: "Context size"}
	})
	statusline.RegisterItem("terminals", -2, func() statusline.Item {
		n := terminalRunningCount()
		text := ""
		if n > 0 {
			text = fmt.Sprintf("❯ %d", n)
		}
		return statusline.Item{Text: text, Title: "Running terminals"}
	})
	statusline.RegisterItem("wait", -2, func() statusline.Item {
		return statusline.Item{Text: wait.Item(), Title: "Wait"}
	})
	statusline.RegisterItem("cache", -1, func() statusline.Item {
		known, cached, _, _ := promptcache.Stats()
		text := ""
		if known > 0 {
			text = fmt.Sprintf("↺ %d%%", 100*cached/known)
		}
		return statusline.Item{Text: text, Title: "Cache hits", Off: true}
	})
	statusline.RegisterItem("title", 0, func() statusline.Item {
		meta := chat.Meta()
		name, _ := meta["title"].(string)
		text := ""
		if name != "" {
			text = "T " + name
		}
		return statusline.Item{Text: text, Title: "Chat title"}
	})
}
