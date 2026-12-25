// Package update ports the bundled g0lite update plugin for g0lite: a newer
// release is looked for in the background of a session and announced above the
// input box, and `/update` checks, announces and installs it.
//
// g0lite is a standalone Go binary: it has no managed installation (script or
// pypi), so Kind is empty by default and Mode is "off". An installer can be
// provided by extending the hooks; no shelling out to install.sh or pip happens
// here, and Latest only fetches from ReleaseURL when one is configured.
//
// Hooks and command:
//
//	core.kernel.start         after; look once in the background when on and asking
//	extensions.input.notes    after; append the update notice above the box
//	f8                        key handler; clear the notice, let the key go on
//	update                    command; update, check, or set on/off
//
// plugin hook targets:
//
//	plugins.g0lite.update.extensions.update.kind     Args: nil           Result: string
//	plugins.g0lite.update.extensions.update.mode     Args: nil           Result: string
//	plugins.g0lite.update.extensions.update.latest   Args: nil           Result: map[string]any
//	plugins.g0lite.update.extensions.update.install  Args: [version]     Result: nil
//	plugins.g0lite.update.extensions.update.update   Args: [found map]   Result: nil
package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/plugin"
	"github.com/k1lgor/g0lite/internal/ui"
	"github.com/k1lgor/g0lite/internal/version"
)

// MODES says whether a start looks for updates, each with what it means.
var MODES = map[string]string{
	"on":  "A start looks for an update and says when there is one",
	"off": "A start does not look for updates",
}

// OPTIONS are what the update command accepts, with what each does.
var OPTIONS = map[string]string{
	"check": "Look for an update, install nothing",
	"-y":    "Install an update without asking",
	"on":    MODES["on"],
	"off":   MODES["off"],
}

// USAGE is the update command's usage line.
const USAGE = "update [-y | check | on | off]"

// The choices of the update dialog.
const (
	UPDATE = "Update"
	LATER  = "Not now"
)

// F8 is the byte sequence of the F8 key, which dismisses the notice.
const F8 = "\x1b[19~"

// Hook target names, exported for extensions and tests.
const (
	KindTarget    = "plugins.g0lite.update.extensions.update.kind"
	ModeTarget    = "plugins.g0lite.update.extensions.update.mode"
	LatestTarget  = "plugins.g0lite.update.extensions.update.latest"
	InstallTarget = "plugins.g0lite.update.extensions.update.install"
	UpdateTarget  = "plugins.g0lite.update.extensions.update.update"
)

// ReleaseURL is the address of release.json. Empty by default: g0lite does not
// call the g0lite Python release feed on its own. Tests set it to an httptest
// server, or an extension extends latest.
var ReleaseURL = ""

// ErrNoFeed is returned by Latest when no update feed is configured.
var ErrNoFeed = errors.New("g0lite has no update feed configured")

// ErrNoInstaller is returned by Install when no installer extension handles the
// release.
var ErrNoInstaller = errors.New("No installer is available for this g0lite build")

var httpClient = &http.Client{Timeout: 30 * time.Second}

var (
	mu         sync.Mutex
	registered bool
	notice     string // shown above the input box until F8
	looking    bool   // the look of this process
)

// Reset clears the notice and registered/looking state (for tests).
func Reset() {
	mu.Lock()
	notice = ""
	looking = false
	registered = false
	mu.Unlock()
}

// Kind says how this g0lite was installed. g0lite is a plain binary with no
// managed installation, so this is empty unless an extension extends it.
func Kind() string {
	res, err := hook.Do(KindTarget, nil, func(c *hook.Call) error {
		c.SetResult("")
		return nil
	})
	if err == nil {
		if s, ok := res.(string); ok {
			return s
		}
	}
	return ""
}

func modeImpl() string {
	if Kind() == "" {
		return "off"
	}
	settings, err := config.Load()
	if err == nil {
		if v, ok := settings["update"].(string); ok && v == "off" {
			return "off"
		}
	}
	return "on"
}

// Mode says whether a start looks for updates: "off" without a managed kind or
// when update in the config is "off", otherwise "on".
func Mode() string {
	res, err := hook.Do(ModeTarget, nil, func(c *hook.Call) error {
		c.SetResult(modeImpl())
		return nil
	})
	if err == nil {
		if s, ok := res.(string); ok {
			return s
		}
	}
	return modeImpl()
}

func latestImpl(ctx context.Context) (map[string]any, error) {
	if strings.TrimSpace(ReleaseURL) == "" {
		return nil, ErrNoFeed
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ReleaseURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "g0lite")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s: %s", ReleaseURL, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	release, err := jsonv.ParseObject(string(data), ReleaseURL)
	if err != nil {
		return nil, err
	}
	if v, ok := release["version"].(string); !ok || strings.TrimSpace(v) == "" {
		return nil, fmt.Errorf("%s: release has no version", ReleaseURL)
	}
	return release, nil
}

// Latest returns the newest release: its version, its notice when it has one,
// and anything else release.json holds. It fetches ReleaseURL when set; an
// extension extends it through the latest hook target.
func Latest(ctx context.Context) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	res, err := hook.DoCtx(ctx, LatestTarget, nil, func(c *hook.Call) error {
		found, err := latestImpl(c.Ctx)
		if err != nil {
			return err
		}
		c.SetResult(found)
		return nil
	})
	if err != nil {
		return nil, err
	}
	switch v := res.(type) {
	case map[string]any:
		if v != nil {
			return v, nil
		}
	case map[string]string:
		out := make(map[string]any, len(v))
		for key, value := range v {
			out[key] = value
		}
		return out, nil
	}
	return nil, errors.New("g0lite update feed returned no release")
}

