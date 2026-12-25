package inputbox

import (
	"strings"

	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/ui"
)

var (
	screenInstalled bool
	screenActive    bool
	recorderFn      func(kind, text string)
	recPending      = map[string]string{}
)

// Screen stands in for standard output during a session, so all that is printed
// goes through Show.
type Screen struct {
	Kind string // "out" or "err"; informational, Write doesn't record
}

// NewScreen returns a Screen of the given kind.
func NewScreen(kind string) *Screen {
	if kind == "" {
		kind = "out"
	}
	return &Screen{Kind: kind}
}

// Write sends text through Show.
func (s *Screen) Write(text string) (int, error) {
	Show(text)
	return len(text), nil
}

// InstallScreen takes ui output for the session: core.ui.write is routed through
// Show, ui.Marked is set so layout marks are kept, and complete output lines are
// passed to the recorder set with SetRecorder.
func InstallScreen() {
	mu.Lock()
	install := !screenInstalled
	screenInstalled = true
	screenActive = true
	mu.Unlock()
	if install {
		// Late among the before hooks: others react as if the output reaches the screen.
		hook.Before("core.ui.write", 1000, uiWriteScreen)
	}
	ui.Marked = true
}

// SetRecorder sets the callback that receives whole lines of screen output, as
// ("out"|"err", text). The text is as written, marks included.
func SetRecorder(fn func(kind, text string)) {
	mu.Lock()
	recorderFn = fn
	recPending = map[string]string{}
	mu.Unlock()
}

func recordScreen(kind, text string) {
	mu.Lock()
	lines := strings.Split(recPending[kind]+text, "\n")
	recPending[kind] = lines[len(lines)-1]
	var record string
	if len(lines) > 1 {
		record = strings.Join(lines[:len(lines)-1], "\n") + "\n"
	}
	fn := recorderFn
	mu.Unlock()
	if record != "" && fn != nil {
		fn(kind, record)
	}
}

func uiWriteScreen(c *hook.Call) {
	mu.Lock()
	active := screenActive
	mu.Unlock()
	if !active || c.HasResult {
		return
	}
	var text string
	if len(c.Args) > 0 {
		text, _ = c.Args[0].(string)
	}
	isError := false
	if len(c.Args) > 1 {
		isError, _ = c.Args[1].(bool)
	}
	end := "\n"
	if len(c.Args) > 2 {
		if s, ok := c.Args[2].(string); ok {
			end = s
		}
	}
	mark := ""
	if len(c.Args) > 3 {
		mark, _ = c.Args[3].(string)
	}
	if !ui.Marked {
		text = ui.MARK.ReplaceAllString(text, "")
		mark = ""
	}
	kind := "out"
	if isError {
		kind = "err"
	}
	if mark != "" && ui.Midline {
		Show("\n")
		recordScreen(kind, "\n")
	}
	payload := ""
	if mark != "" {
		payload = "\x1b_" + mark + "\x1b\\"
	}
	payload += text + end
	ui.Midline = !strings.HasSuffix(text+end, "\n")
	Show(payload)
	recordScreen(kind, payload)
	c.SetResult(nil)
}
