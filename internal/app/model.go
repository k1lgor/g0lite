package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/k1lgor/g0lite/internal/agent"
	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/llm"
	"github.com/k1lgor/g0lite/internal/ui"
)

var providerLabels = map[string]string{"url": "API URL", "key": "API key"}
var places = map[string]int{"first": -1, "last": 1}

const typedModelDescription = "Not listed, use as typed"

func fieldValue(p *llm.Provider, field string) string {
	switch field {
	case "url":
		return p.URL
	case "key":
		return p.Key
	case "title":
		return p.Title
	case "description":
		return p.Description
	case "api":
		return p.API
	}
	if p.Extras != nil {
		if v, ok := p.Extras[field].(string); ok {
			return v
		}
	}
	return ""
}

func providerChoiceBox(label string, choices []inputbox.Choice, current string, groups map[string]int) *inputbox.Box {
	// sort alphabetically case-insensitive, group by placement
	for i := 1; i < len(choices); i++ {
		for j := i; j > 0; j-- {
			a, b := choices[j-1], choices[j]
			ga, gb := groups[a.Text], groups[b.Text]
			swap := false
			if gb < ga {
				swap = true
			} else if gb == ga && strings.ToLower(b.Text) < strings.ToLower(a.Text) {
				swap = true
			}
			if !swap {
				break
			}
			choices[j-1], choices[j] = choices[j], choices[j-1]
		}
	}
	var pick *int
	for i, ch := range choices {
		if ch.Text == current {
			idx := i
			pick = &idx
			break
		}
	}
	return &inputbox.Box{Label: label, Choices: choices, Pick: pick}
}

func enterProviderField(ctx context.Context, p *llm.Provider, field string) (bool, error) {
	value := fieldValue(p, field)
	labelName := providerLabels[field]
	if labelName == "" {
		labelName = field
	}
	label := fmt.Sprintf("%s for %s", labelName, p.Title)
	if !strings.HasPrefix(value, "$") {
		box := &inputbox.Box{Text: value, Label: label, Cursor: utf8.RuneCountInString(value)}
		answer, ok, err := inputbox.Run(ctx, box)
		if err != nil {
			return false, err
		}
		if ok {
			if err := config.Save(map[string]any{"providers": map[string]any{p.Name: map[string]any{field: strings.TrimSpace(answer)}}}, true); err != nil {
				return false, err
			}
		}
		return ok, nil
	}
	variable := value[1:]
	answer := "change"
	if os.Getenv(variable) != "" {
		chosen, ok, err := inputbox.Run(ctx, providerChoiceBox(variable+" is set", []inputbox.Choice{
			{Text: "use", Description: "Keep the value that is set"},
			{Text: "change", Description: "Enter another value"},
		}, "", nil))
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
		answer = chosen
	}
	if answer == "change" {
		chosen, ok, err := inputbox.Run(ctx, &inputbox.Box{Label: label, Secret: true})
		if err != nil {
			return false, err
		}
		if ok {
			if err := config.SetEnv(variable, strings.TrimSpace(chosen)); err != nil {
				return false, err
			}
		}
		return ok, nil
	}
	return true, nil
}

// chooseProviderWithHook asks for a provider and lets extension hooks (codex
// sign-in) run on the result.
func chooseProviderWithHook(ctx context.Context) (string, error) {
	name, err := chooseProvider(ctx)
	if err != nil || name == "" {
		return name, err
	}
	res, err := hook.Do("extensions.model.choose_provider", nil, func(c *hook.Call) error {
		c.SetResult(name)
		return nil
	})
	if err != nil {
		return "", err
	}
	if res == nil {
		return "", nil
	}
	if s, ok := res.(string); ok {
		return s, nil
	}
	return name, nil
}

