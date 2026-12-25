// Package compact implements /compact and /context: a summary of the
// conversation replaces it before the context limit is reached.
package compact

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/k1lgor/g0lite/internal/agent"
	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/contextfiles"
	"github.com/k1lgor/g0lite/internal/header"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/llm"
	"github.com/k1lgor/g0lite/internal/skills"
	"github.com/k1lgor/g0lite/internal/ui"
)

const (
	DefaultCompact = 150000
	DefaultLimit   = 200000
)

var (
	mu       sync.Mutex
	countedN int
	countedT int64
	imageRE  = regexp.MustCompile(`"data:[^"]*"`)
)

// Limits returns the token limits from config over defaults.
func Limits() map[string]int {
	out := map[string]int{"compact": DefaultCompact, "limit": DefaultLimit}
	res, err := hook.Do("extensions.compact.limits", nil, func(c *hook.Call) error {
		outLocal := map[string]int{"compact": DefaultCompact, "limit": DefaultLimit}
		if cfg, e := config.Load(); e == nil {
			if ctxCfg, ok := cfg["context"].(map[string]any); ok {
				for k, v := range ctxCfg {
					if n, ok := jsonv.AsInt(v); ok {
						if k == "compact" || k == "limit" {
							outLocal[k] = int(n)
						}
					}
				}
			}
		}
		c.SetResult(outLocal)
		return nil
	})
	if err == nil {
		if m, ok := res.(map[string]int); ok {
			return m
		}
	}
	return out
}

// Prompt is the text of prompts/compaction.md from the closest config root.
func Prompt() (string, error) {
	res, err := hook.Do("extensions.compact.prompt", nil, func(c *hook.Call) error {
		p, err := config.Prompt("compaction")
		if err != nil {
			return err
		}
		c.SetResult(p)
		return nil
	})
	if err != nil {
		return "", err
	}
	if s, ok := res.(string); ok {
		return s, nil
	}
	return config.Prompt("compaction")
}

// Estimate estimates the tokens messages take: about four characters per token,
// without the bytes of images.
func Estimate(messages []llm.Message) int {
	plain := llm.Plain(messages)
	data, err := jsonv.Marshal(plain)
	if err != nil {
		return 0
	}
	text := imageRE.ReplaceAllString(string(data), "")
	return len([]rune(text)) / 4
}

// Size returns the tokens in the conversation: the provider count from the last
// reply plus an estimate of what came since.
func Size() int {
	msgs := agent.Messages()
	mu.Lock()
	known, tokens := countedN, countedT
	mu.Unlock()
	if known > len(msgs) {
		known, tokens = 0, 0
	}
	if known < 0 {
		known = 0
	}
	return int(tokens) + Estimate(msgs[known:])
}

// Summary wraps the model's summary in prompts/compaction-summary.md.
func Summary(text string) (string, error) {
	res, err := hook.Do("extensions.compact.summary", []any{text}, func(c *hook.Call) error {
		p, err := config.Prompt("compaction-summary")
		if err != nil {
			return err
		}
		c.SetResult(strings.ReplaceAll(p, "{summary}", text))
		return nil
	})
	if err != nil {
		return "", err
	}
	if s, ok := res.(string); ok {
		return s, nil
	}
	return text, nil
}

// Compact replaces the conversation by a summary the model writes.
func Compact(ctx context.Context, instructions string) error {
	_, err := hook.DoCtx(ctx, "extensions.compact.compact", []any{instructions}, func(c *hook.Call) error {
		return agent.Work(ctx, "compacting", func(ctx context.Context) error {
			return summarize(ctx, instructions)
		})
	})
	return err
}

