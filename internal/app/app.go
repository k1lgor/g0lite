// Package app boots g0lite and wires the bundled extensions, commands and hooks.
package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/k1lgor/g0lite/internal/agent"
	"github.com/k1lgor/g0lite/internal/assets"
	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/compact"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/contextfiles"
	"github.com/k1lgor/g0lite/internal/header"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/kernel"
	"github.com/k1lgor/g0lite/internal/markdown"
	"github.com/k1lgor/g0lite/internal/paste"
	"github.com/k1lgor/g0lite/internal/plugin"
	"github.com/k1lgor/g0lite/internal/progress"
	"github.com/k1lgor/g0lite/internal/promptcache"
	"github.com/k1lgor/g0lite/internal/runtimeext"
	"github.com/k1lgor/g0lite/internal/sessionipc"
	"github.com/k1lgor/g0lite/internal/sessionstate"
	"github.com/k1lgor/g0lite/internal/skills"
	"github.com/k1lgor/g0lite/internal/statusline"
	"github.com/k1lgor/g0lite/internal/steer"
	"github.com/k1lgor/g0lite/internal/terminal"
	"github.com/k1lgor/g0lite/internal/ui"
	"github.com/k1lgor/g0lite/internal/version"
	"github.com/k1lgor/g0lite/internal/wait"

	"github.com/k1lgor/g0lite/internal/bundled/acp"
	"github.com/k1lgor/g0lite/internal/bundled/goal"
	"github.com/k1lgor/g0lite/internal/bundled/heal"
	"github.com/k1lgor/g0lite/internal/bundled/image"
	"github.com/k1lgor/g0lite/internal/bundled/pipe"
	"github.com/k1lgor/g0lite/internal/bundled/providers"
	"github.com/k1lgor/g0lite/internal/bundled/subagent"
	"github.com/k1lgor/g0lite/internal/bundled/tips"
	"github.com/k1lgor/g0lite/internal/bundled/transcript"
	"github.com/k1lgor/g0lite/internal/bundled/update"
)

var (
	chatRunning bool
	screenOn    bool
)

// Main is the g0lite entry point; it returns the process exit code.
func Main() int {
	argv, err := takeHomeFlag(os.Args[1:])
	if err != nil {
		ui.Fail(err)
		return 1
	}
	home := config.DefaultHome()
	root := filepath.Join(home, "app")
	if err := assets.Materialize(root); err != nil {
		fmt.Fprintln(os.Stderr, "g0lite:", err)
		return 1
	}
	config.SetDirs(home, root)
	config.Command = launcherName()
	if err := ensureGlobalRoot(); err != nil {
		ui.Fail(err)
		return 1
	}

	remaining, err := chat.ParseLaunch(argv)
	if err != nil {
		ui.Fail(err)
		return 1
	}
	chat.Restart = func(args []string, resume bool) error {
		return restartWith(args, resume)
	}

	if err := config.LoadEnv(); err != nil {
		ui.Fail(err)
		return 1
	}

	opts := chat.ParsedLaunch()
	if opts.Target != "" && len(remaining) > 0 {
		return forward(opts.Target, strings.Join(remaining, " "))
	}

	if err := boot(); err != nil {
		ui.Fail(err)
		return 1
	}

	if opts.Isolated && len(remaining) > 0 {
		cwd, _ := os.Getwd()
		if err := chat.Open(cwd); err != nil {
			ui.Fail(err)
			return 1
		}
	}

	if err := askTrust(remaining); err != nil {
		ui.Fail(err)
		return 1
	}

	ctx := context.Background()
	code, err := kernel.Run(ctx, remaining)
	if err != nil {
		ui.Fail(err)
		if code == 0 {
			code = 1
		}
	}
	shutdown(false)
	return code
}

func launcherName() string {
	exe, err := os.Executable()
	if err == nil {
		return exe
	}
	return "g0lite"
}

func forward(id, line string) int {
	out, code, err := sessionipc.Send(id, line)
	if err != nil {
		ui.Write(fmt.Sprintf("No running session %s", id), true, "\n", "")
		return 1
	}
	ui.Write(out, false, "", "")
	return code
}

func boot() error {
	plugin.RegisterConfigHooks()
	loaded, err := plugin.Enabled()
	if err != nil {
		return err
	}
	plugin.SetLoaded(loaded)
	if err := skills.Load(""); err != nil {
		return err
	}

	markdown.Register()
	header.Register()
	agent.Register()
	compact.Register()
	promptcache.Register()
	steer.Register()
	wait.Register()
	registerSession()
	registerBuiltin()
	registerModelCommands()
	registerPluginCommands()
	registerSections()
	registerStatusItems()
	registerOptional()
	runtimeext.Load()
	return nil
}