func chooseProvider(ctx context.Context) (string, error) {
	known, err := llm.Providers()
	if err != nil {
		return "", err
	}
	byTitle := map[string]string{}
	choices := make([]inputbox.Choice, 0, len(known))
	groups := map[string]int{}
	for _, p := range known {
		title := p.Title
		if title == "" {
			title = p.Name
		}
		byTitle[title] = p.Name
		desc := p.Description
		if desc == "" {
			desc = p.URL
		}
		choices = append(choices, inputbox.Choice{Text: title, Description: desc})
		groups[title] = places[p.Placement]
	}
	settings, _ := config.Load()
	currentName, _ := settings["provider"].(string)
	currentTitle := ""
	if cur, ok := known[currentName]; ok {
		currentTitle = cur.Title
		if currentTitle == "" {
			currentTitle = cur.Name
		}
	}
	title, ok, err := inputbox.Run(ctx, providerChoiceBox("Provider", choices, currentTitle, groups))
	if err != nil {
		return "", err
	}
	if !ok || title == "" {
		return "", nil
	}
	p := known[byTitle[title]]
	fields := append([]string{}, p.Ask...)
	if strings.HasPrefix(p.Key, "$") {
		fields = append(fields, "key")
	}
	for _, field := range fields {
		ok, err := enterProviderField(ctx, p, field)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", nil
		}
	}
	return p.Name, nil
}

func chooseModel(ctx context.Context, p *llm.Provider) (string, error) {
	fetchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ids, err := llm.Models(fetchCtx, p)
	choices := make([]inputbox.Choice, 0, len(ids))
	note := "No models"
	if err != nil {
		note = "Error: " + err.Error()
	} else {
		for _, id := range ids {
			choices = append(choices, inputbox.Choice{Text: id})
		}
	}
	settings, _ := config.Load()
	current, _ := settings["model"].(string)
	box := providerChoiceBox("Model from "+p.Title, choices, current, nil)
	if err != nil || len(choices) == 0 {
		box.Choices = []inputbox.Choice{}
		box.Pick = nil
	}
	box.Note = note
	if box.Extras == nil {
		box.Extras = map[string]any{}
	}
	box.Extras["model.typed"] = true
	chosen, ok, err := inputbox.Run(ctx, box)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", nil
	}
	return chosen, nil
}

var paramSplitRE = regexp.MustCompile(`\s+[^\s=]+=`)

func splitPairs(args string) []string {
	s := strings.TrimSpace(args)
	if s == "" {
		return nil
	}
	var out []string
	start := 0
	for _, loc := range paramSplitRE.FindAllStringIndex(s, -1) {
		if loc[0] <= start {
			continue
		}
		out = append(out, strings.TrimSpace(s[start:loc[0]]))
		start = loc[0]
	}
	out = append(out, strings.TrimSpace(s[start:]))
	return out
}

func paramKeys(path string) ([]string, error) {
	if !strings.HasPrefix(path, "providers/") {
		p, model, err := llm.Current()
		if err != nil {
			return nil, err
		}
		keys := []string{"providers", p.Name, "models", model, "body"}
		return append(keys, strings.Split(path, "/")...), nil
	}
	head, rest, found := strings.Cut(path, "/body/")
	afterPrefix := strings.TrimPrefix(head, "providers/")
	name, model, _ := strings.Cut(afterPrefix, "/models/")
	if !found || name == "" || rest == "" {
		return nil, errors.New("A full path is providers/<name>/body/<parameter> or providers/<name>/models/<id>/body/<parameter>")
	}
	keys := []string{"providers", name}
	if model != "" {
		keys = append(keys, "models", model)
	}
	keys = append(keys, "body")
	return append(keys, strings.Split(rest, "/")...), nil
}

func wrapKeys(keys []string, value any) map[string]any {
	var out any = value
	for i := len(keys) - 1; i >= 0; i-- {
		out = map[string]any{keys[i]: out}
	}
	return out.(map[string]any)
}

func paramsCommand(args string) (int, error) {
	args = strings.TrimSpace(args)
	for _, pair := range splitPairs(args) {
		path, value, ok := strings.Cut(pair, "=")
		if !ok || path == "" {
			return 1, errors.New("A parameter is set as <path>=<value>, such as temperature=0.7")
		}
		var val any
		if strings.TrimSpace(value) == "" {
			val = nil
		} else {
			var parsed any
			if err := jsonv.Decode([]byte(value), &parsed); err == nil {
				val = parsed
			} else {
				val = value
			}
		}
		keys, err := paramKeys(path)
		if err != nil {
			return 1, err
		}
		if err := config.Save(wrapKeys(keys, val), true); err != nil {
			return 1, err
		}
	}
	p, _, err := llm.Current()
	if err != nil {
		return 1, err
	}
	data, _ := jsonv.Indent(p.Body)
	result := strings.TrimRight(string(data), "\n")
	if args != "" {
		agent.Note("/params "+args, result)
	} else {
		ui.Write(result, false, "\n", "")
	}
	return 0, nil
}

