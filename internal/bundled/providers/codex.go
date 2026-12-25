package providers

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/llm"
)

const (
	codexKEPT    = "codex.reasoning"
	codexVersion = "1.0.0" // client version the model list is asked for
)

// codexBusy are stream error types another try gets past.
var codexBusy = map[string]bool{
	"server_error":              true,
	"server_is_overloaded":      true,
	"service_unavailable_error": true,
}

func installCodex() {
	llm.Presets["codex"] = map[string]any{
		"title":       "OpenAI Codex",
		"description": "ChatGPT Plus/Pro subscription",
		"url":         "https://chatgpt.com/backend-api/codex",
		"api":         "codex",
		"key":         "",
		"reasoning":   map[string]any{"field": "reasoning/effort"},
	}
	hook.Before("extensions.llm.fetch", 0, codexSign)
	hook.Before("extensions.llm.models", 0, codexModels)
	hook.After("extensions.model.choose_provider", 0, codexSignInHook)
	llm.APIs["codex"] = codexResponses
}

// codexSign puts the access token, its account and the session into the
// provider's headers before every request, renewing a token that runs out
// within a minute. Tokens are read from the .env files on every request.
func codexSign(c *hook.Call) {
	if c.Err != nil {
		return
	}
	p := providerArg(c.Args)
	if p == nil || p.API != "codex" {
		return
	}
	kept, err := config.Env()
	if err != nil {
		c.SetError(err)
		return
	}
	access := kept[codexAccess]
	if access == "" {
		c.SetError(errors.New(codexSignInMessage))
		return
	}
	claim, err := codexClaims(access)
	if err != nil {
		c.SetError(err)
		return
	}
	exp, ok := jsonv.AsFloat(claim["exp"])
	if !ok {
		c.SetError(errors.New("the ChatGPT access token has no expiry"))
		return
	}
	if exp < float64(nowUnix()+60) {
		refreshed, err := codexGrant(context.Background(), map[string]any{
			"grant_type":    "refresh_token",
			"refresh_token": kept[codexRefresh],
		})
		if err != nil {
			if _, isHTTP := codexStatusOf(err); isHTTP {
				c.SetError(errors.New(codexSignInMessage))
				return
			}
			c.SetError(err)
			return
		}
		access = refreshed
		claim, err = codexClaims(access)
		if err != nil {
			c.SetError(err)
			return
		}
	}
	authSection := asMap(claim["https://api.openai.com/auth"])
	account, ok := authSection["chatgpt_account_id"].(string)
	if !ok {
		c.SetError(errors.New("the ChatGPT access token names no account"))
		return
	}
	session := "g0lite"
	meta := chat.Meta()
	if value, exists := meta["id"]; exists {
		session = config.String(value)
	}
	p.Headers = map[string]string{
		"Authorization":      "Bearer " + access,
		"chatgpt-account-id": account,
		"session-id":         session,
	}
}

func codexModels(c *hook.Call) {
	hookProvider(c, func(p *llm.Provider) {
		if p.API != "codex" {
			return
		}
		resp, err := fetch(context.Background(), p, "/models?client_version="+codexVersion, nil)
		if err != nil {
			c.SetError(err)
			return
		}
		defer resp.Body.Close()
		var payload map[string]any
		if err := jsonv.DecodeReader(resp.Body, &payload); err != nil {
			c.SetError(err)
			return
		}
		raw, ok := payload["models"].([]any)
		if !ok {
			c.SetError(fmt.Errorf("%s: models response has no models", p.Name))
			return
		}
		ids := make([]string, 0, len(raw))
		for _, item := range raw {
			model, ok := item.(map[string]any)
			if !ok {
				continue
			}
			slug, ok := model["slug"].(string)
			if !ok {
				c.SetError(fmt.Errorf("%s: model without slug", p.Name))
				return
			}
			ids = append(ids, slug)
		}
		sort.Strings(ids)
		c.SetResult(ids)
	})
}

// codexPart names a content part the way the Responses API does.
func codexPart(piece map[string]any, role string) map[string]any {
	if kind, _ := piece["type"].(string); kind == "image_url" {
		image := asMap(piece["image_url"])
		return map[string]any{"type": "input_image", "image_url": image["url"]}
	}
	kind := "input_text"
	if role == "assistant" {
		kind = "output_text"
	}
	return map[string]any{"type": kind, "text": piece["text"]}
}

// codexItems converts the conversation behind its system prompt to Responses
// API input. Kept encrypted reasoning is sent again ahead of its tool calls.
func codexItems(messages []llm.Message) []map[string]any {
	found := make([]map[string]any, 0, len(messages))
	for _, message := range messages {
		role, _ := message["role"].(string)
		content := message["content"]
		calls := mapSlice(message["tool_calls"])
		if extras := asMap(message["_extras"]); extras != nil {
			for _, item := range mapSlice(extras[codexKEPT]) {
				found = append(found, item)
			}
		}
		if role == "tool" {
			output := content
			if !truthy(output) {
				output = ""
			}
			found = append(found, map[string]any{
				"type":    "function_call_output",
				"call_id": message["tool_call_id"],
				"output":  output,
			})
		} else if role != "system" && truthy(content) {
			var pieces []map[string]any
			if s, ok := content.(string); ok {
				pieces = []map[string]any{{"type": "text", "text": s}}
			} else {
				pieces = mapSlice(content)
			}
			converted := make([]map[string]any, 0, len(pieces))
			for _, piece := range pieces {
				converted = append(converted, codexPart(piece, role))
			}
			found = append(found, map[string]any{"role": role, "content": converted})
		}
		for _, call := range calls {
			item := map[string]any{"type": "function_call", "call_id": call["id"]}
			for key, value := range asMap(call["function"]) {
				item[key] = value
			}
			found = append(found, item)
		}
	}
	return found
}

