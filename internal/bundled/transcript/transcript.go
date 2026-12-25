// Package transcript ports the bundled g0lite transcript plugin:
// `/transcript` shows the whole conversation as text, with the tool calls and
// what they returned.
//
// Hooks and command:
//
//	transcript                      command; show the whole conversation
//	extensions.input.show           before; hold output while a transcript is open
//	extensions.input.echo           before; hold echoes while a transcript is open
//	extensions.progress.rows        after; no live rows while a transcript is open
//	extensions.agent.keep           before at order -1; stamp the message's time
//	extensions.agent.restart        before; stamp the starting messages' times
//	extensions.agent.keep           after; add the message to an open transcript
//	extensions.input.resized        after; replay an open transcript
//
// plugin text hook:
//
//	plugins.g0lite.transcript.extensions.transcript.text  Result: string
package transcript

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k1lgor/g0lite/internal/agent"
	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/markdown"
	"github.com/k1lgor/g0lite/internal/ui"
)

const textTarget = "plugins.g0lite.transcript.extensions.transcript.text"

var (
	mu         sync.Mutex
	registered bool
	viewing    atomic.Bool // a transcript is on screen: until it is left, only the conversation is written there
)

// Reset clears viewing and registered state (for tests).
func Reset() {
	viewing.Store(false)
	mu.Lock()
	registered = false
	mu.Unlock()
}

