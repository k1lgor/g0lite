package providers

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/llm"
)

const anthropicKEPT = "anthropic.content"

// anthropicPieces maps a delta field to the content block field it extends.
var anthropicPieces = map[string]string{
	"text":         "text",
	"thinking":     "thinking",
	"signature":    "signature",
	"partial_json": "input",
}

// anthropicPassing are stream error types another try can get past.
var anthropicPassing = map[string]bool{
	"overloaded_error": true,
	"api_error":        true,
	"rate_limit_error": true,
}

var (
	anthropicLimitsMu sync.Mutex
	anthropicLimits   = map[string]int64{} // provider URL + model -> max_tokens
)

func anthropicLimitKey(p *llm.Provider, model string) string {
	return p.URL + "\x00" + model
}

func installAnthropic() {
	llm.Presets["anthropic"] = map[string]any{
		"title":       "Anthropic API",
		"description": "Claude models, pay-as-you-go API",
		"url":         "https://api.anthropic.com/v1",
		"api":         "anthropic",
		"headers":     map[string]any{"anthropic-version": "2026-10-21"},
		"reasoning": map[string]any{
			"field":  "output_config/effort",
			"levels": []any{"low", "medium", "high", "xhigh", "max"},
		},
	}
	llm.APIs["anthropic"] = anthropicClaude
	hook.Before("extensions.llm.models", 0, anthropicModels)
}

func anthropicModels(c *hook.Call) {
	hookProvider(c, func(p *llm.Provider) {
		if p.API != "anthropic" {
			return
		}
		resp, err := fetch(context.Background(), p, "/models?limit=1000", nil)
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
		data, ok := payload["data"].([]any)
		if !ok {
			c.SetError(fmt.Errorf("%s: models response has no data", p.Name))
			return
		}
		ids := make([]string, 0, len(data))
		for _, item := range data {
			model, ok := item.(map[string]any)
			if !ok {
				c.SetError(fmt.Errorf("%s: invalid model entry", p.Name))
				return
			}
			id, ok := model["id"].(string)
			if !ok {
				c.SetError(fmt.Errorf("%s: model without id", p.Name))
				return
			}
			ids = append(ids, id)
		}
		sort.Strings(ids)
		c.SetResult(ids)
	})
}

// anthropicBlock names a content part the way the Messages API does.
func anthropicBlock(part map[string]any) map[string]any {
	if kind, _ := part["type"].(string); kind != "image_url" {
		return part
	}
	image := asMap(part["image_url"])
	url, _ := image["url"].(string)
	trimmed := strings.TrimPrefix(url, "data:")
	media, data, found := strings.Cut(trimmed, ";base64,")
	if !found {
		data = ""
	}
	return map[string]any{
		"type": "image",
		"source": map[string]any{
			"type":       "base64",
			"media_type": media,
			"data":       data,
		},
	}
}

func anthropicContentBlocks(content any) []map[string]any {
	if s, ok := content.(string); ok {
		if s == "" {
			return nil
		}
		return []map[string]any{{"type": "text", "text": s}}
	}
	if !truthy(content) {
		return nil
	}
	parts := mapSlice(content)
	out := make([]map[string]any, 0, len(parts))
	for _, part := range parts {
		out = append(out, anthropicBlock(part))
	}
	return out
}