func codexResponses(ctx context.Context, p *llm.Provider, model string, messages []llm.Message, onText func(string), tools []map[string]any) (llm.Message, error) {
	clearUsage()
	system := systemPrompt(messages)
	asked := map[string]any{
		"model":  model,
		"input":  codexItems(messages),
		"stream": true,
		"store":  false,
	}
	if _, hasInstructions := p.Body["instructions"]; !hasInstructions && system != "" {
		input := mapSlice(asked["input"])
		leading := make([]map[string]any, 0, len(input)+1)
		leading = append(leading, map[string]any{"role": "developer", "content": system})
		leading = append(leading, input...)
		asked["input"] = leading
	}
	if len(tools) > 0 {
		declared := make([]map[string]any, 0, len(tools))
		for _, tool := range tools {
			item := map[string]any{"type": "function", "strict": false}
			for key, value := range asMap(tool["function"]) {
				item[key] = value
			}
			declared = append(declared, item)
		}
		asked["tools"] = declared
	}
	body := make(map[string]any, len(asked)+len(p.Body)+1)
	for key, value := range asked {
		body[key] = value
	}
	body["include"] = []any{"reasoning.encrypted_content"}
	for key, value := range p.Body {
		body[key] = value
	}
	reasoning := map[string]any{"summary": "auto"}
	if configured, ok := body["reasoning"].(map[string]any); ok {
		for key, value := range configured {
			reasoning[key] = value
		}
	}
	body["reasoning"] = reasoning

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	events, errs := llm.Events(runCtx, p, "/responses", body)
	reply := llm.Message{"role": "assistant", "content": ""}
	var keptReasoning []map[string]any
	for event := range events {
		kind, _ := event["type"].(string)
		item := asMap(event["item"])
		response := asMap(event["response"])
		var errorValue any
		if kind == "error" {
			errorValue = event["error"]
			if !truthy(errorValue) {
				errorValue = event
			}
		} else {
			errorValue = response["error"]
		}
		if truthy(errorValue) {
			errObj := asMap(errorValue)
			busy := false
			if t, ok := errObj["type"].(string); ok && codexBusy[t] {
				busy = true
			}
			if code, ok := errObj["code"].(string); ok && codexBusy[code] {
				busy = true
			}
			message := fmt.Sprintf("%s: %s", p.Name, eventErrorText(errorValue))
			cancel()
			if busy {
				return nil, &llm.UnavailableError{Message: message}
			}
			return nil, errors.New(message)
		}
		text := ""
		if kind == "response.output_text.delta" {
			text, _ = event["delta"].(string)
		}
		if current, _ := reply["content"].(string); current == "" {
			text = strings.TrimLeftFunc(text, unicode.IsSpace)
		}
		if text != "" {
			current, _ := reply["content"].(string)
			reply["content"] = current + text
			if onText != nil {
				onText(text)
			}
		}
		if kind == "response.output_item.added" {
			if itemType, _ := item["type"].(string); itemType == "function_call" {
				llm.Calling()
			}
		}
		if kind == "response.output_item.done" {
			switch itemType, _ := item["type"].(string); itemType {
			case "reasoning":
				keptReasoning = append(keptReasoning, item)
			case "function_call":
				calls := mapSlice(reply["tool_calls"])
				calls = append(calls, map[string]any{
					"id":   item["call_id"],
					"type": "function",
					"function": map[string]any{
						"name":      item["name"],
						"arguments": item["arguments"],
					},
				})
				reply["tool_calls"] = calls
			}
		}
		if counted := asMap(response["usage"]); truthy(counted) {
			setUsage(map[string]any{
				"prompt_tokens":     counted["input_tokens"],
				"completion_tokens": counted["output_tokens"],
				"total_tokens":      counted["total_tokens"],
			})
			llm.Usage["prompt_tokens_details"] = counted["input_tokens_details"]
		}
	}
	if err := <-errs; err != nil {
		return nil, err
	}
	if len(keptReasoning) > 0 {
		if _, hasCalls := reply["tool_calls"]; hasCalls {
			reply["_extras"] = map[string]any{codexKEPT: keptReasoning}
		}
	}
	var summaries []string
	for _, item := range keptReasoning {
		for _, piece := range mapSlice(item["summary"]) {
			text, _ := piece["text"].(string)
			summaries = append(summaries, text)
		}
	}
	return thought(reply, strings.Join(summaries, "\n\n")), nil
}
