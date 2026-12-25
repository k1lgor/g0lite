// Package agent owns the conversation: system prompt sections, the turn loop,
// tool calls, attachments, compaction hooks and persistence through chat.
package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/kernel"
	"github.com/k1lgor/g0lite/internal/llm"
	"github.com/k1lgor/g0lite/internal/termtext"
	"github.com/k1lgor/g0lite/internal/tool"
	"github.com/k1lgor/g0lite/internal/ui"
)

const (
	Reloaded = "g0lite was reloaded: extensions, skills, context files and settings are read again"
	Changed  = "The <{name}> section of your system prompt changed. This replaces the earlier one:"
	Gone     = "The <{name}> section of your system prompt no longer applies."
	Cuts     = 3
)

// IsLocal reports whether what runs now was asked for in the session itself.
// App/session wires this; without it, notes are treated as coming from outside.
var IsLocal func() bool

var (
	mu          sync.Mutex
	messages    []llm.Message
	attachments []map[string]any
	workDepth   int
	workingDone = closedChan()
)

func closedChan() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}

// sectionOrder keeps the system prompt deterministic and close to g0lite's
// hook registration order; unknown sections follow alphabetically.
var sectionOrder = []string{"context", "skills", "date", "image", "cwd"}

// Section wraps a named part of the system prompt.
func Section(name, text string) string {
	return "\n\n<" + name + ">\n" + text + "\n</" + name + ">"
}

func sectionMap(v any) map[string]string {
	out := map[string]string{}
	switch m := v.(type) {
	case map[string]string:
		for k, val := range m {
			out[k] = val
		}
	case map[string]any:
		for k, val := range m {
			if s, ok := val.(string); ok {
				out[k] = s
			}
		}
	}
	return out
}