func summarize(ctx context.Context, instructions string) error {
	was := Size()
	agent.State("Compacting")
	prompt, err := Prompt()
	if err != nil {
		return err
	}
	ask := llm.Message{"role": "user", "content": strings.TrimSpace(prompt + "\n\n" + instructions)}
	msgs := append(agent.Messages(), ask)
	reply, err := llm.Complete(ctx, msgs, func(string) {}, nil)
	if err != nil {
		return err
	}
	agent.Count(llm.Usage)
	var start []llm.Message
	msgsNow := agent.Messages()
	if len(msgsNow) > 0 {
		if role, _ := msgsNow[0]["role"].(string); role == "system" {
			opening, err := agent.Opening()
			if err != nil {
				return err
			}
			start = append(start, opening)
		}
	}
	text, _ := reply["content"].(string)
	sum, err := Summary(text)
	if err != nil {
		return err
	}
	start = append(start, llm.Message{"role": "user", "content": sum})
	if err := agent.Restart(start); err != nil {
		return err
	}
	ui.Write(fmt.Sprintf("Context compacted %s to %s tokens", ui.Number(int64(was)), ui.Number(int64(Size()))), false, "\n", "")
	return nil
}

// Tokens parses "150k" or "150000" as a number of tokens.
func Tokens(text string) (int, error) {
	s := strings.ToLower(strings.TrimSpace(text))
	mult := 1.0
	if strings.HasSuffix(s, "k") {
		mult = 1000
		s = strings.TrimSuffix(s, "k")
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, err
	}
	return int(f * mult), nil
}

// Breakdown estimates tokens by part of the context.
func Breakdown() [][2]any {
	msgs := agent.Messages()
	var sent []llm.Message
	if len(msgs) > 0 {
		if role, _ := msgs[0]["role"].(string); role == "system" {
			sent = msgs[:1]
		}
	}
	systemText := ""
	if len(sent) > 0 {
		systemText, _ = sent[0]["content"].(string)
	} else {
		systemText, _ = agent.SystemPrompt(nil)
	}
	systemTokens := len([]rune(systemText)) / 4
	var parts [][2]any
	for _, file := range contextfiles.Files("") {
		data, _ := os.ReadFile(file)
		parts = append(parts, [2]any{header.Short(file), len([]rune(string(data))) / 4})
	}
	parts = append(parts, [2]any{"Skills", len([]rune(skills.Listing())) / 4})
	sum := 0
	for _, p := range parts {
		sum += p[1].(int)
	}
	rest := systemTokens - sum
	if rest < 0 {
		rest = 0
	}
	parts = append(parts, [2]any{"System prompt", rest})
	convo := 0
	if len(msgs) > len(sent) {
		convo = Estimate(msgs[len(sent):])
	}
	parts = append(parts, [2]any{"Conversation", convo})
	return parts
}

// Report returns the lines /context writes.
func Report() []string {
	now := Limits()
	lines := []string{fmt.Sprintf("%s used · compacts at %s · limit %s", ui.Number(int64(Size())), ui.Number(int64(now["compact"])), ui.Number(int64(now["limit"])))}
	lines = append(lines, "", "Estimated context window breakdown:")
	parts := Breakdown()
	sort.SliceStable(parts, func(i, j int) bool {
		return parts[i][1].(int) > parts[j][1].(int)
	})
	total := 0
	width := 0
	for _, p := range parts {
		total += p[1].(int)
		if l := len([]rune(p[0].(string))); l > width {
			width = l
		}
	}
	if total == 0 {
		total = 1
	}
	for _, p := range parts {
		name := p[0].(string)
		count := p[1].(int)
		pct := int(math.RoundToEven(100 * float64(count) / float64(total)))
		lines = append(lines, fmt.Sprintf("%-*s  %3d%% ~%s", width, name, pct, ui.Number(int64(count))))
	}
	return lines
}