// registerSections installs bundled system prompt sections and chat life-cycle hooks.
func registerSections() {
	hook.After("extensions.agent.sections", 0, func(c *hook.Call) {
		parts := ensureSections(c)
		if txt, err := contextfiles.Text(""); err == nil && txt != "" {
			if p, err := config.Prompt("context"); err == nil {
				parts["context"] = strings.ReplaceAll(p, "{files}", txt)
			}
		}
	})
	hook.After("extensions.agent.sections", 0, func(c *hook.Call) {
		parts := ensureSections(c)
		if len(skills.Loaded()) > 0 {
			if p, err := config.Prompt("skills"); err == nil {
				parts["skills"] = strings.ReplaceAll(p, "{skills}", skills.Listing())
			}
		}
	})
	hook.After("extensions.agent.sections", 0, func(c *hook.Call) {
		parts := ensureSections(c)
		if p, err := config.Prompt("date"); err == nil {
			parts["date"] = strings.ReplaceAll(p, "{date}", todayISO())
		}
	})
	hook.After("extensions.agent.sections", 1, func(c *hook.Call) {
		parts := ensureSections(c)
		cwd, _ := os.Getwd()
		if p, err := config.Prompt("cwd"); err == nil {
			parts["cwd"] = strings.ReplaceAll(p, "{cwd}", cwd)
		}
	})

	// Chat lifecycle.
	hook.Before("core.kernel.start", -100, beginSession)
	hook.After("core.kernel.start", 1000, runFirst)
	hook.Before("extensions.input.trace", 0, func(c *hook.Call) {
		if text, ok := c.Args[0].(string); ok {
			chat.Record("in", text)
		}
	})
	hook.After("extensions.input.prompt", 0, func(c *hook.Call) {
		text, ok := c.Result.(string)
		if !ok || text == "" {
			return
		}
		if !strings.HasPrefix(text, "/") {
			chat.Record("in", text)
		}
		chat.AddInput(text)
		if chat.Saved() {
			_ = chat.Save()
		}
	})
	hook.After("core.kernel.message", -1, func(c *hook.Call) {
		if len(chat.Meta()) > 0 && !chat.Saved() {
			if err := chat.Save(); err != nil {
				c.SetError(err)
			}
		}
	})
	hook.Before("extensions.input.resized", 0, func(c *hook.Call) {
		if screenOn {
			redrawChat()
		}
	})
	hook.After("extensions.chat.old", 0, func(c *hook.Call) {
		folders, _ := c.Result.([]string)
		var out []string
		for _, f := range folders {
			if !sessionipc.Probe(filepath.Base(f)) {
				out = append(out, f)
			}
		}
		c.SetResult(out)
	})
}

func ensureSections(c *hook.Call) map[string]string {
	switch m := c.Result.(type) {
	case map[string]string:
		return m
	case map[string]any:
		out := map[string]string{}
		for k, v := range m {
			if s, ok := v.(string); ok {
				out[k] = s
			}
		}
		c.SetResult(out)
		return out
	}
	out := map[string]string{}
	c.SetResult(out)
	return out
}

func beginSession(c *hook.Call) {
	cwd, _ := os.Getwd()
	if err := chat.Open(cwd); err != nil {
		c.SetError(err)
		return
	}
	chatRunning = true
	sessionstate.SetSessionActive(true)
	if !inputbox.OnTerminal() {
		return
	}
	inputbox.InstallScreen()
	inputbox.SetRecorder(func(kind, text string) {
		chat.Record(kind, text)
	})
	screenOn = true
	inputbox.History = append([]string(nil), chat.History()...)
	if chat.Saved() && len(chat.Events()) > 0 {
		redrawChat()
	}
}

func runFirst(c *hook.Call) {
	first := chat.TakeFirst()
	if first == "" {
		return
	}
	line := "/" + strings.TrimLeft(first, "/")
	if inputbox.OnTerminal() {
		_ = chat.Start(func(ctx context.Context) error {
			kernel.Attempt(ctx, line)
			return nil
		})
	} else {
		kernel.Attempt(context.Background(), line)
	}
}

func redrawChat() {
	ui.Clear()
	for _, ev := range chat.Events() {
		if ev.Kind == "in" {
			inputbox.Echo(ev.Text)
		} else {
			inputbox.Show(ev.Text)
		}
	}
}

func shutdown(reloading bool) {
	_, _ = hook.Do("extensions.commands.shutdown", []any{reloading}, func(c *hook.Call) error {
		c.SetResult(nil)
		return nil
	})
}

func restartWith(args []string, resume bool) error {
	shutdown(true)
	full := chat.RestartArgs(args, resume)
	return replaceProcess(full)
}

