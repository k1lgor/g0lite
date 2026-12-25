package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/k1lgor/g0lite/internal/agent"
	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/plugin"
	"github.com/k1lgor/g0lite/internal/ui"
)

const pluginCaution = "A plugin is code of someone else. It runs with your permissions and reaches your files and keys, from the moment it is installed. Install only what you trust."

func pluginManager() *plugin.Manager {
	m := plugin.NewManager()
	m.Token = func(ctx context.Context) (string, error) {
		if !inputbox.Asking() {
			return "", errors.New("no terminal to ask for a GitHub token")
		}
		value, ok, err := inputbox.Run(ctx, &inputbox.Box{Label: "GitHub token", Secret: true})
		if err != nil {
			return "", err
		}
		if !ok {
			return "", errors.New("no GitHub token")
		}
		return strings.TrimSpace(value), nil
	}
	return m
}

func pluginWarnings() []string {
	warns, err := plugin.Warnings()
	if err != nil {
		return nil
	}
	return warns
}

func pluginChanged(line, result string) error {
	rows := []string{result}
	rows = append(rows, pluginWarnings()...)
	agent.Note(strings.TrimSpace("/plugins "+line), strings.Join(rows, "\n"))
	if Local() {
		if err := restartWith(nil, true); err != nil {
			return err
		}
		return nil
	}
	ui.Write("A running session loads it with /reload", false, "\n", "")
	return nil
}

func choosePlugins(ctx context.Context) error {
	m := pluginManager()
	was := map[string]bool{}
	if entries, err := m.Listing(); err == nil {
		for _, e := range entries {
			was[e.Name] = e.On
		}
	}
	toChoices := func() []inputbox.Choice {
		choices, _ := m.ChooseEntries()
		out := make([]inputbox.Choice, 0, len(choices))
		for _, ch := range choices {
			out = append(out, inputbox.Choice{Text: ch.Text, Description: ch.Description})
		}
		return out
	}
	box := &inputbox.Box{Label: "Plugins: Enter turns on or off, Esc closes", Choices: toChoices()}
	box.OnKey = func(dialog *inputbox.Box, key string) bool {
		if key != "enter" {
			return false
		}
		shown := inputbox.Completions(dialog)
		pick := dialog.Picked()
		if pick >= 0 && pick < len(shown) {
			name := shown[pick].Text
			found, _ := plugin.Found()
			if _, ok := found[name]; ok {
				entries, _ := m.Listing()
				on := map[string]bool{}
				for _, e := range entries {
					on[e.Name] = e.On
				}
				_ = m.Switch(name, !on[name])
				dialog.Choices = toChoices()
			}
		}
		return true
	}
	if _, _, err := inputbox.Run(ctx, box); err != nil {
		return err
	}
	entries, _ := m.Listing()
	now := map[string]bool{}
	for _, e := range entries {
		now[e.Name] = e.On
	}
	var changedNames []string
	for name, on := range now {
		if old, ok := was[name]; ok && old != on {
			changedNames = append(changedNames, name)
		} else if !ok && on {
			changedNames = append(changedNames, name)
		} else if ok && !on && old {
			changedNames = append(changedNames, name)
		}
	}
	for name, old := range was {
		if _, ok := now[name]; !ok && old {
			changedNames = append(changedNames, name)
		}
	}
	if len(changedNames) > 0 {
		sortStrings(changedNames)
		var lines []string
		for _, name := range changedNames {
			state := "off"
			if now[name] {
				state = "on"
			}
			lines = append(lines, name+" is "+state)
		}
		return pluginChanged("", strings.Join(lines, "\n"))
	}
	return nil
}