var reasoningLevels = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
var reasoningDefault = "default"

func reasoningKnown() (string, []string, error) {
	settings, _ := config.Load()
	field := "reasoning_effort"
	levels := append([]string{}, reasoningLevels...)
	p, _, err := llm.Current()
	if err != nil {
		return "", nil, err
	}
	if pm, ok := settings["providers"].(map[string]any); ok {
		if prov, ok := pm[p.Name].(map[string]any); ok {
			if r, ok := prov["reasoning"].(map[string]any); ok {
				if f, ok := r["field"].(string); ok && f != "" {
					field = f
				}
				if lv, ok := r["levels"].([]any); ok {
					var parsed []string
					for _, item := range lv {
						if s, ok := item.(string); ok {
							parsed = append(parsed, s)
						}
					}
					if len(parsed) > 0 {
						levels = parsed
					}
				}
			}
		}
	}
	return field, levels, nil
}

func reasoningLevel() string {
	field, _, err := reasoningKnown()
	if err != nil {
		return reasoningDefault
	}
	p, _, err := llm.Current()
	if err != nil {
		return reasoningDefault
	}
	var cur any = p.Body
	for _, key := range strings.Split(field, "/") {
		m, ok := cur.(map[string]any)
		if !ok {
			cur = nil
			break
		}
		cur = m[key]
	}
	if s, ok := cur.(string); ok && s != "" {
		return s
	}
	return reasoningDefault
}

func reasoningCommand(args string) (int, error) {
	field, levels, err := reasoningKnown()
	if err != nil {
		return 1, err
	}
	args = strings.TrimSpace(args)
	if args == "" && !inputbox.Asking() {
		ui.Write(reasoningLevel(), false, "\n", "")
		return 0, nil
	}
	choices := []inputbox.Choice{{Text: reasoningDefault, Description: "As much as the model thinks by itself"}}
	for _, lv := range levels {
		choices = append(choices, inputbox.Choice{Text: lv})
	}
	pickIdx := 0
	cur := reasoningLevel()
	for i, lv := range append([]string{reasoningDefault}, levels...) {
		if lv == cur {
			pickIdx = i
			break
		}
	}
	chosen := args
	if chosen == "" {
		box := &inputbox.Box{Label: "Reasoning, and /reasoning <level> for a level that is not listed", Choices: choices, Pick: &pickIdx}
		var ok bool
		var err error
		chosen, ok, err = inputbox.Run(context.Background(), box)
		if err != nil {
			return 1, err
		}
		if !ok || chosen == "" {
			return 0, nil
		}
	}
	var value any = chosen
	if chosen == reasoningDefault {
		value = nil
	}
	keys, err := paramKeys(field)
	if err != nil {
		return 1, err
	}
	if err := config.Save(wrapKeys(keys, value), true); err != nil {
		return 1, err
	}
	agent.Note("/reasoning "+chosen, "Reasoning changed to "+chosen)
	return 0, nil
}

