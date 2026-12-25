// Package providers ports the bundled g0lite provider plugins: Anthropic,
// Amazon Bedrock, Google Gemini and the ChatGPT subscription (OpenAI Codex).
//
// Register installs all four. Each provider also has its own idempotent
// Register function so the app can install only the plugins that are on:
// RegisterAnthropic, RegisterBedrock, RegisterCodex and RegisterGemini.
// Registration adds provider presets to llm.Presets, API implementations to
// llm.APIs and hooks to the hook registry:
//
//	extensions.llm.auth              Gemini: the key as x-goog-api-key
//	extensions.llm.fetch             Codex: token, account and session headers
//	extensions.llm.models            Anthropic, Bedrock, Gemini, Codex
//	extensions.model.choose_provider Codex: device-code sign-in after choosing it
//
// The Go model command does not call extensions.model.choose_provider yet; the
// hook is registered so it works once it does, and NeedsLogin, Login and
// PromptLogin are exported for the command to call directly.
//
// APIs clear llm.Usage at the start of a request and mutate it in place with
// the counts the provider reported, the same way llm.ChatCompletions does.
package providers

import (
	"encoding/json"
	"strings"
	"sync"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/llm"
)

var (
	allOnce       sync.Once
	anthropicOnce sync.Once
	bedrockOnce   sync.Once
	codexOnce     sync.Once
	geminiOnce    sync.Once
)

// Register installs every bundled provider. It is idempotent.
func Register() {
	allOnce.Do(func() {
		RegisterAnthropic()
		RegisterBedrock()
		RegisterCodex()
		RegisterGemini()
	})
}

// RegisterAll is an alias for Register.
func RegisterAll() { Register() }

// RegisterAnthropic installs the anthropic preset, API and models hook.
func RegisterAnthropic() { anthropicOnce.Do(installAnthropic) }

// RegisterBedrock installs the bedrock preset and models hook.
func RegisterBedrock() { bedrockOnce.Do(installBedrock) }

// RegisterCodex installs the codex preset, API, fetch sign hook, models hook
// and provider-selection sign-in hook.
func RegisterCodex() { codexOnce.Do(installCodex) }

// RegisterGemini installs the gemini preset, auth hook, API and models hook.
func RegisterGemini() { geminiOnce.Do(installGemini) }

// providerArg returns the provider from a hook call's first argument.
func providerArg(args []any) *llm.Provider {
	if len(args) == 0 {
		return nil
	}
	p, _ := args[0].(*llm.Provider)
	return p
}

// asMap returns v as an object, or nil.
func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// mapSlice returns v as a slice of objects, accepting JSON-decoded []any and
// native []map[string]any. Non-object entries are skipped.
func mapSlice(v any) []map[string]any {
	switch list := v.(type) {
	case []map[string]any:
		return list
	case []any:
		out := make([]map[string]any, 0, len(list))
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

// copyMaps copies a slice of objects so appending to it never changes the
// original slice kept in _extras or a message.
func copyMaps(items []map[string]any) []map[string]any {
	if items == nil {
		return nil
	}
	out := make([]map[string]any, len(items))
	copy(out, items)
	return out
}

// truthy mirrors Python truthiness for JSON-like values.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		f, err := x.Float64()
		return err != nil || f != 0
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case []any:
		return len(x) > 0
	case []map[string]any:
		return len(x) > 0
	case []string:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// asInt reads a JSON number, defaulting to 0.
func asInt(v any) int64 {
	n, _ := jsonv.AsInt(v)
	return n
}

// clearUsage empties the shared llm.Usage map before a request.
func clearUsage() {
	clear(llm.Usage)
}

// setUsage merges values into the shared llm.Usage map.
func setUsage(values map[string]any) {
	for key, value := range values {
		llm.Usage[key] = value
	}
}

// thought keeps readable reasoning in _extras["llm.reasoning"] when non-blank.
func thought(reply llm.Message, text string) llm.Message {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return reply
	}
	extras, ok := reply["_extras"].(map[string]any)
	if !ok || extras == nil {
		extras = map[string]any{}
		reply["_extras"] = extras
	}
	extras["llm.reasoning"] = trimmed
	return reply
}

// contentString reads a message content that is expected to be text.
func contentString(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	return ""
}

// given reads tool call arguments as an object, empty when unreadable.
func given(arguments string) map[string]any {
	if arguments == "" {
		arguments = "{}"
	}
	var v any
	if err := jsonv.Decode([]byte(arguments), &v); err != nil {
		return map[string]any{}
	}
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

// systemPrompt joins the system messages' content with blank lines.
func systemPrompt(messages []llm.Message) string {
	var parts []string
	for _, message := range messages {
		if role, _ := message["role"].(string); role == "system" {
			parts = append(parts, contentString(message["content"]))
		}
	}
	return strings.Join(parts, "\n\n")
}

// eventErrorText renders a stream error payload's message, falling back to the
// payload itself.
func eventErrorText(value any) string {
	if object, ok := value.(map[string]any); ok {
		if message, ok := object["message"]; ok && truthy(message) {
			if s, ok := message.(string); ok {
				return s
			}
			return config.String(message)
		}
	}
	if s, ok := value.(string); ok {
		return s
	}
	return jsonv.String(value)
}

// passingStatus reports whether an HTTP status is one another try can get past.
func passingStatus(code int) bool {
	return code == 408 || code == 429 || code >= 500
}

// passingCode mirrors llm's unexported passing() for a JSON error code.
func passingCode(value any) bool {
	switch code := value.(type) {
	case json.Number:
		if i, err := code.Int64(); err == nil {
			return i == 408 || i == 429 || i >= 500
		}
		if f, err := code.Float64(); err == nil {
			return f == 408 || f == 429
		}
	case int:
		return code == 408 || code == 429 || code >= 500
	case int64:
		return code == 408 || code == 429 || code >= 500
	case float64:
		return code == 408 || code == 429
	}
	return false
}

// hookProvider calls fn with the provider of a hook call when it is non-nil.
func hookProvider(c *hook.Call, fn func(p *llm.Provider)) {
	if p := providerArg(c.Args); p != nil {
		fn(p)
	}
}