// Sections returns the system prompt parts that depend on where and how g0lite runs.
func Sections() (map[string]string, error) {
	res, err := hook.Do("extensions.agent.sections", nil, func(c *hook.Call) error {
		c.SetResult(map[string]string{})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return sectionMap(res), nil
}

func orderedSectionNames(parts map[string]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, name := range sectionOrder {
		if _, ok := parts[name]; ok {
			out = append(out, name)
			seen[name] = true
		}
	}
	var rest []string
	for name := range parts {
		if !seen[name] {
			rest = append(rest, name)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// SystemPrompt is prompts/system.md followed by the sections.
func SystemPrompt(parts map[string]string) (string, error) {
	if parts == nil {
		var err error
		parts, err = Sections()
		if err != nil {
			return "", err
		}
	}
	base, err := config.Prompt("system")
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(base)
	for _, name := range orderedSectionNames(parts) {
		b.WriteString(Section(name, parts[name]))
	}
	return b.String(), nil
}

func sectionSums(parts map[string]string) map[string]any {
	sums := map[string]any{}
	for name, text := range parts {
		sum := sha256.Sum256([]byte(text))
		sums[name] = hex.EncodeToString(sum[:])[:16]
	}
	return sums
}

// Told notes in the chat what the model knows of the sections.
func Told(parts map[string]string) {
	if len(chat.Meta()) == 0 {
		return
	}
	sums := sectionSums(parts)
	var known any = map[string]any{}
	if m := chat.Meta(); m != nil {
		known = m["sections"]
	}
	if known == nil {
		known = map[string]any{}
	}
	if jsonv.String(sums) != jsonv.String(known) {
		chat.Update("sections", sums)
	}
}

// Opening is the system message that starts a conversation, as things are now.
func Opening() (llm.Message, error) {
	res, err := hook.Do("extensions.agent.opening", nil, func(c *hook.Call) error {
		parts, err := Sections()
		if err != nil {
			return err
		}
		prompt, err := SystemPrompt(parts)
		if err != nil {
			return err
		}
		Told(parts)
		c.SetResult(llm.Message{"role": "system", "content": prompt})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if m, ok := res.(llm.Message); ok {
		return m, nil
	}
	if m, ok := res.(map[string]any); ok {
		return llm.Message(m), nil
	}
	return nil, errors.New("opening hook returned no message")
}

// Renew attaches the sections that differ from what the model was told.
func Renew() error {
	if len(chat.Meta()) == 0 {
		return nil
	}
	parts, err := Sections()
	if err != nil {
		return err
	}
	knownRaw := chat.Meta()["sections"]
	known := map[string]any{}
	if m, ok := knownRaw.(map[string]any); ok {
		known = m
	}
	// Remember the old sums before Told overwrites them.
	Told(parts)
	now := sectionSums(parts)
	names := orderedSectionNames(parts)
	for name := range known {
		if _, ok := parts[name]; !ok {
			names = append(names, name)
		}
	}
	for _, name := range names {
		old := known[name]
		cur, inParts := now[name]
		if !inParts {
			if old != nil {
				if err := Attach(map[string]any{"type": "text", "text": strings.ReplaceAll(Gone, "{name}", name)}); err != nil {
					return err
				}
			}
			continue
		}
		if jsonv.String(old) != jsonv.String(cur) {
			text := strings.ReplaceAll(Changed, "{name}", name) + Section(name, parts[name])
			if err := Attach(map[string]any{"type": "text", "text": text}); err != nil {
				return err
			}
		}
	}
	return nil
}

// Messages returns a copy of the current conversation slice.
func Messages() []llm.Message {
	mu.Lock()
	defer mu.Unlock()
	return append([]llm.Message{}, messages...)
}

// Len returns the number of messages in the conversation.
func Len() int {
	mu.Lock()
	defer mu.Unlock()
	return len(messages)
}

// Keep adds a finished message to the conversation and its file when saved.
func Keep(message llm.Message) error {
	_, err := hook.Do("extensions.agent.keep", []any{message}, func(c *hook.Call) error {
		mu.Lock()
		messages = append(messages, message)
		mu.Unlock()
		if chat.Saved() {
			if err := chat.AppendMessage(message); err != nil {
				return err
			}
		}
		return nil
	})
	return err
}

// Restart begins the conversation again from start, archiving the old file.
func Restart(start []llm.Message) error {
	_, err := hook.Do("extensions.agent.restart", []any{start}, func(c *hook.Call) error {
		if chat.Saved() {
			file := chat.MessagesFile()
			if file != "" {
				if _, err := os.Stat(file); err == nil {
					number := 1
					for {
						arch := filepath.Join(filepath.Dir(file), fmt.Sprintf("messages.%d.jsonl", number))
						if _, err := os.Stat(arch); err != nil {
							data, rerr := os.ReadFile(file)
							if rerr != nil {
								return rerr
							}
							if werr := config.Write(arch, string(data)); werr != nil {
								return werr
							}
							break
						}
						number++
					}
				}
				var b strings.Builder
				for _, m := range start {
					b.WriteString(chat.Line(m))
				}
				if err := config.Write(file, b.String()); err != nil {
					return err
				}
			}
		}
		mu.Lock()
		messages = append([]llm.Message{}, start...)
		mu.Unlock()
		return nil
	})
	return err
}

// Content returns what the model gets for an input (text or content parts).
func Content(text string) (any, error) {
	res, err := hook.Do("extensions.agent.content", []any{text}, func(c *hook.Call) error {
		c.SetResult(text)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// Attach hands the model a content part that waits for the next message.
func Attach(part map[string]any) error {
	_, err := hook.Do("extensions.agent.attach", []any{part}, func(c *hook.Call) error {
		mu.Lock()
		attachments = append(attachments, part)
		mu.Unlock()
		return nil
	})
	return err
}

func contentParts(v any) []map[string]any {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		if x == "" {
			return nil
		}
		return []map[string]any{{"type": "text", "text": x}}
	case []map[string]any:
		return x
	case []any:
		out := make([]map[string]any, 0, len(x))
		for _, it := range x {
			if m, ok := it.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	case map[string]any:
		return []map[string]any{x}
	}
	return nil
}

// Take returns content with what is attached behind it; nothing stays attached.
func Take(content any) any {
	mu.Lock()
	defer mu.Unlock()
	if len(attachments) == 0 {
		if s, ok := content.(string); ok {
			return s
		}
		if content == nil {
			return []map[string]any{}
		}
		return content
	}
	parts := contentParts(content)
	if parts == nil {
		parts = []map[string]any{}
	}
	waiting := make([]map[string]any, len(attachments))
	copy(waiting, attachments)
	attachments = nil
	out := make([]map[string]any, 0, len(parts)+len(waiting))
	out = append(out, parts...)
	out = append(out, waiting...)
	return out
}

// PendingAttachments reports how many parts wait to join the conversation.
func PendingAttachments() int {
	mu.Lock()
	defer mu.Unlock()
	return len(attachments)
}

// Note tells the conversation about a user command and what came of it.
func Note(command, result string) {
	local := IsLocal != nil && IsLocal()
	if local {
		inputbox.Echo(command)
		chat.Record("in", command)
		text := strings.TrimSpace("The user ran `" + command + "`:\n" + termtext.Strip(result))
		_ = Attach(map[string]any{"type": "text", "text": text})
	}
	if result != "" {
		ui.Write(result, false, "\n", "")
	}
}

// More returns messages that join the turn behind a step.
func More(calls bool) ([]string, error) {
	res, err := hook.Do("extensions.agent.more", []any{calls}, func(c *hook.Call) error {
		c.SetResult([]string{})
		return nil
	})
	if err != nil {
		return nil, err
	}
	switch v := res.(type) {
	case []string:
		return v, nil
	case []any:
		out := make([]string, 0, len(v))
		for _, it := range v {
			if s, ok := it.(string); ok {
				out = append(out, s)
			}
		}
		return out, nil
	}
	return nil, nil
}

// State reports what the model does now.
func State(text string) {
	_, _ = hook.Do("extensions.agent.state", []any{text}, func(c *hook.Call) error { return nil })
}

// Stream reports a piece of a reply arrived.
func Stream(text string) {
	_, _ = hook.Do("extensions.agent.stream", []any{text}, func(c *hook.Call) error { return nil })
}

// Say reports a reply is over.
func Say(text string) {
	_, _ = hook.Do("extensions.agent.say", []any{text}, func(c *hook.Call) error { return nil })
}

// Count reports a request was answered with token usage.
func Count(usage map[string]any) {
	_, _ = hook.Do("extensions.agent.count", []any{usage}, func(c *hook.Call) error { return nil })
}

// Turn answers a message: model, tools, again until no tool call.
func Turn(ctx context.Context, text string) error {
	_, err := hook.DoCtx(ctx, "extensions.agent.turn", []any{text}, func(c *hook.Call) error {
		if Len() == 0 {
			msg, err := Opening()
			if err != nil {
				return err
			}
			if err := Keep(msg); err != nil {
				return err
			}
		} else {
			if err := Renew(); err != nil {
				return err
			}
		}
		if text != "" || PendingAttachments() > 0 {
			var content any
			if text != "" {
				val, err := Content(text)
				if err != nil {
					return err
				}
				content = val
			} else {
				content = []map[string]any{}
			}
			content = Take(content)
			if err := Keep(llm.Message{"role": "user", "content": content}); err != nil {
				return err
			}
		}
		return Work(ctx, "turn", Respond)
	})
	return err
}

// Work marks a turn or compaction as the model working; hooks surround it.
func Work(ctx context.Context, name string, job func(context.Context) error) error {
	_, err := hook.DoCtx(ctx, "extensions.agent.work", []any{name}, func(c *hook.Call) error {
		mu.Lock()
		if workDepth == 0 {
			workingDone = make(chan struct{})
		}
		workDepth++
		mu.Unlock()
		defer func() {
			mu.Lock()
			workDepth--
			if workDepth == 0 {
				close(workingDone)
			}
			mu.Unlock()
		}()
		return job(ctx)
	})
	return err
}

// Working reports whether a turn or standalone compaction is running.
func Working() bool {
	mu.Lock()
	defer mu.Unlock()
	return workDepth > 0
}

// Ready waits for any turn or standalone compaction to finish.
func Ready(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		if kernel.Busy() {
			done := kernel.TurnDone()
			if done != nil {
				select {
				case <-done:
					continue
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
		mu.Lock()
		if workDepth > 0 {
			ch := workingDone
			mu.Unlock()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		mu.Unlock()
		return nil
	}
}

// Idle rejects competing changes to the conversation or provider.
func Idle() error {
	if kernel.Busy() {
		return errors.New("A message is being answered. Press Esc to interrupt it first.")
	}
	if Working() {
		return errors.New("The agent is working on the conversation")
	}
	return nil
}

func toolCallsOf(msg llm.Message) []map[string]any {
	switch v := msg["tool_calls"].(type) {
	case []map[string]any:
		return v
	case []any:
		out := make([]map[string]any, 0, len(v))
		for _, it := range v {
			if m, ok := it.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

func callID(call map[string]any) string {
	if s, ok := call["id"].(string); ok {
		return s
	}
	return ""
}

// Respond asks the model, runs its tools and asks again until it answers without a tool call.
func Respond(ctx context.Context) error {
	cuts := 0
	for {
		State("Thinking")
		var said []string
		answer, err := llm.Complete(ctx, Messages(), func(text string) {
			said = append(said, text)
			Stream(text)
		}, tool.Schemas())
		if err != nil {
			interrupted := ctx.Err() != nil
			if len(said) > 0 && llm.IsUnavailable(err) && !interrupted && cuts+1 <= Cuts {
				cuts++
				Say(strings.Join(said, ""))
				llm.Waiting(err)
				continue
			}
			if len(said) > 0 {
				_ = Keep(llm.Message{"role": "assistant", "content": strings.Join(said, "")})
			}
			return err
		}
		cuts = 0
		Count(llm.Usage)
		if err := Keep(answer); err != nil {
			return err
		}
		if content, ok := answer["content"].(string); ok && content != "" {
			Say(content)
		}
		State("")
		calls := toolCallsOf(answer)
		tool.Group(len(calls))
		results := make([]string, len(calls))
		var wg sync.WaitGroup
		for i, call := range calls {
			wg.Add(1)
			go func(i int, call map[string]any) {
				defer wg.Done()
				defer func() {
					if r := recover(); r != nil {
						results[i] = fmt.Sprintf("Error: %v", r)
					}
				}()
				results[i] = tool.Run(ctx, call)
			}(i, call)
		}
		wg.Wait()
		for i, call := range calls {
			kept := results[i]
			if kept == "" {
				kept = tool.INTERRUPTED
			}
			if err := Keep(llm.Message{"role": "tool", "tool_call_id": callID(call), "content": kept}); err != nil {
				return err
			}
		}
		if PendingAttachments() > 0 {
			if err := Keep(llm.Message{"role": "user", "content": Take([]map[string]any{})}); err != nil {
				return err
			}
		}
		joined, err := More(len(calls) > 0)
		if err != nil {
			return err
		}
		for _, text := range joined {
			val, err := Content(text)
			if err != nil {
				return err
			}
			if err := Keep(llm.Message{"role": "user", "content": val}); err != nil {
				return err
			}
		}
		if len(calls) == 0 && len(joined) == 0 {
			break
		}
	}
	return nil
}

// GoOn asks the model again without a message.
func GoOn(ctx context.Context, args string) error {
	_, err := hook.DoCtx(ctx, "extensions.agent.go_on", []any{args}, func(c *hook.Call) error {
		if err := Idle(); err != nil {
			return err
		}
		if Len() == 0 {
			return errors.New("There is no conversation to go on with")
		}
		if args == "" {
			Note("/continue", "")
		}
		return kernel.AnswerWait(ctx, "", false)
	})
	return err
}

// Reset clears conversation state (for tests).
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	messages = nil
	attachments = nil
	if workDepth == 0 {
		workingDone = closedChan()
	}
}

func readMessagesHook(c *hook.Call) {
	if c.Err != nil {
		return
	}
	if len(c.Args) < 2 {
		return
	}
	id, _ := c.Args[0].(string)
	check, _ := c.Args[1].(bool)
	file := filepath.Join(chat.Folder(id), "messages.jsonl")
	if st, err := os.Stat(file); err != nil || st.IsDir() {
		return
	}
	rows, err := chat.Lines(file)
	if err != nil {
		c.SetError(err)
		return
	}
	loaded := make([]llm.Message, 0, len(rows))
	for _, row := range rows {
		msg, ok := row.(map[string]any)
		if !ok {
			c.SetError(fmt.Errorf("Invalid messages for chat %s", id))
			return
		}
		role, ok := msg["role"].(string)
		if !ok {
			c.SetError(fmt.Errorf("Invalid messages for chat %s", id))
			return
		}
		if _, has := msg["content"]; !has {
			c.SetError(fmt.Errorf("Invalid messages for chat %s", id))
			return
		}
		_ = role
		loaded = append(loaded, llm.Message(msg))
	}
	if !check {
		mu.Lock()
		messages = loaded
		mu.Unlock()
	}
}

// Register installs the agent's hooks, command and chat load handler.
func Register() {
	hook.After("core.kernel.message", 0, func(c *hook.Call) {
		text, _ := c.Args[0].(string)
		if err := Turn(c.Ctx, text); err != nil {
			c.SetError(err)
		}
	})
	hook.Before("core.kernel.answer", 0, func(c *hook.Call) {
		if err := Ready(c.Ctx); err != nil {
			c.SetError(err)
		}
	})
	hook.Before("extensions.chat.change", -1, func(c *hook.Call) {
		if err := Idle(); err != nil {
			c.SetError(err)
		}
	})
	hook.After("extensions.chat.load", 0, readMessagesHook)
	command.Register(command.Command{
		Name:        "continue",
		Description: "Go on with the conversation where it stopped",
		Run: func(args string) (int, error) {
			if err := GoOn(context.Background(), args); err != nil {
				return 1, err
			}
			return 0, nil
		},
	})
}