// control writes control characters as text, all but tab and line break:
// Ctrl+C as ^C, those beyond ASCII as \x9b, like g0lite's tools.CONTROL.
func control(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if r == '\t' || r == '\n' {
			b.WriteRune(r)
			continue
		}
		if r >= 0 && r < 32 {
			b.WriteByte('^')
			b.WriteRune(r ^ 64)
			continue
		}
		if r == 127 {
			b.WriteString("^?")
			continue
		}
		if r >= 128 && r <= 159 {
			fmt.Fprintf(&b, "\\x%x", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Part is a heading in plain words, so the text still reads when copied, with
// stamp behind it, and the body under it in the same color.
func Part(title, body, color, stamp string) string {
	lines := strings.Split(strings.Trim(control(body), "\n"), "\n")
	heading := ui.Paint(control(title), color, true)
	if stamp != "" {
		heading += " " + ui.Paint(stamp, "muted", false)
	}
	out := make([]string, 0, len(lines)+1)
	out = append(out, heading)
	for _, line := range lines {
		out = append(out, markdown.Each(line, color, false))
	}
	return strings.Join(out, "\n")
}

func stampOf(extras map[string]any) string {
	if extras == nil {
		return ""
	}
	kept, ok := jsonv.AsFloat(extras["transcript.time"])
	if !ok || kept == 0 {
		return ""
	}
	sec := math.Floor(kept)
	nsec := int64((kept - sec) * 1e9)
	return time.Unix(int64(sec), nsec).Local().Format("2006-01-02 15:04:05")
}

func pieceText(piece map[string]any) string {
	if text, ok := piece["text"].(string); ok && text != "" {
		return text
	}
	kind := piece["type"]
	if kind == nil {
		return "[None]"
	}
	if s, ok := kind.(string); ok {
		return "[" + s + "]"
	}
	return "[" + fmt.Sprint(kind) + "]"
}

func bodyText(content any) string {
	switch v := content.(type) {
	case string:
		return v
	case []map[string]any:
		pieces := make([]string, len(v))
		for i, piece := range v {
			pieces[i] = pieceText(piece)
		}
		return strings.Join(pieces, "\n")
	case []any:
		pieces := make([]string, len(v))
		for i, item := range v {
			piece, _ := item.(map[string]any)
			pieces[i] = pieceText(piece)
		}
		return strings.Join(pieces, "\n")
	}
	return ""
}

func toolCalls(value any) []map[string]any {
	switch v := value.(type) {
	case []map[string]any:
		return v
	case []any:
		out := make([]map[string]any, 0, len(v))
		for _, item := range v {
			if call, ok := item.(map[string]any); ok {
				out = append(out, call)
			}
		}
		return out
	}
	return nil
}

type argument struct {
	key   string
	value any
}

// parseArguments decodes a JSON object keeping top-level key order and numbers
// as json.Number. Anything that is not one JSON object fails, as Python's
// AttributeError/ValueError does for transcript's fallback to the raw text.
func parseArguments(text string) ([]argument, bool) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, false
	}
	var out []argument
	index := map[string]int{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, false
		}
		var value any
		if err := dec.Decode(&value); err != nil {
			return nil, false
		}
		if i, seen := index[key]; seen {
			out[i].value = value
		} else {
			index[key] = len(out)
			out = append(out, argument{key: key, value: value})
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return out, true
}

// formatValue formats one argument value like Python's str() for JSON scalars:
// strings as they are, booleans and null in Python spelling, numbers as JSON
// kept them. Nested objects and arrays are written as compact JSON, with sorted
// object keys since Go maps have no order.
func formatValue(value any) string {
	switch v := value.(type) {
	case nil:
		return "None"
	case string:
		return v
	case bool:
		if v {
			return "True"
		}
		return "False"
	case json.Number:
		return v.String()
	case float64:
		return fmt.Sprint(v)
	case int:
		return fmt.Sprint(v)
	case int64:
		return fmt.Sprint(v)
	default:
		return jsonv.String(v)
	}
}

func argumentsText(raw any) string {
	text, ok := raw.(string)
	if !ok {
		if raw == nil {
			return ""
		}
		data, err := jsonv.Marshal(raw)
		if err != nil {
			return fmt.Sprint(raw)
		}
		return string(data)
	}
	args, ok := parseArguments(text)
	if !ok {
		return text
	}
	lines := make([]string, len(args))
	for i, arg := range args {
		lines[i] = arg.key + ": " + formatValue(arg.value)
	}
	return strings.Join(lines, "\n")
}

func noStampIfFound(found []string, stamp string) string {
	if len(found) == 0 {
		return stamp
	}
	return ""
}

// Parts returns a message as the parts it is shown in: what the model thought,
// what was said, then every tool call. The first has the time the message was
// kept. A system message produces nothing.
func Parts(message map[string]any) []string {
	if message == nil {
		return nil
	}
	var extras map[string]any
	if m, ok := message["_extras"].(map[string]any); ok {
		extras = m
	}
	stamp := stampOf(extras)
	body := bodyText(message["content"])
	var found []string
	if thought, ok := extras["llm.reasoning"].(string); ok && thought != "" {
		found = append(found, Part("Thinking", thought, "muted", stamp))
	}
	role, _ := message["role"].(string)
	switch {
	case role == "user":
		found = append(found, Part("User", body, "primary", stamp))
	case role == "tool":
		found = append(found, Part("Tool result", body, "muted", stamp))
	case role == "assistant" && strings.TrimSpace(body) != "":
		found = append(found, Part("Assistant", body, "highlight", noStampIfFound(found, stamp)))
	}
	for _, call := range toolCalls(message["tool_calls"]) {
		function, _ := call["function"].(map[string]any)
		name := ""
		if v, ok := function["name"]; ok && v != nil {
			if s, isString := v.(string); isString {
				name = s
			} else {
				name = fmt.Sprint(v)
			}
		}
		var raw any
		if function != nil {
			raw = function["arguments"]
		}
		given := argumentsText(raw)
		found = append(found, Part("Tool call: "+name, given, "muted", noStampIfFound(found, stamp)))
	}
	return found
}

func buildText() string {
	var pieces []string
	for _, message := range agent.Messages() {
		pieces = append(pieces, Parts(message)...)
	}
	return strings.Join(pieces, "\n\n")
}

// Text returns the conversation, without the system prompt: who said what,
// every tool call and every result in full. Extended through the hook target
// plugins.g0lite.transcript.extensions.transcript.text.
func Text() string {
	res, err := hook.Do(textTarget, nil, func(c *hook.Call) error {
		c.SetResult(buildText())
		return nil
	})
	if err == nil {
		if s, ok := res.(string); ok {
			return s
		}
	}
	return buildText()
}

func show(text string) {
	viewing.Store(false)
	inputbox.Show(text + "\n")
	viewing.Store(true)
}

func hold(c *hook.Call) {
	if viewing.Load() {
		c.SetResult(nil)
	}
}

func still(c *hook.Call) {
	if viewing.Load() {
		c.SetResult([]string{})
	}
}

func stampMessage(message map[string]any) {
	if message == nil {
		return
	}
	extras, ok := message["_extras"].(map[string]any)
	if !ok || extras == nil {
		extras = map[string]any{}
		message["_extras"] = extras
	}
	if _, has := extras["transcript.time"]; !has {
		extras["transcript.time"] = float64(time.Now().UnixNano()) / 1e9
	}
}

// stamp keeps the time a message joins the conversation, preserving any time
// it already has. Keep hands the message as Args[0]; restart hands the starting
// slice as Args[0].
func stamp(c *hook.Call) {
	if len(c.Args) == 0 {
		return
	}
	switch v := c.Args[0].(type) {
	case map[string]any:
		stampMessage(v)
		return
	case []map[string]any:
		for _, message := range v {
			stampMessage(message)
		}
		return
	case []any:
		for _, item := range v {
			if message, ok := item.(map[string]any); ok {
				stampMessage(message)
			}
		}
		return
	}
	for _, arg := range c.Args {
		if message, ok := arg.(map[string]any); ok {
			stampMessage(message)
		}
	}
}

func grow(c *hook.Call) {
	if !viewing.Load() || len(c.Args) == 0 {
		return
	}
	message, ok := c.Args[0].(map[string]any)
	if !ok {
		return
	}
	for _, piece := range Parts(message) {
		show("\n" + piece)
	}
}

func again(c *hook.Call) {
	if !viewing.Load() {
		return
	}
	ui.Clear()
	show(Text())
	inputbox.Refresh()
}

func leave(box *inputbox.Box, key string) bool {
	box.Done = true
	return true
}

func redrawChat() {
	ui.Clear()
	for _, event := range chat.Events() {
		if event.Kind == "in" {
			inputbox.Echo(event.Text)
		} else {
			inputbox.Show(event.Text)
		}
	}
	inputbox.Refresh()
}

func transcriptCommand(args string) (int, error) {
	shown := Text()
	if shown == "" {
		ui.Write("There is no conversation yet", false, "\n", "")
		return 0, nil
	}
	if agent.IsLocal == nil || !agent.IsLocal() {
		ui.Write(shown, false, "\n", "")
		return 0, nil
	}
	ui.Clear()
	show(shown)
	_, _, err := inputbox.Run(context.Background(), &inputbox.Box{
		Label:    "Press any key to exit",
		KeysOnly: true,
		OnKey:    leave,
	})
	viewing.Store(false)
	if err != nil {
		return 1, err
	}
	redrawChat()
	return 0, nil
}

// Register installs the transcript hooks and command. It is idempotent.
func Register() {
	mu.Lock()
	if registered {
		mu.Unlock()
		return
	}
	registered = true
	mu.Unlock()
	hook.Before("extensions.input.show", 0, hold)
	hook.Before("extensions.input.echo", 0, hold)
	hook.After("extensions.progress.rows", 0, still)
	hook.Before("extensions.agent.keep", -1, stamp)
	hook.Before("extensions.agent.restart", 0, stamp)
	hook.After("extensions.agent.keep", 0, grow)
	hook.After("extensions.input.resized", 0, again)
	command.Register(command.Command{
		Name:        "transcript",
		Description: "Show the whole conversation with tool calls and their results",
		Run:         transcriptCommand,
	})
}
