// Package tooltext writes tool calls as text for models and providers without
// function calling, and reads them back out of a reply.
//
// Hook targets (args -> result):
//
//	extensions.tooltext.prompt [tools] -> string
//	extensions.tooltext.write  [messages, tools] -> []map[string]any
//	extensions.tooltext.read   [reply] -> map[string]any
package tooltext

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
)

const tag = "<tool_call>"

// callRe mirrors Python's re.compile(r"<tool_call>\s*(.*?)\s*(?:</tool_call>|$)", re.S).
var callRe = regexp.MustCompile(`(?s)<tool_call>\s*(.*?)\s*(?:</tool_call>|$)`)

// Prompt is how the model is told to call tools: prompts/tools.md with the
// tools filled in, one JSON line per tool["function"].
func Prompt(tools []map[string]any) (string, error) {
	res, err := hook.Do("extensions.tooltext.prompt", []any{tools}, func(c *hook.Call) error {
		tls := tools
		if len(c.Args) > 0 {
			if t, ok := c.Args[0].([]map[string]any); ok {
				tls = t
			} else if c.Args[0] == nil {
				tls = nil
			}
		}
		text, err := promptImpl(tls)
		if err != nil {
			return err
		}
		c.SetResult(text)
		return nil
	})
	if err != nil {
		return "", err
	}
	if text, ok := res.(string); ok {
		return text, nil
	}
	if res == nil {
		return "", nil
	}
	return "", fmt.Errorf("extensions.tooltext.prompt returned %T", res)
}

func promptImpl(tools []map[string]any) (string, error) {
	lines := make([]string, 0, len(tools))
	for _, tool := range tools {
		function, ok := tool["function"]
		if !ok {
			return "", fmt.Errorf("tool without function")
		}
		data, err := jsonv.Marshal(function)
		if err != nil {
			return "", err
		}
		lines = append(lines, string(data))
	}
	text, err := config.Prompt("tools")
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(text, "{tools}", strings.Join(lines, "\n")), nil
}

type callPayload struct {
	Name      string `json:"name"`
	Arguments any    `json:"arguments"`
}

func callText(call map[string]any) string {
	function, _ := call["function"].(map[string]any)
	name, _ := function["name"].(string)
	raw, _ := function["arguments"].(string)
	var arguments any
	if raw == "" {
		arguments = map[string]any{}
	} else {
		var parsed any
		if err := jsonv.Decode([]byte(raw), &parsed); err != nil {
			arguments = raw
		} else {
			arguments = parsed
		}
	}
	data, err := jsonv.Marshal(callPayload{Name: name, Arguments: arguments})
	if err != nil {
		data = []byte(fmt.Sprintf(`{"name":%q,"arguments":{}}`, name))
	}
	return "\n" + tag + "\n" + string(data) + "\n</tool_call>"
}

func contentString(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		return fmt.Sprint(v)
	}
}

func mapCalls(value any) []map[string]any {
	switch calls := value.(type) {
	case []map[string]any:
		return calls
	case []any:
		out := make([]map[string]any, 0, len(calls))
		for _, item := range calls {
			if call, ok := item.(map[string]any); ok {
				out = append(out, call)
			}
		}
		return out
	}
	return nil
}

// Write turns the conversation into plain messages: calls and results inside
// the text, the tools at the end of the system prompt.
func Write(messages []map[string]any, tools []map[string]any) []map[string]any {
	res, err := hook.Do("extensions.tooltext.write", []any{messages, tools}, func(c *hook.Call) error {
		msgs := messages
		if len(c.Args) > 0 {
			if m, ok := c.Args[0].([]map[string]any); ok {
				msgs = m
			} else if c.Args[0] == nil {
				msgs = nil
			}
		}
		tls := tools
		if len(c.Args) > 1 {
			if t, ok := c.Args[1].([]map[string]any); ok {
				tls = t
			} else if c.Args[1] == nil {
				tls = nil
			}
		}
		c.SetResult(writeImpl(msgs, tls))
		return nil
	})
	if err == nil {
		if out, ok := res.([]map[string]any); ok {
			return out
		}
		if list, ok := res.([]any); ok {
			out := make([]map[string]any, len(list))
			valid := true
			for i, item := range list {
				message, ok := item.(map[string]any)
				if !ok {
					valid = false
					break
				}
				out[i] = message
			}
			if valid {
				return out
			}
		}
	}
	return writeImpl(messages, tools)
}