func registerModelCommands() {
	hook.After("extensions.input.completions", 0, func(c *hook.Call) {
		box, _ := c.Args[0].(*inputbox.Box)
		if box == nil || box.Extras == nil {
			return
		}
		typed, _ := box.Extras["model.typed"].(bool)
		if !typed {
			return
		}
		id := strings.TrimSpace(box.TextValue())
		if id == "" {
			return
		}
		choices, _ := c.Result.([]inputbox.Choice)
		if choices == nil {
			if raw, ok := c.Result.([]any); ok {
				for _, it := range raw {
					if ch, ok := it.(inputbox.Choice); ok {
						choices = append(choices, ch)
					}
				}
			}
		}
		for _, ch := range choices {
			if ch.Text == id {
				return
			}
		}
		choices = append(choices, inputbox.Choice{Text: id, Description: typedModelDescription})
		c.SetResult(choices)
	})

	command.Register(command.Command{
		Name:        "provider",
		Description: "Choose the provider: provider, or provider <name>",
		Run: func(args string) (int, error) {
			args = strings.TrimSpace(args)
			if args == "" && !inputbox.Asking() {
				settings, _ := config.Load()
				if v, ok := settings["provider"].(string); ok && v != "" {
					ui.Write(v, false, "\n", "")
				} else {
					ui.Write("No provider is set", false, "\n", "")
				}
				return 0, nil
			}
			if err := agent.Idle(); err != nil {
				return 1, err
			}
			name := args
			if name == "" {
				var err error
				name, err = chooseProviderWithHook(context.Background())
				if err != nil {
					return 1, err
				}
			}
			if name == "" {
				return 0, nil
			}
			known, err := llm.Providers()
			if err != nil {
				return 1, err
			}
			p, ok := known[name]
			if !ok {
				return 1, fmt.Errorf("Unknown provider: %s", name)
			}
			settings, _ := config.Load()
			prev, _ := settings["provider"].(string)
			if name != prev {
				if err := config.Save(map[string]any{"provider": name, "model": ""}, true); err != nil {
					return 1, err
				}
			}
			if err := config.Save(map[string]any{"providers": map[string]any{name: map[string]any{"key": p.Key}}}, true); err != nil {
				return 1, err
			}
			agent.Note("/provider "+name, "Provider changed to "+name)
			if inputbox.Asking() {
				return modelCommand("")
			}
			return 0, nil
		},
	})
	command.Register(command.Command{
		Name:        "model",
		Description: "Choose the model: model, or model <id>",
		Run:         modelCommand,
	})
	command.Register(command.Command{
		Name:        "params",
		Description: "Parameters sent with every request: params, or params <path>=<value> ...",
		Run:         paramsCommand,
	})
	command.Register(command.Command{
		Name:        "reasoning",
		Description: "How much the model thinks: reasoning, or reasoning <level>",
		Aliases:     []string{"thinking", "effort"},
		Options: map[string]string{
			"default": "As much as the model thinks by itself",
			"none":    "", "minimal": "", "low": "", "medium": "", "high": "", "xhigh": "", "max": "",
		},
		Run: reasoningCommand,
	})
}

func modelCommand(args string) (int, error) {
	args = strings.TrimSpace(args)
	if args == "" && !inputbox.Asking() {
		settings, _ := config.Load()
		if v, ok := settings["model"].(string); ok && v != "" {
			ui.Write(v, false, "\n", "")
		} else {
			ui.Write("No model is set", false, "\n", "")
		}
		return 0, nil
	}
	known, err := llm.Providers()
	if err != nil {
		return 1, err
	}
	settings, _ := config.Load()
	providerName, _ := settings["provider"].(string)
	current := known[providerName]
	if current == nil {
		if args == "" && inputbox.Asking() {
			name, err := chooseProviderWithHook(context.Background())
			if err != nil {
				return 1, err
			}
			if name == "" {
				return 0, nil
			}
			// provider command saves and then chooses the model
			return modelAfterProvider(name)
		}
		return 1, errors.New("No provider is set. Choose one with: provider <name>")
	}
	id := args
	if id == "" {
		id, err = chooseModel(context.Background(), current)
		if err != nil {
			return 1, err
		}
	}
	if id == "" {
		return 0, nil
	}
	if err := config.Save(map[string]any{"model": id}, true); err != nil {
		return 1, err
	}
	agent.Note("/model "+id, "Model changed to "+id)
	return 0, nil
}

func modelAfterProvider(name string) (int, error) {
	known, err := llm.Providers()
	if err != nil {
		return 1, err
	}
	p := known[name]
	if p == nil {
		return 1, fmt.Errorf("Unknown provider: %s", name)
	}
	if err := config.Save(map[string]any{"provider": name, "model": ""}, true); err != nil {
		return 1, err
	}
	if err := config.Save(map[string]any{"providers": map[string]any{name: map[string]any{"key": p.Key}}}, true); err != nil {
		return 1, err
	}
	agent.Note("/provider "+name, "Provider changed to "+name)
	return modelCommand("")
}