// askTrust asks about project folders not decided on yet (mirrors extensions/trust.py).
func askTrust(argv []string) error {
	word := ""
	if len(argv) > 0 {
		word = strings.TrimLeft(strings.SplitN(argv[0], " ", 2)[0], "/-")
	}
	if word == "trust" {
		return nil
	}
	var unknown []string
	for _, d := range config.Projects("") {
		if _, known := config.Trust(d); !known {
			unknown = append(unknown, d)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	if !inputbox.Asking() {
		ui.Write(fmt.Sprintf("Not trusted yet, so not used: %s. `%s trust` accepts.", strings.Join(unknown, ", "), config.Command), true, "\n", "")
		return nil
	}
	lines := []string{"Trust these folders? AGENTS.md and .agents/skills instruct the agent. .g0lite can run code."}
	for _, d := range unknown {
		lines = append(lines, "  "+d)
	}
	answer, ok, err := inputbox.Run(context.Background(), &inputbox.Box{
		Label: strings.Join(lines, "\n"),
		Choices: []inputbox.Choice{
			{Text: "trust", Description: "Use their instructions, extensions, skills and settings"},
			{Text: "skip", Description: "Go on without them"},
		},
	})
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	for _, p := range unknown {
		if err := config.SetTrust(p, answer == "trust"); err != nil {
			return err
		}
	}
	if answer == "trust" {
		return restartWith(os.Args[1:], false)
	}
	return nil
}

// pluginEnabled reports whether a bundled plugin of author g0lite is on.
func pluginEnabled(name string) bool {
	for _, p := range plugin.Loaded {
		if p.Name == "g0lite/"+name {
			return true
		}
	}
	return false
}

// registerOptional wires packages that register their own hooks/commands.
func registerOptional() {
	terminal.RegisterTool()
	setTerminalRunningCount(terminal.RunningCount)
	registerBackground()
	paste.Register()
	statusline.Register()
	progress.Register()
	if pluginEnabled("anthropic") {
		providers.RegisterAnthropic()
	}
	if pluginEnabled("bedrock") {
		providers.RegisterBedrock()
	}
	if pluginEnabled("codex") {
		providers.RegisterCodex()
	}
	if pluginEnabled("gemini") {
		providers.RegisterGemini()
	}
	if pluginEnabled("heal") {
		heal.Register()
	}
	if pluginEnabled("image") {
		image.Register()
	}
	if pluginEnabled("goal") {
		goal.Register()
	}
	if pluginEnabled("tips") {
		tips.Register()
	}
	if pluginEnabled("transcript") {
		transcript.Register()
	}
	if pluginEnabled("update") {
		update.Register()
	}
	if pluginEnabled("acp") {
		acp.Register()
	}
	if pluginEnabled("pipe") {
		pipe.Register()
	}
	if pluginEnabled("subagent") {
		subagent.Register()
	}
}

// helpers

func todayISO() string {
	return nowISO()
}

func expandUser(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		home := config.UserHome()
		if home != "" {
			if path == "~" {
				return home
			}
			return filepath.Join(home, path[2:])
		}
	}
	return path
}

func infoCommand(args string) (int, error) {
	settings, _ := config.Load()
	loaded := map[string]bool{}
	for _, p := range plugin.Loaded {
		loaded[p.Name] = true
	}
	found, _ := plugin.Found()
	var pluginRows []string
	names := make([]string, 0, len(found))
	for n := range found {
		names = append(names, n)
	}
	sortStrings(names)
	for _, n := range names {
		p := found[n]
		ver := ""
		if v, ok := p.Meta["version"].(string); ok {
			ver = v
		}
		row := strings.TrimSpace(n + " " + ver)
		if !loaded[n] {
			row += "  (off)"
		}
		pluginRows = append(pluginRows, row)
	}
	var notTrusted []string
	for _, d := range config.Projects("") {
		if v, known := config.Trust(d); !known || !v {
			notTrusted = append(notTrusted, d)
		}
	}
	var skillRows []string
	for _, sk := range skills.Loaded() {
		skillRows = append(skillRows, sk.Name+"  "+sk.Path)
	}
	cwd, _ := os.Getwd()
	provider, _ := settings["provider"].(string)
	model, _ := settings["model"].(string)
	modelLine := strings.TrimSpace(strings.Join(nonEmpty(provider, model), " / "))
	rows := []struct {
		label string
		lines []string
	}{
		{"g0lite", []string{version.Version + ", on Go " + goVersion()}},
		{"Installation", []string{config.Root}},
		{"Command", []string{config.Command}},
		{"Working directory", []string{cwd}},
		{"Chat", []string{chat.ID()}},
		{"Session socket", []string{Listening()}},
		{"Model", []string{modelLine}},
		{"Configs hierarchy, the last has the last word", header.Hierarchy(true)},
		{"Not trusted", notTrusted},
		{"Context files, closest first", contextfiles.Files("")},
		{"Plugins", pluginRows},
		{"Skills", skillRows},
	}
	for _, row := range rows {
		if len(row.lines) == 0 || (len(row.lines) == 1 && row.lines[0] == "") {
			continue
		}
		if len(row.lines) == 1 {
			ui.Write(ui.Paint(row.label+": ", "primary", false)+row.lines[0], false, "\n", "")
		} else {
			ui.Write(ui.Paint(row.label+":", "primary", false), false, "\n", "")
			for _, line := range row.lines {
				ui.Write("  "+line, false, "\n", "")
			}
		}
	}
	return 0, nil
}

func firstOrEmpty(lines []string) string {
	if len(lines) > 0 {
		return lines[0]
	}
	return ""
}

func nonEmpty(vals ...string) []string {
	var out []string
	for _, v := range vals {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

var _ = errors.New
var _ = utf8.RuneCountInString