// anthropicTurns builds the Messages API messages behind the system prompt:
// user and assistant by turns, tool results with the user, kept content blocks
// reused unchanged.
func anthropicTurns(messages []llm.Message) []map[string]any {
	found := make([]map[string]any, 0, len(messages))
	for _, message := range messages {
		role, _ := message["role"].(string)
		blocks := anthropicContentBlocks(message["content"])
		if role == "tool" {
			if blocks == nil {
				blocks = []map[string]any{}
			}
			role = "user"
			blocks = []map[string]any{{
				"type":        "tool_result",
				"tool_use_id": message["tool_call_id"],
				"content":     blocks,
			}}
		}
		for _, call := range mapSlice(message["tool_calls"]) {
			function := asMap(call["function"])
			arguments, _ := function["arguments"].(string)
			blocks = append(blocks, map[string]any{
				"type":  "tool_use",
				"id":    call["id"],
				"name":  function["name"],
				"input": given(arguments),
			})
		}
		if extras := asMap(message["_extras"]); extras != nil {
			if kept := extras[anthropicKEPT]; truthy(kept) {
				if keptBlocks := mapSlice(kept); len(keptBlocks) > 0 {
					blocks = copyMaps(keptBlocks)
				}
			}
		}
		if role == "system" || len(blocks) == 0 {
			continue
		}
		if len(found) > 0 {
			if lastRole, _ := found[len(found)-1]["role"].(string); lastRole == role {
				existing := mapSlice(found[len(found)-1]["content"])
				combined := make([]map[string]any, 0, len(existing)+len(blocks))
				combined = append(combined, existing...)
				combined = append(combined, blocks...)
				found[len(found)-1]["content"] = combined
				continue
			}
		}
		found = append(found, map[string]any{"role": role, "content": blocks})
	}
	return found
}

func anthropicLimit(ctx context.Context, p *llm.Provider, model string) (int64, error) {
	key := anthropicLimitKey(p, model)
	anthropicLimitsMu.Lock()
	limit, ok := anthropicLimits[key]
	anthropicLimitsMu.Unlock()
	if ok {
		return limit, nil
	}
	resp, err := fetch(ctx, p, "/models/"+model, nil)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	var payload map[string]any
	if err := jsonv.DecodeReader(resp.Body, &payload); err != nil {
		return 0, err
	}
	raw, ok := payload["max_tokens"]
	if !ok {
		return 0, fmt.Errorf("%s: model %s has no max_tokens", p.Name, model)
	}
	limit, ok = jsonv.AsInt(raw)
	if !ok {
		return 0, fmt.Errorf("%s: model %s has an invalid max_tokens", p.Name, model)
	}
	anthropicLimitsMu.Lock()
	anthropicLimits[key] = limit
	anthropicLimitsMu.Unlock()
	return limit, nil
}

