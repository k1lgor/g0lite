package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/k1lgor/g0lite/internal/agent"
	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/header"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/kernel"
	"github.com/k1lgor/g0lite/internal/ui"
)

func nowISO() string { return time.Now().Format("2006-01-02") }

func cleanupHook(c *hook.Call) {
	days, _ := c.Args[0].(int)
	n, err := chat.Cleanup(days)
	if err != nil {
		c.SetError(err)
		return
	}
	ui.Write(fmt.Sprintf("Chats deleted: %d", n), false, "\n", "")
}

func shutdownHook(c *hook.Call) {
	reloading, _ := c.Args[0].(bool)
	defer chat.End()
	if !reloading {
		if msg := chat.Farewell(); msg != "" {
			if f, ok := ui.Terminal.(*os.File); ok {
				_, _ = f.WriteString(msg)
			} else {
				ui.Write(msg, false, "", "")
			}
		}
	}
}

func registerBuiltin() {
	hook.After("extensions.commands.cleanup", 0, cleanupHook)
	hook.After("extensions.commands.shutdown", 0, shutdownHook)

	command.Register(command.Command{
		Name:        "help",
		Description: "List commands",
		Aliases:     []string{"?"},
		Run: func(args string) (int, error) {
			ui.Write("Launch options before the command\n  --config='{\"model\":\"...\"}'   Override settings for this process\n  --isolated                   Save overrides, settings and secrets in the chat", false, "\n", "")
			m, _ := command.List()
			names := make([]string, 0, len(m))
			for k := range m {
				names = append(names, k)
			}
			sortStrings(names)
			for _, k := range names {
				cmd := m[k]
				all := append([]string{cmd.Name}, cmd.Aliases...)
				for i := range all {
					all[i] = "/" + all[i]
				}
				ns := strings.Join(all, ", ")
				pad := ns
				if len([]rune(pad)) < 20 {
					pad += strings.Repeat(" ", 20-len([]rune(pad)))
				}
				line := "  " + ui.Paint(pad, "highlight", false) + " " + cmd.Description
				if len(cmd.Options) > 0 {
					keys := orderedOptionKeys(cmd.Name, cmd.Options)
					line += " [" + strings.Join(keys, " | ") + "]"
				}
				ui.Write(line, false, "\n", "")
			}
			return 0, nil
		},
	})
	command.Register(command.Command{
		Name:        "init",
		Description: "Create .g0lite for this folder or another: init [folder | shared | personal]",
		Options: map[string]string{
			"shared":   "Put the config into the folder itself, to share with the project (default)",
			"personal": "Keep the config in your own ~/.g0lite config root, not in the folder",
		},
		Run: func(args string) (int, error) {
			args = strings.TrimSpace(args)
			cwd, _ := os.Getwd()
			target := cwd
			personal := false
			rest := ""
			switch {
			case args == "" || args == "shared":
			case args == "personal":
				personal = true
			default:
				rest = expandUser(args)
				abs, err := filepath.Abs(rest)
				if err != nil {
					return 1, err
				}
				if st, err := os.Stat(abs); err != nil {
					return 1, err
				} else if !st.IsDir() {
					return 1, fmt.Errorf("%s is not a folder", abs)
				}
				target = abs
			}
			if abs, err := filepath.Abs(target); err == nil {
				target = abs
			}
			homeIsTarget := filepath.Clean(filepath.Join(target, ".g0lite")) == filepath.Clean(config.Home)
			if homeIsTarget && args != "" {
				return 1, fmt.Errorf("%s is g0lite's own folder. Config files of this directory are stored in %s", config.Home, config.Personal(""))
			}
			var root string
			switch {
			case homeIsTarget:
				// In the home folder .g0lite is the instance home itself; its
				// project config is the global root.
				root = config.Personal("")
			case personal:
				root = config.Personal(target)
			default:
				// /init puts a .g0lite folder in the target folder itself and
				// trusts it, so the folder is visible and used right there.
				root = filepath.Join(target, ".g0lite")
				if err := config.SetTrust(target, true); err != nil {
					return 1, err
				}
			}
			for _, name := range []string{"extensions", "skills"} {
				if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
					return 1, err
				}
			}
			rows := []string{
				"Directory specific configuration initialized for " + target + ".",
				"Config files stored in " + root,
				"Current configs hierarchy:",
			}
			for _, row := range header.Hierarchy(false) {
				rows = append(rows, " - "+row)
			}
			note := strings.TrimSpace("/init " + args)
			if rest != "" {
				note = "/init " + rest
			}
			agent.Note(note, strings.Join(rows, "\n"))
			return 0, nil
		},
	})
	command.Register(command.Command{
		Name:        "cleanup",
		Description: "Delete old g0lite files such as chats: cleanup <days>, 7 by default",
		Run: func(args string) (int, error) {
			args = strings.TrimSpace(args)
			days := 7
			if args != "" {
				n, err := strconv.Atoi(args)
				if err != nil || n < 0 {
					return 1, errors.New("It is cleanup, or cleanup <days>")
				}
				days = n
			}
			label := fmt.Sprintf("Delete g0lite files older than %d days? This does not mean projects or other files created by the agent, only history, caches etc.", days)
			run := true
			if inputbox.Asking() {
				answer, ok, err := inputbox.Run(context.Background(), &inputbox.Box{
					Label:   label,
					Choices: []inputbox.Choice{{Text: "delete"}, {Text: "cancel"}},
				})
				if err != nil {
					return 1, err
				}
				run = ok && answer == "delete"
			}
			if run {
				if _, err := hook.Do("extensions.commands.cleanup", []any{days}, func(c *hook.Call) error {
					c.SetResult(nil)
					return nil
				}); err != nil {
					return 1, err
				}
			}
			return 0, nil
		},
	})
	command.Register(command.Command{
		Name:        "reload",
		Description: "Restart g0lite and load extensions again",
		Aliases:     []string{"restart"},
		Run: func(args string) (int, error) {
			var next []string
			if strings.TrimSpace(args) != "" {
				next = []string{strings.TrimSpace(args)}
			}
			if err := restartWith(next, true); err != nil {
				return 1, err
			}
			return 0, nil
		},
	})
	command.Register(command.Command{
		Name:        "exit",
		Description: "Exit g0lite",
		Aliases:     []string{"quit"},
		Run: func(args string) (int, error) {
			shutdown(false)
			os.Exit(0)
			return 0, nil
		},
	})
	command.Register(command.Command{
		Name:        "trust",
		Description: "Use this project's AGENTS.md, .g0lite and .agents/skills",
		Options:     map[string]string{"off": "Take the trust back"},
		Run: func(args string) (int, error) {
			projects := config.Projects("")
			if len(projects) == 0 {
				return 1, errors.New("No AGENTS.md, .g0lite or .agents/skills here or in a folder above")
			}
			for _, p := range projects {
				if err := config.SetTrust(p, strings.TrimSpace(args) != "off"); err != nil {
					return 1, err
				}
				if strings.TrimSpace(args) == "off" {
					ui.Write("Not trusted: "+p, false, "\n", "")
				} else {
					ui.Write("Trusted: "+p, false, "\n", "")
				}
			}
			if inputbox.OnTerminal() {
				if err := restartWith(nil, true); err != nil {
					return 1, err
				}
			}
			return 0, nil
		},
	})
	command.Register(command.Command{
		Name:        "info",
		Description: "Show what this g0lite is and what applies here: version, session, config roots, plugins, skills",
		Run:         infoCommand,
	})
	command.Register(command.Command{
		Name:        "cwd",
		Description: "Show the working directory, or move the session to another: cwd [path]",
		Run: func(args string) (int, error) {
			args = strings.TrimSpace(args)
			cwd, _ := os.Getwd()
			if args == "" {
				agent.Note("/cwd", cwd)
				return 0, nil
			}
			target := expandUser(args)
			if err := os.Chdir(target); err != nil {
				return 1, err
			}
			if abs, err := filepath.Abs(os.Args[0]); err == nil {
				os.Args[0] = abs
			}
			now, _ := os.Getwd()
			agent.Note("/cwd "+args, "Working directory changed to "+now)
			if err := restartWith(nil, true); err != nil {
				return 1, err
			}
			return 0, nil
		},
	})
	command.Register(command.Command{
		Name:        "title",
		Description: "Name this chat: title, or title <text>",
		Run: func(args string) (int, error) {
			meta := chat.Meta()
			if len(meta) == 0 {
				return 1, errors.New("There is no chat to name outside a session")
			}
			now, _ := meta["title"].(string)
			text := strings.TrimSpace(args)
			if text == "" && inputbox.Asking() {
				box := &inputbox.Box{Text: now, Label: "Chat name", Cursor: utf8.RuneCountInString(now)}
				if chosen, ok, err := inputbox.Run(context.Background(), box); err == nil && ok {
					text = strings.TrimSpace(chosen)
				} else if err != nil {
					return 1, err
				}
			}
			if text == "" || text == now {
				if now != "" {
					ui.Write(now, false, "\n", "")
				} else {
					ui.Write("This chat has no title", false, "\n", "")
				}
				return 0, nil
			}
			chat.Update("title", text)
			agent.Note("/title "+text, "Chat named "+text)
			return 0, nil
		},
	})
	command.Register(command.Command{
		Name:        "redraw",
		Description: "Clear the screen and draw the chat again",
		Run: func(args string) (int, error) {
			redrawChat()
			return 0, nil
		},
	})
	command.Register(command.Command{
		Name:        "clear",
		Description: "Clear the screen and start a new chat",
		Aliases:     []string{"new"},
		Run: func(args string) (int, error) {
			if chatRunning {
				if err := chat.Change(""); err != nil {
					return 1, err
				}
				return 0, nil
			}
			ui.Clear()
			if err := kernel.Session(context.Background()); err != nil {
				return 1, err
			}
			return 0, nil
		},
	})
	command.Register(command.Command{
		Name:        "resume",
		Description: "Continue a saved chat: resume, or resume <id> [command to run in it]",
		Run:         resumeCommand,
	})
}

