package providers

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/llm"
)

const geminiKEPT = "gemini.parts"

func installGemini() {
	llm.Presets["gemini"] = map[string]any{
		"title":       "Google Gemini",
		"description": "Gemini models, Google AI Studio API",
		"url":         "https://generativelanguage.googleapis.com/v1beta",
		"api":         "gemini",
		"reasoning": map[string]any{
			"field":  "generationConfig/thinkingConfig/thinkingLevel",
			"levels": []any{"minimal", "low", "medium", "high"},
		},
	}
	hook.Before("extensions.llm.auth", 0, geminiAuth)
	hook.Before("extensions.llm.models", 0, geminiModels)
	llm.APIs["gemini"] = geminiGenerate
}

// geminiAuth sends the key as x-goog-api-key: Google refuses a key as a bearer
// token.
func geminiAuth(c *hook.Call) {
	hookProvider(c, func(p *llm.Provider) {
		if p.API != "gemini" {
			return
		}
		c.SetResult(map[string]string{"x-goog-api-key": config.Resolve(p.Key)})
	})
}

func geminiModels(c *hook.Call) {
	hookProvider(c, func(p *llm.Provider) {
		if p.API != "gemini" {
			return
		}
		resp, err := fetch(context.Background(), p, "/models?pageSize=1000", nil)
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
			methods, _ := model["supportedGenerationMethods"].([]any)
			generates := false
			for _, method := range methods {
				if s, ok := method.(string); ok && s == "generateContent" {
					generates = true
					break
				}
			}
			if !generates {
				continue
			}
			name, ok := model["name"].(string)
			if !ok {
				c.SetError(fmt.Errorf("%s: model without name", p.Name))
				return
			}
			ids = append(ids, strings.TrimPrefix(name, "models/"))
		}
		sort.Strings(ids)
		c.SetResult(ids)
	})
}

// geminiPart names a content part the way the Gemini API does.
func geminiPart(piece map[string]any) map[string]any {
	if kind, _ := piece["type"].(string); kind != "image_url" {
		return map[string]any{"text": piece["text"]}
	}
	image := asMap(piece["image_url"])
	url, _ := image["url"].(string)
	trimmed := strings.TrimPrefix(url, "data:")
	media, data, found := strings.Cut(trimmed, ";base64,")
	if !found {
		data = ""
	}
	return map[string]any{
		"inlineData": map[string]any{
			"mimeType": media,
			"data":     data,
		},
	}
}

func geminiArguments(arguments any) (any, error) {
	s, ok := arguments.(string)
	if !ok {
		return nil, errors.New("tool call arguments are not text")
	}
	var v any
	if err := jsonv.Decode([]byte(s), &v); err != nil {
		return nil, err
	}
	return v, nil
}

// geminiContents builds the API contents behind the system prompt.
func geminiContents(messages []llm.Message) ([]map[string]any, error) {
	found := make([]map[string]any, 0, len(messages))
	asked := map[string]map[string]any{} // tool call id -> functionCall
	for _, message := range messages {
		role, _ := message["role"].(string)
		var parts []map[string]any
		content := message["content"]
		if s, ok := content.(string); ok {
			if s != "" {
				parts = []map[string]any{{"text": s}}
			}
		} else if truthy(content) {
			for _, piece := range mapSlice(content) {
				parts = append(parts, geminiPart(piece))
			}
		}
		if role == "assistant" {
			calls := mapSlice(message["tool_calls"])
			for _, call := range calls {
				function := asMap(call["function"])
				args, err := geminiArguments(function["arguments"])
				if err != nil {
					return nil, err
				}
				parts = append(parts, map[string]any{
					"functionCall": map[string]any{"name": function["name"], "args": args},
				})
			}
			role = "model"
			if extras := asMap(message["_extras"]); extras != nil {
				if kept := extras[geminiKEPT]; truthy(kept) {
					if keptParts := mapSlice(kept); len(keptParts) > 0 {
						parts = copyMaps(keptParts)
					}
				}
			}
			var functionCalls []map[string]any
			for _, piece := range parts {
				if fc, ok := piece["functionCall"].(map[string]any); ok && fc != nil {
					functionCalls = append(functionCalls, fc)
				}
			}
			count := len(calls)
			if len(functionCalls) < count {
				count = len(functionCalls)
			}
			for i := 0; i < count; i++ {
				id, ok := calls[i]["id"].(string)
				if !ok {
					id = config.String(calls[i]["id"])
				}
				asked[id] = functionCalls[i]
			}
		}
		if role == "tool" {
			callID, _ := message["tool_call_id"].(string)
			fc, ok := asked[callID]
			if !ok {
				return nil, fmt.Errorf("unknown tool call id: %v", message["tool_call_id"])
			}
			call := map[string]any{}
			for key, value := range fc {
				if key != "args" {
					call[key] = value
				}
			}
			output := message["content"]
			if !truthy(output) {
				output = ""
			}
			call["response"] = map[string]any{"output": output}
			role = "user"
			parts = []map[string]any{{"functionResponse": call}}
		}
		if role == "system" || len(parts) == 0 {
			continue
		}
		if len(found) > 0 {
			if lastRole, _ := found[len(found)-1]["role"].(string); lastRole == role {
				existing := mapSlice(found[len(found)-1]["parts"])
				combined := make([]map[string]any, 0, len(existing)+len(parts))
				combined = append(combined, existing...)
				combined = append(combined, parts...)
				found[len(found)-1]["parts"] = combined
				continue
			}
		}
		found = append(found, map[string]any{"role": role, "parts": parts})
	}
	return found, nil
}