func anthropicAsk(ctx context.Context, p *llm.Provider, model string, messages []llm.Message, onText func(string), tools []map[string]any) (llm.Message, error) {
	clearUsage()
	limit, err := anthropicLimit(ctx, p, model)
	if err != nil {
		return nil, err
	}
	system := systemPrompt(messages)
	asked := map[string]any{
		"model":      model,
		"max_tokens": limit,
		"messages":   anthropicTurns(messages),
		"stream":     true,
	}
	if system != "" {
		asked["system"] = system
	}
	if len(tools) > 0 {
		declared := make([]map[string]any, 0, len(tools))
		for _, tool := range tools {
			function := asMap(tool["function"])
			description := any("")
			if v, ok := function["description"]; ok {
				description = v
			}
			declared = append(declared, map[string]any{
				"name":         function["name"],
				"description":  description,
				"input_schema": function["parameters"],
			})
		}
		asked["tools"] = declared
	}
	body := make(map[string]any, len(asked)+len(p.Body)+1)
	for key, value := range asked {
		body[key] = value
	}
	body["cache_control"] = map[string]any{"type": "ephemeral"}
	for key, value := range p.Body {
		body[key] = value
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	events, errs := llm.Events(runCtx, p, "/messages", body)
	reply := llm.Message{"role": "assistant", "content": ""}
	var blocks []map[string]any
	counted := map[string]any{}
	for event := range events {
		kind, _ := event["type"].(string)
		delta := asMap(event["delta"])
		if kind == "error" {
			errObj := asMap(event["error"])
			errType, _ := errObj["type"].(string)
			message := fmt.Sprintf("%s: %s", p.Name, eventErrorText(errObj))
			cancel()
			if anthropicPassing[errType] {
				return nil, &llm.UnavailableError{Message: message}
			}
			return nil, errors.New(message)
		}
		if stop, _ := delta["stop_reason"].(string); stop == "refusal" {
			cancel()
			return nil, fmt.Errorf("%s: the model declined to answer", p.Name)
		}
		source := event
		if message := asMap(event["message"]); truthy(message) {
			source = message
		}
		if usage := asMap(source["usage"]); truthy(usage) {
			for key, value := range usage {
				counted[key] = value
			}
		}
		switch kind {
		case "content_block_start":
			start := asMap(event["content_block"])
			block := make(map[string]any, len(start)+1)
			for key, value := range start {
				block[key] = value
			}
			if blockType, _ := block["type"].(string); blockType == "tool_use" {
				block["input"] = ""
			}
			blocks = append(blocks, block)
		case "content_block_delta":
			if _, has := delta["partial_json"]; has {
				llm.Calling()
			}
			if len(blocks) > 0 {
				last := blocks[len(blocks)-1]
				for _, key := range []string{"text", "thinking", "signature", "partial_json"} {
					value, has := delta[key]
					if !has {
						continue
					}
					field := anthropicPieces[key]
					current, _ := last[field].(string)
					piece, _ := value.(string)
					last[field] = current + piece
				}
			}
			text, _ := delta["text"].(string)
			if content, _ := reply["content"].(string); content == "" {
				text = strings.TrimLeftFunc(text, unicode.IsSpace)
			}
			if text != "" {
				content, _ := reply["content"].(string)
				reply["content"] = content + text
				if onText != nil {
					onText(text)
				}
			}
		}
	}
	if err := <-errs; err != nil {
		return nil, err
	}

	calls := []map[string]any{}
	hasThinking := false
	thinking := make([]string, 0, len(blocks))
	for _, block := range blocks {
		blockType, _ := block["type"].(string)
		if strings.Contains(blockType, "thinking") {
			hasThinking = true
		}
		if text, ok := block["thinking"].(string); ok {
			thinking = append(thinking, text)
		} else {
			thinking = append(thinking, "")
		}
		if blockType == "tool_use" {
			arguments := "{}"
			if input, ok := block["input"].(string); ok && input != "" {
				arguments = input
			}
			function := map[string]any{"name": block["name"], "arguments": arguments}
			calls = append(calls, map[string]any{"id": block["id"], "type": "function", "function": function})
			block["input"] = given(arguments)
		}
	}
	if len(calls) > 0 {
		reply["tool_calls"] = calls
	}
	if hasThinking {
		reply["_extras"] = map[string]any{anthropicKEPT: blocks}
	}
	if len(counted) > 0 {
		read := asInt(counted["cache_read_input_tokens"])
		sent := asInt(counted["input_tokens"]) + read + asInt(counted["cache_creation_input_tokens"])
		output := asInt(counted["output_tokens"])
		setUsage(map[string]any{
			"prompt_tokens":     sent,
			"completion_tokens": output,
			"total_tokens":      sent + output,
			"prompt_tokens_details": map[string]any{
				"cached_tokens": read,
			},
		})
	}
	return thought(reply, strings.Join(thinking, "\n\n")), nil
}

// anthropicClaude sends the conversation over the Messages API. Thinking is
// sent back as it came; when the API turns it down, it is dropped and the
// request is retried once without it.
func anthropicClaude(ctx context.Context, p *llm.Provider, model string, messages []llm.Message, onText func(string), tools []map[string]any) (llm.Message, error) {
	reply, err := anthropicAsk(ctx, p, model, messages, onText, tools)
	if err == nil {
		return reply, nil
	}
	if !strings.Contains(err.Error(), "`thinking` block") {
		return nil, err
	}
	for _, message := range messages {
		if extras, ok := message["_extras"].(map[string]any); ok {
			delete(extras, anthropicKEPT)
		}
	}
	return anthropicAsk(ctx, p, model, messages, onText, tools)
}