// ReportHook returns the report extended by hooks.
func ReportHook() []string {
	res, err := hook.Do("extensions.compact.report", nil, func(c *hook.Call) error {
		c.SetResult(Report())
		return nil
	})
	if err != nil {
		return Report()
	}
	if rows, ok := res.([]string); ok {
		return rows
	}
	if rows, ok := res.([]any); ok {
		out := make([]string, 0, len(rows))
		for _, r := range rows {
			if s, ok := r.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return Report()
}

func fit(c *hook.Call) {
	text, _ := c.Args[0].(string)
	limit := Limits()["limit"]
	if agent.Len() > 0 && Size()+Estimate([]llm.Message{{"content": text}}) >= limit {
		if err := Compact(c.Ctx, ""); err != nil {
			c.SetError(err)
			return
		}
	}
	if Size()+Estimate([]llm.Message{{"content": text}}) >= limit {
		c.SetError(fmt.Errorf("The message does not fit the context limit of %s tokens. See /context.", ui.Number(int64(limit))))
	}
}

func grown(c *hook.Call) {
	if Size() >= Limits()["compact"] {
		if err := Compact(c.Ctx, ""); err != nil {
			c.SetError(err)
			return
		}
		calls, _ := c.Args[0].(bool)
		if calls {
			if cont, err := config.Prompt("compaction-continue"); err == nil {
				appendResult(c, cont)
			}
		}
	}
}

func appendResult(c *hook.Call, value string) {
	switch v := c.Result.(type) {
	case []string:
		c.SetResult(append(v, value))
	case []any:
		c.SetResult(append(v, value))
	case nil:
		c.SetResult([]string{value})
	default:
		c.SetResult([]any{v, value})
	}
}

func kept(c *hook.Call) {
	msg, _ := c.Args[0].(map[string]any)
	if msg != nil {
		if role, _ := msg["role"].(string); role == "assistant" {
			if tok, ok := jsonv.AsInt(llm.Usage["total_tokens"]); ok && tok != 0 {
				mu.Lock()
				countedN = agent.Len()
				countedT = tok
				mu.Unlock()
			}
		}
	}
	inputbox.Refresh()
}

func forget(c *hook.Call) {
	if c.Err == nil {
		mu.Lock()
		countedN, countedT = 0, 0
		mu.Unlock()
	}
}

// Register installs commands and hooks.
func Register() {
	hook.Before("core.kernel.message", 0, fit)
	hook.After("extensions.agent.more", -1, grown)
	hook.After("extensions.agent.keep", 0, kept)
	hook.After("extensions.agent.restart", 0, forget)
	hook.After("extensions.compact.report", 0, func(c *hook.Call) {
		rows, _ := c.Result.([]string)
		if rows == nil {
			if anyRows, ok := c.Result.([]any); ok {
				for _, r := range anyRows {
					if s, ok := r.(string); ok {
						rows = append(rows, s)
					}
				}
			}
		}
		_ = rows
	})
	command.Register(command.Command{
		Name:        "compact",
		Description: "Summarize the conversation to free context: compact [what to keep]",
		Run: func(args string) (int, error) {
			if agent.Len() == 0 {
				ui.Write("Nothing to compact", false, "\n", "")
				return 0, nil
			}
			if err := Compact(context.Background(), args); err != nil {
				return 1, err
			}
			return 0, nil
		},
	})
	command.Register(command.Command{
		Name:        "context",
		Description: "Show the context in use, or set its limits: context [<compact at> <limit>]",
		Run: func(args string) (int, error) {
			if strings.TrimSpace(args) != "" {
				fields := strings.Fields(args)
				bad := false
				var compactAt, limit int
				if len(fields) == 2 {
					var e1, e2 error
					compactAt, e1 = Tokens(fields[0])
					limit, e2 = Tokens(fields[1])
					bad = e1 != nil || e2 != nil
				} else {
					bad = true
				}
				if bad || !(compactAt > 0 && compactAt < limit) {
					return 1, fmt.Errorf("Give two token counts, the smaller first: context 150k 200k")
				}
				if err := config.Save(map[string]any{"context": map[string]any{"compact": compactAt, "limit": limit}}, true); err != nil {
					return 1, err
				}
			}
			cmd := strings.TrimSpace("/context " + args)
			agent.Note(cmd, strings.Join(ReportHook(), "\n"))
			return 0, nil
		},
	})
}

// FormatConversation is a small helper for transcript tests / debugging.
func FormatConversation() string {
	b, _ := json.Marshal(agent.Messages())
	return string(b)
}

var _ = filepath.Separator