func versionString(found map[string]any) string {
	if found == nil {
		return ""
	}
	switch v := found["version"].(type) {
	case string:
		return v
	case fmt.Stringer:
		return v.String()
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

// Newer reports whether found is newer than this g0lite's version.
func Newer(found map[string]any) bool {
	have := versionString(found)
	if have == "" {
		return false
	}
	return plugin.Satisfies(have, ">"+version.Version)
}

// Title is what an available update is called.
func Title(found map[string]any) string {
	return fmt.Sprintf("g0lite update available: v%s -> v%s", version.Version, versionString(found))
}

// Install runs the installer of that release through the install hook target.
// No installer is wired by default.
func Install(ctx context.Context, found map[string]any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	_, err := hook.DoCtx(ctx, InstallTarget, []any{versionString(found)}, func(c *hook.Call) error {
		return ErrNoInstaller
	})
	return err
}

// Update installs found through Install and says so, through the update hook
// target.
func Update(ctx context.Context, found map[string]any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	_, err := hook.DoCtx(ctx, UpdateTarget, []any{found}, func(c *hook.Call) error {
		current, ok := c.Args[0].(map[string]any)
		if !ok {
			current = found
		}
		name := versionString(current)
		ui.Write("Updating to v"+name+"...", false, "\n", "")
		if err := Install(c.Ctx, current); err != nil {
			return err
		}
		ui.Write("g0lite v"+name+" is installed", false, "\n", "")
		return nil
	})
	return err
}

// Check looks for a newer release and says so above the input box. A look that
// fails says nothing: there may be no network.
func Check(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	found, err := Latest(ctx)
	if err != nil || !Newer(found) {
		return
	}
	mark := ui.Paint("▲", "22;"+ui.COLORS["warning"], false) // 22: not dimmed, as the row it stands in is
	text := mark + inputbox.Paint("hint", fmt.Sprintf(" Update available: v%s -> v%s, run /update (F8 dismiss)", version.Version, versionString(found)))
	mu.Lock()
	notice = text
	mu.Unlock()
	inputbox.Refresh()
}

func started(c *hook.Call) {
	if Mode() == "off" || !inputbox.Asking() {
		return
	}
	mu.Lock()
	if looking {
		mu.Unlock()
		return
	}
	looking = true
	mu.Unlock()
	go Check(c.Ctx)
}

func getNotice() string {
	mu.Lock()
	defer mu.Unlock()
	return notice
}

func noted(c *hook.Call) {
	text := getNotice()
	if text == "" {
		return
	}
	switch rows := c.Result.(type) {
	case []string:
		c.SetResult(append(rows, text))
	case []any:
		c.SetResult(append(rows, text))
	default:
		c.SetResult([]string{text})
	}
}

func dismiss(box *inputbox.Box, key string) bool {
	mu.Lock()
	notice = ""
	mu.Unlock()
	return false
}

// Manage runs the update command: update on|off, or check or install a newer
// release.
func Manage(ctx context.Context, args string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	args = strings.TrimSpace(args)
	if _, ok := MODES[args]; ok {
		if err := config.Save(map[string]any{"update": args}, true); err != nil {
			return err
		}
		ui.Write("Looking for updates at a start: "+args, false, "\n", "")
		return nil
	}
	if args != "" && args != "-y" && args != "check" {
		return fmt.Errorf("Usage: %s", USAGE)
	}
	if Kind() == "" {
		return errors.New("This g0lite binary is not managed by an installer: update it by building it from source")
	}
	ui.Write("Checking for updates...", false, "\n", "")
	found, err := Latest(ctx)
	if err != nil {
		return err
	}
	if !Newer(found) {
		ui.Write(fmt.Sprintf("A g0lite v%s is up to date", version.Version), false, "\n", "")
		return nil
	}
	lines := []string{Title(found)}
	if text, ok := found["notice"].(string); ok && text != "" {
		lines = append(lines, text)
	}
	ui.Write(strings.Join(lines, "\n"), false, "\n", "")
	if args == "check" || (args == "" && !inputbox.Asking()) {
		name := config.Command
		if name == "" {
			name = "g0lite"
		}
		ui.Write("Install it with: "+name+" update -y", false, "\n", "")
		return nil
	}
	run := args == "-y"
	if !run {
		answer, ok, err := inputbox.Run(ctx, &inputbox.Box{
			Label:   "Update now?",
			Choices: []inputbox.Choice{{Text: UPDATE}, {Text: LATER}},
		})
		if err != nil {
			return err
		}
		run = ok && answer == UPDATE
	}
	if !run {
		return nil
	}
	return Update(ctx, found)
}

// Register installs the update hooks, key, command and startup look. It is
// idempotent.
func Register() {
	mu.Lock()
	if registered {
		mu.Unlock()
		return
	}
	registered = true
	mu.Unlock()
	inputbox.RegisterKey(F8, "f8")
	inputbox.On("f8", dismiss)
	hook.After("core.kernel.start", 0, started)
	hook.After("extensions.input.notes", 0, noted)
	command.Register(command.Command{
		Name:        "update",
		Description: "Update g0lite, or set whether a start looks for updates",
		Options:     OPTIONS,
		Run: func(args string) (int, error) {
			if err := Manage(context.Background(), args); err != nil {
				return 1, err
			}
			return 0, nil
		},
	})
}