func writeImpl(messages []map[string]any, tools []map[string]any) []map[string]any {
	plain := []map[string]any{{"role": "system", "content": ""}}
	for _, message := range messages {
		role, _ := message["role"].(string)
		content := contentString(message["content"])
		for _, call := range mapCalls(message["tool_calls"]) {
			content += callText(call)
		}
		if role == "tool" {
			role = "user"
			content = "<tool_response>\n" + content + "\n</tool_response>"
		}
		last := plain[len(plain)-1]
		lastRole, _ := last["role"].(string)
		if lastRole == role && role != "assistant" {
			lastContent, _ := last["content"].(string)
			last["content"] = strings.TrimSpace(lastContent + "\n\n" + content)
		} else {
			plain = append(plain, map[string]any{"role": role, "content": content})
		}
	}
	if len(tools) > 0 {
		if prompt, err := Prompt(tools); err == nil {
			first, _ := plain[0]["content"].(string)
			plain[0]["content"] = first + "\n\n<tools>\n" + prompt + "\n</tools>"
		}
	}
	if first, _ := plain[0]["content"].(string); first != "" {
		return plain
	}
	return plain[1:]
}

func hexID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "call_" + hex.EncodeToString(b)
}

// Read takes the <tool_call> blocks out of a reply's text into tool_calls.
func Read(reply map[string]any) map[string]any {
	res, err := hook.Do("extensions.tooltext.read", []any{reply}, func(c *hook.Call) error {
		r := reply
		if len(c.Args) > 0 {
			if m, ok := c.Args[0].(map[string]any); ok {
				r = m
			} else if c.Args[0] == nil {
				r = map[string]any{}
			}
		}
		c.SetResult(readImpl(r))
		return nil
	})
	if err == nil {
		if out, ok := res.(map[string]any); ok {
			return out
		}
	}
	return readImpl(reply)
}

func readImpl(reply map[string]any) map[string]any {
	if reply == nil {
		reply = map[string]any{}
	}
	content, _ := reply["content"].(string)
	calls := make([]map[string]any, 0)
	for _, match := range callRe.FindAllStringSubmatch(content, -1) {
		found := ""
		if len(match) > 1 {
			found = match[1]
		}
		name, arguments := "", "{}"
		var value any
		if err := jsonv.Decode([]byte(found), &value); err == nil {
			if data, ok := value.(map[string]any); ok {
				if rawName, exists := data["name"]; exists {
					switch n := rawName.(type) {
					case string:
						name = n
					case nil:
						name = ""
					default:
						name = fmt.Sprint(n)
					}
					var given any
					if v, exists := data["arguments"]; exists {
						given = v
					} else if v, exists := data["parameters"]; exists {
						given = v
					} else {
						loose := make(map[string]any, len(data))
						for key, value := range data {
							if key != "name" {
								loose[key] = value
							}
						}
						given = loose
					}
					if text, ok := given.(string); ok {
						arguments = text
					} else if encoded, err := jsonv.Marshal(given); err != nil {
						name, arguments = "", "{}"
					} else {
						arguments = string(encoded)
					}
				}
			}
		}
		calls = append(calls, map[string]any{
			"id":       hexID(),
			"type":     "function",
			"function": map[string]any{"name": name, "arguments": arguments},
		})
	}
	out := make(map[string]any, len(reply)+2)
	for key, value := range reply {
		out[key] = value
	}
	out["content"] = strings.TrimSpace(callRe.ReplaceAllString(content, ""))
	if len(calls) > 0 {
		out["tool_calls"] = calls
	}
	return out
}

// Visible passes a reply on as it arrives, up to where a tool call starts;
// what comes from there on is told to onCall.
func Visible(onText func(string), onCall func()) func(string) {
	seen, shown := "", 0
	return func(text string) {
		seen += text
		end := strings.Index(seen, tag)
		if end < 0 {
			hold := 0
			for n := len(tag) - 1; n > 0; n-- {
				if strings.HasSuffix(seen, tag[:n]) {
					hold = n
					break
				}
			}
			end = len(seen) - hold
		}
		if end > shown {
			if onText != nil {
				onText(seen[shown:end])
			}
			shown = end
		}
		if strings.Contains(seen, tag) {
			if onCall != nil {
				onCall()
			}
		}
	}
}