func pluginsCommand(ctx context.Context, args string) (int, error) {
	m := pluginManager()
	defer m.ForgetToken()
	fields := strings.Fields(args)
	yes := false
	var words []string
	for _, f := range fields {
		if f == "-y" {
			yes = true
		} else {
			words = append(words, f)
		}
	}
	action, name := "", ""
	if len(words) > 0 {
		action = words[0]
	}
	if len(words) > 1 {
		name = words[1]
	}
	if name == "" && action != "" && action != "list" && action != "update" {
		return 1, fmt.Errorf("Which plugin? plugins %s <author/repo>", action)
	}
	switch action {
	case "on", "off":
		if err := m.Switch(name, action == "on"); err != nil {
			return 1, err
		}
		if err := pluginChanged(action+" "+name, name+" is "+action); err != nil {
			return 1, err
		}
		return 0, nil
	case "check":
		rows, err := m.ScanText(ctx, name)
		if err != nil {
			return 1, err
		}
		ui.Write(plugin.Report(rows), false, "\n", "")
		return 0, nil
	case "install":
		rows, err := m.ScanText(ctx, name)
		if err != nil {
			return 1, err
		}
		var fresh []plugin.Row
		for _, row := range rows {
			if !row.Installed && row.Error == "" {
				fresh = append(fresh, row)
			}
		}
		ui.Write(plugin.Report(rows), false, "\n", "")
		if len(fresh) == 0 {
			ui.Write("Nothing to install", false, "\n", "")
			if len(rows) > 0 && rows[0].Error != "" {
				return 1, nil
			}
			return 0, nil
		}
		ui.Write(ui.Paint(pluginCaution, "warning", false), false, "\n", "")
		if !yes {
			if !inputbox.Asking() {
				ui.Write("Nothing was installed. With -y it is.", false, "\n", "")
				return 1, nil
			}
			var names []string
			for _, row := range fresh {
				names = append(names, row.Name)
			}
			answer, ok, err := inputbox.Run(ctx, &inputbox.Box{
				Label: "Install? " + pluginCaution,
				Choices: []inputbox.Choice{
					{Text: "install", Description: strings.Join(names, ", ")},
					{Text: "cancel"},
				},
			})
			if err != nil {
				return 1, err
			}
			if !ok || answer != "install" {
				return 0, nil
			}
		}
		installed, warns, err := m.Install(ctx, fresh)
		for _, w := range warns {
			ui.Write(w, false, "\n", "")
		}
		if err != nil {
			return 1, err
		}
		if err := pluginChanged("install "+name, "Installed "+strings.Join(installed, ", ")); err != nil {
			return 1, err
		}
		return 0, nil
	case "update":
		updated, err := m.Update(ctx, name)
		if err != nil {
			return 1, err
		}
		if len(updated) > 0 {
			if err := pluginChanged(strings.TrimSpace("update "+name), "Updated "+strings.Join(updated, ", ")); err != nil {
				return 1, err
			}
		} else {
			ui.Write("Nothing to update", false, "\n", "")
		}
		return 0, nil
	case "remove":
		if err := m.Remove(name); err != nil {
			return 1, err
		}
		if err := pluginChanged("remove "+name, "Removed "+name); err != nil {
			return 1, err
		}
		return 0, nil
	case "", "list":
		if action != "" || !inputbox.Asking() {
			rows := m.ListRows()
			if len(rows) == 0 {
				ui.Write("No plugins", false, "\n", "")
			} else {
				ui.Write(strings.Join(rows, "\n"), false, "\n", "")
			}
			return 0, nil
		}
		if err := choosePlugins(ctx); err != nil {
			return 1, err
		}
		return 0, nil
	default:
		return 1, fmt.Errorf("plugins %s is not known: on, off, check, install, update, remove", action)
	}
}

func registerPluginCommands() {
	command.Register(command.Command{
		Name:        "plugins",
		Description: "List plugins and turn them on or off",
		Aliases:     []string{"plugin"},
		Options: map[string]string{
			"list":    "Write the plugins and whether they are on",
			"on":      "Turn a plugin on: on <author/repo>",
			"off":     "Turn a plugin off: off <author/repo>",
			"check":   "Show a plugin and what it depends on, installing nothing: check <source>",
			"install": "Install a plugin and what it depends on: install [-y] <source>",
			"update":  "Download installed plugins again: update [<author/repo>]",
			"remove":  "Delete an installed plugin: remove <author/repo>",
		},
		Run: func(args string) (int, error) {
			return pluginsCommand(context.Background(), args)
		},
	})
	hook.After("core.kernel.start", 1, func(c *hook.Call) {
		if !inputbox.OnTerminal() {
			return
		}
		rows, err := plugin.Absent()
		if err != nil || len(rows) == 0 {
			return
		}
		var texts []string
		for _, row := range rows {
			texts = append(texts, row.Text)
		}
		ui.Write(ui.Paint("▲ ", "warning", false)+ui.Paint("Plugins "+strings.Join(texts, "; "), "muted", false), false, "\n", "")
	})
}