func geminiGenerate(ctx context.Context, p *llm.Provider, model string, messages []llm.Message, onText func(string), tools []map[string]any) (llm.Message, error) {
	clearUsage()
	system := systemPrompt(messages)
	contents, err := geminiContents(messages)
	if err != nil {
		return nil, err
	}
	asked := map[string]any{"contents": contents}
	if system != "" {
		asked["systemInstruction"] = map[string]any{
			"parts": []map[string]any{{"text": system}},
		}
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
				"name":                 function["name"],
				"description":          description,
				"parametersJsonSchema": function["parameters"],
			})
		}
		asked["tools"] = []map[string]any{{"functionDeclarations": declared}}
	}
	body := make(map[string]any, len(asked)+len(p.Body))
	for key, value := range asked {
		body[key] = value
	}
	for key, value := range p.Body {
		body[key] = value
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	path := fmt.Sprintf("/models/%s:streamGenerateContent?alt=sse", model)
	events, errs := llm.Events(runCtx, p, path, body)
	reply := llm.Message{"role": "assistant", "content": ""}
	var parts []map[string]any
	var thoughts strings.Builder
	for event := range events {
		if rawError, ok := event["error"]; ok && truthy(rawError) {
			errObj := asMap(rawError)
			message := fmt.Sprintf("%s: %s", p.Name, eventErrorText(rawError))
			cancel()
			if passingCode(errObj["code"]) {
				return nil, &llm.UnavailableError{Message: message}
			}
			return nil, errors.New(message)
		}
		if feedback := asMap(event["promptFeedback"]); feedback != nil {
			if reason, ok := feedback["blockReason"]; ok && truthy(reason) {
				cancel()
				return nil, fmt.Errorf("%s turned the request down: %s", p.Name, config.String(reason))
			}
		}
		if counted := asMap(event["usageMetadata"]); truthy(counted) {
			sent := asInt(counted["promptTokenCount"])
			total := asInt(counted["totalTokenCount"])
			setUsage(map[string]any{
				"prompt_tokens":     sent,
				"completion_tokens": total - sent,
				"total_tokens":      total,
				"prompt_tokens_details": map[string]any{
					"cached_tokens": asInt(counted["cachedContentTokenCount"]),
				},
			})
		}
		for _, candidate := range mapSlice(event["candidates"]) {
			content := asMap(candidate["content"])
			for _, piece := range mapSlice(content["parts"]) {
				isThought := truthy(piece["thought"])
				text := ""
				if !isThought {
					text, _ = piece["text"].(string)
				} else if s, ok := piece["text"].(string); ok {
					thoughts.WriteString(s)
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
				if rawCall, ok := piece["functionCall"]; ok && truthy(rawCall) {
					call := asMap(rawCall)
					calls := mapSlice(reply["tool_calls"])
					id := ""
					if value, ok := call["id"]; ok && truthy(value) {
						if s, ok := value.(string); ok {
							id = s
						} else {
							id = config.String(value)
						}
					}
					if id == "" {
						id = fmt.Sprintf("call_%d", len(calls)+1)
					}
					args := call["args"]
					if !truthy(args) {
						args = map[string]any{}
					}
					encoded, err := jsonv.Marshal(args)
					if err != nil {
						cancel()
						return nil, err
					}
					calls = append(calls, map[string]any{
						"id":   id,
						"type": "function",
						"function": map[string]any{
							"name":      call["name"],
							"arguments": string(encoded),
						},
					})
					reply["tool_calls"] = calls
				}
				if len(parts) > 0 && isTextOnlyPiece(piece) && isTextOnlyPiece(parts[len(parts)-1]) {
					last := parts[len(parts)-1]
					previous, _ := last["text"].(string)
					pieceText, _ := piece["text"].(string)
					last["text"] = previous + pieceText
					continue
				}
				if !isThought {
					parts = append(parts, piece)
				}
			}
		}
	}
	if err := <-errs; err != nil {
		return nil, err
	}
	hasSignature := false
	for _, piece := range parts {
		if _, ok := piece["thoughtSignature"]; ok {
			hasSignature = true
			break
		}
	}
	if hasSignature {
		reply["_extras"] = map[string]any{geminiKEPT: parts}
	}
	return thought(reply, thoughts.String()), nil
}

// isTextOnlyPiece reports whether a part holds only a text field.
func isTextOnlyPiece(piece map[string]any) bool {
	if len(piece) != 1 {
		return false
	}
	_, ok := piece["text"]
	return ok
}