// preferredOptionOrder mirrors the insertion order of g0lite's command option
// dicts, so /help lists options the same way.
var preferredOptionOrder = map[string][]string{
	"goal":      {"pause", "resume", "finish", "fail", "edit", "clear", "limit"},
	"plugins":   {"list", "on", "off", "check", "install", "update", "remove"},
	"reasoning": {"default", "none", "minimal", "low", "medium", "high", "xhigh", "max"},
	"update":    {"check", "-y", "on", "off"},
	"verbosity": {"minimal", "compact", "default", "preview"},
}

func orderedOptionKeys(name string, options map[string]string) []string {
	var keys []string
	seen := map[string]bool{}
	if pref, ok := preferredOptionOrder[name]; ok {
		for _, k := range pref {
			if _, ok := options[k]; ok {
				keys = append(keys, k)
				seen[k] = true
			}
		}
	}
	var rest []string
	for k := range options {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sortStrings(rest)
	return append(keys, rest...)
}

func resumeCommand(args string) (int, error) {
	args = strings.TrimSpace(args)
	if args == "" {
		rows := chat.List()
		if !inputbox.Asking() || len(rows) == 0 {
			lines := chat.Listing()
			if len(lines) == 0 {
				ui.Write("No saved chats", false, "\n", "")
				return 0, nil
			}
			ui.Write(ui.Paint(fmt.Sprintf("%-10s  %7s  last message", "id", "updated"), "muted", false), false, "\n", "")
			for _, line := range lines {
				ui.Write(line+ui.CUT, false, "\n", "")
			}
			return 0, nil
		}
		now := time.Now()
		choices := make([]inputbox.Choice, 0, len(rows))
		for _, row := range rows {
			age := chat.Age(now.Sub(row.When).Seconds())
			message := strings.Join(strings.Fields(row.Message), " ")
			choices = append(choices, inputbox.Choice{Text: row.ID, Description: fmt.Sprintf("%7s  %s", age, message)})
		}
		chosen, ok, err := inputbox.Run(context.Background(), &inputbox.Box{Label: "Resume a chat", Choices: choices})
		if err != nil {
			return 1, err
		}
		if !ok || chosen == "" {
			return 0, nil
		}
		if err := chat.Change(chosen); err != nil {
			return 1, err
		}
		return 0, nil
	}
	id, commandText, _ := strings.Cut(args, " ")
	commandText = strings.TrimSpace(commandText)
	if chatRunning {
		if err := chat.ChangeCommand(id, commandText); err != nil {
			return 1, err
		}
		return 0, nil
	}
	if err := chat.Resume(id, commandText); err != nil {
		return 1, err
	}
	if err := kernel.Session(context.Background()); err != nil {
		return 1, err
	}
	return 0, nil
}
