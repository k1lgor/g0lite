package llm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
)

var textFields = [...]string{"reasoning_content", "reasoning", "reasoning_text"}

var (
	rejectedMu     sync.Mutex
	rejectedFields = map[string]map[string]bool{} // route -> optional features the provider refused
	answeredRe     = regexp.MustCompile(`answered (400|422):`)
	rejectedRe     = regexp.MustCompile(`(?i)unknown|unsupported|not (supported|allowed|permitted)|unrecognized|unexpected|extra_forbidden`)
)

// Plain returns the messages without their `_extras`, which belong to
// extensions and are never sent to a provider.
func Plain(messages []Message) []Message {
	out := make([]Message, len(messages))
	for i, message := range messages {
		plain := make(Message, len(message))
		for key, value := range message {
			if key != "_extras" {
				plain[key] = value
			}
		}
		out[i] = plain
	}
	return out
}

// CacheBreakpoints reports whether a route needs explicit prompt cache
// breakpoints, matching the provider's model patterns.
func CacheBreakpoints(p *Provider, model string) bool {
	value, err := cacheBreakpointsCall(p, model)
	if err != nil {
		return false
	}
	return value
}

func cacheBreakpointsCall(p *Provider, model string) (bool, error) {
	res, err := hook.Do("extensions.llm.cache_breakpoints", []any{p, model}, func(c *hook.Call) error {
		provider := p
		if len(c.Args) > 0 {
			if x, ok := c.Args[0].(*Provider); ok && x != nil {
				provider = x
			}
		}
		name := model
		if len(c.Args) > 1 {
			if s, ok := c.Args[1].(string); ok {
				name = s
			}
		}
		c.SetResult(cacheBreakpointsImpl(provider, name))
		return nil
	})
	if err != nil {
		return false, err
	}
	value, _ := res.(bool)
	return value, nil
}

func cacheBreakpointsImpl(p *Provider, model string) bool {
	if p == nil {
		return false
	}
	for _, pattern := range p.CacheBreakpoints {
		if fnmatchCase(model, pattern) {
			return true
		}
	}
	return false
}

// MarkCache puts ephemeral cache_control on the last tool, last system or
// developer text and last conversation text, on request copies only.
func MarkCache(p *Provider, model string, body map[string]any) {
	_ = markCacheCall(p, model, body)
}

func markCacheCall(p *Provider, model string, body map[string]any) error {
	_, err := hook.Do("extensions.llm.mark_cache", []any{p, model, body}, func(c *hook.Call) error {
		target := body
		if len(c.Args) > 2 {
			if m, ok := c.Args[2].(map[string]any); ok {
				target = m
			}
		}
		markCacheImpl(target)
		return nil
	})
	return err
}

func markCacheImpl(body map[string]any) {
	if body == nil {
		return
	}
	mark := map[string]any{"cache_control": map[string]any{"type": "ephemeral"}}
	if rawTools, ok := body["tools"]; ok {
		if tools, ok := toMapSlice(rawTools); ok && len(tools) > 0 {
			updated := append([]map[string]any(nil), tools...)
			updated[len(updated)-1] = overlay(mark, tools[len(tools)-1])
			body["tools"] = keepingSliceKind(rawTools, updated)
		}
	}
	msgsRaw, ok := body["messages"]
	if !ok {
		return
	}
	messages, ok := toMapSlice(msgsRaw)
	if !ok {
		return
	}
	copies := make([]map[string]any, len(messages))
	for i, message := range messages {
		if message == nil {
			continue
		}
		copied := make(map[string]any, len(message))
		for key, value := range message {
			copied[key] = value
		}
		copies[i] = copied
	}
	messages = copies
	body["messages"] = keepingSliceKind(msgsRaw, copies)
	markedSystem, markedOther := false, false
	for i := len(messages) - 1; i >= 0; i-- {
		message := messages[i]
		if message == nil {
			continue
		}
		role, _ := message["role"].(string)
		system := role == "system" || role == "developer"
		if (system && markedSystem) || (!system && markedOther) {
			continue
		}
		rawContent := message["content"]
		var parts []map[string]any
		var original any
		switch content := rawContent.(type) {
		case string:
			if content != "" {
				parts = []map[string]any{{"type": "text", "text": content}}
			}
		case []map[string]any:
			parts = append([]map[string]any(nil), content...)
			original = content
		case []any:
			if converted, ok := toMapSlice(content); ok {
				parts = converted
				original = content
			}
		}
		for j := len(parts) - 1; j >= 0; j-- {
			part := parts[j]
			if part == nil {
				continue
			}
			if kind, _ := part["type"].(string); kind == "text" && truthy(part["text"]) {
				parts[j] = overlay(mark, part)
				if original != nil {
					message["content"] = keepingSliceKind(original, parts)
				} else {
					message["content"] = parts
				}
				if system {
					markedSystem = true
				} else {
					markedOther = true
				}
				break
			}
		}
		if markedSystem && markedOther {
			break
		}
	}
}

func overlay(mark, item map[string]any) map[string]any {
	out := make(map[string]any, len(mark)+len(item))
	for key, value := range mark {
		out[key] = value
	}
	for key, value := range item {
		out[key] = value
	}
	return out
}

// Replay restores reasoning on request copies for assistant messages from the
// same route, and returns the names of the fields sent.
func Replay(ctx context.Context, messages []Message, outgoing []Message, route string) map[string]bool {
	sent, err := replayCall(ctx, messages, outgoing, route)
	if err != nil {
		return map[string]bool{}
	}
	return sent
}

func replayCall(ctx context.Context, messages []Message, outgoing []Message, route string) (map[string]bool, error) {
	_ = ctx
	res, err := hook.Do("extensions.llm.replay", []any{messages, outgoing, route}, func(c *hook.Call) error {
		msgs := messages
		if len(c.Args) > 0 {
			if x, ok := c.Args[0].([]Message); ok {
				msgs = x
			}
		}
		out := outgoing
		if len(c.Args) > 1 {
			if x, ok := c.Args[1].([]Message); ok {
				out = x
			}
		}
		r := route
		if len(c.Args) > 2 {
			if s, ok := c.Args[2].(string); ok {
				r = s
			}
		}
		c.SetResult(replayImpl(msgs, out, r))
		return nil
	})
	if err != nil {
		return nil, err
	}
	if sent, ok := res.(map[string]bool); ok {
		return sent, nil
	}
	if raw, ok := res.(map[string]any); ok {
		sent := make(map[string]bool, len(raw))
		for field, value := range raw {
			if truthy(value) {
				sent[field] = true
			}
		}
		return sent, nil
	}
	return map[string]bool{}, nil
}

func replayImpl(messages, outgoing []Message, route string) map[string]bool {
	sent := map[string]bool{}
	count := len(messages)
	if len(outgoing) < count {
		count = len(outgoing)
	}
	for i := 0; i < count; i++ {
		message, target := messages[i], outgoing[i]
		if message == nil || target == nil {
			continue
		}
		if role, _ := message["role"].(string); role != "assistant" {
			continue
		}
		extra, ok := message["_extras"].(map[string]any)
		if !ok {
			continue
		}
		if r, ok := extra["llm.route"].(string); !ok || r != route {
			continue
		}
		pair, ok := extra["llm.replay"].([]any)
		if !ok || len(pair) < 2 {
			continue
		}
		field, ok := pair[0].(string)
		if !ok || field == "" {
			continue
		}
		value := pair[1]
		if value == nil {
			reasoning, exists := extra["llm.reasoning"]
			if !exists {
				continue
			}
			value = reasoning
		}
		target[field] = value
		sent[field] = true
	}
	return sent
}

var joinedDetailKeys = map[string]bool{
	"text":      true,
	"summary":   true,
	"signature": true,
	"data":      true,
}

// appendDetail joins streamed reasoning blocks, including signatures that
// arrive after their text.
func appendDetail(details []map[string]any, piece map[string]any) []map[string]any {
	if len(piece) == 0 {
		return details
	}
	var last map[string]any
	if len(details) > 0 {
		last = details[len(details)-1]
	}
	if last != nil && len(last) > 0 {
		if pieceIndex, hasIndex := piece["index"]; hasIndex {
			if !sameValue(last["index"], pieceIndex) {
				last = nil
				for _, detail := range details {
					if detail == nil {
						continue
					}
					if sameValue(detail["index"], pieceIndex) {
						last = detail
						break
					}
				}
			}
		}
	}
	mismatch := last == nil || len(last) == 0
	if !mismatch {
		for _, key := range [...]string{"type", "id"} {
			old, oldHas := last[key]
			next, nextHas := piece[key]
			if oldHas && nextHas && !sameValue(old, next) {
				mismatch = true
				break
			}
		}
	}
	if mismatch {
		copied := make(map[string]any, len(piece))
		for key, value := range piece {
			copied[key] = value
		}
		return append(details, copied)
	}
	for key, value := range piece {
		if joinedDetailKeys[key] {
			if text, ok := value.(string); ok {
				previous, _ := last[key].(string)
				value = previous + text
			}
		}
		if value != nil {
			last[key] = value
		}
	}
	return details
}

// routeHash fingerprints provider name, endpoint and model without keeping a
// possibly private URL in the conversation. The JSON separators match Python's
// json.dumps defaults (`["name", "url", "model"]`).
func routeHash(name, url, model string) string {
	parts := make([]string, 0, 3)
	for _, value := range [...]string{name, url, model} {
		encoded, _ := jsonv.Marshal(value)
		parts = append(parts, string(encoded))
	}
	sum := sha256.Sum256([]byte("[" + strings.Join(parts, ", ") + "]"))
	return hex.EncodeToString(sum[:])
}

func sameValue(a, b any) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	af, aok := jsonv.AsFloat(a)
	bf, bok := jsonv.AsFloat(b)
	return aok && bok && af == bf
}

func exactIndex(value any) (int, bool) {
	switch v := value.(type) {
	case json.Number:
		i, err := v.Int64()
		return int(i), err == nil
	case int:
		return v, true
	case int32:
		return int(v), true
	case int64:
		return int(v), true
	case float32:
		f := float64(v)
		if !math.IsNaN(f) && !math.IsInf(f, 0) && math.Trunc(f) == f {
			return int(f), true
		}
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) && math.Trunc(v) == v {
			return int(v), true
		}
	}
	return 0, false
}

func passingCodeValue(value any) bool {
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
		if !math.IsNaN(code) && !math.IsInf(code, 0) && math.Trunc(code) == code {
			i := int64(code)
			return i == 408 || i == 429 || i >= 500
		}
		return code == 408 || code == 429
	}
	return false
}

func streamEventError(p *Provider, value any) error {
	message := fmt.Sprintf("%s: %s", p.Name, eventErrorText(value))
	if object, ok := value.(map[string]any); ok && passingCodeValue(object["code"]) {
		return &UnavailableError{Message: message}
	}
	return errors.New(message)
}

func eventErrorText(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	if encoded, err := jsonv.Marshal(value); err == nil {
		return string(encoded)
	}
	return fmt.Sprint(value)
}

// ChatEvents streams /chat/completions, retrying only an explicit pre-stream
// 400/422 rejection of cache_control or replay fields, keeping other features.
// The events channel closes when the stream ends; any error is delivered on
// the error channel (buffered, closed after events).
func ChatEvents(ctx context.Context, p *Provider, messages []Message, body map[string]any, route string) (<-chan Message, <-chan error) {
	out := make(chan Message)
	errs := make(chan error, 1)
	go func() {
		defer close(errs)
		defer close(out)
		if err := runChatEvents(ctx, p, messages, body, route, out); err != nil {
			errs <- err
		}
	}()
	return out, errs
}

func runChatEvents(ctx context.Context, p *Provider, messages []Message, body map[string]any, route string, out chan<- Message) error {
	if body == nil {
		body = map[string]any{}
	}
	_, hasMessages := body["messages"]
	_, hasCacheControl := body["cache_control"]
	model := config.String(body["model"])
	cache := false
	if !hasMessages && !hasCacheControl {
		value, err := cacheBreakpointsCall(p, model)
		if err != nil {
			return err
		}
		cache = value
	}
	rejected := snapshotRejected(route)
	for {
		request := make(map[string]any, len(body)+1)
		for key, value := range body {
			request[key] = value
		}
		sent := map[string]bool{}
		if !hasMessages {
			request["messages"] = Plain(messages)
			if cache && !rejected["cache_control"] {
				if err := markCacheCall(p, model, request); err != nil {
					return err
				}
			}
			if !rejected["replay"] {
				if outgoing, ok := toMapSlice(request["messages"]); ok {
					fields, err := replayCall(ctx, messages, outgoing, route)
					if err != nil {
						return err
					}
					sent = fields
				}
			}
		}
		started := false
		streamErr := forwardEvents(ctx, p, request, out, &started)
		if streamErr != nil {
			text := streamErr.Error()
			if started || !answeredRe.MatchString(text) || !rejectedRe.MatchString(text) {
				return streamErr
			}
			if cache && !rejected["cache_control"] && strings.Contains(text, "cache_control") {
				rejected["cache_control"] = true
			} else if sentFieldIn(sent, text) {
				rejected["replay"] = true
			} else {
				return streamErr
			}
			continue
		}
		if len(rejected) > 0 {
			storeRejected(route, rejected)
		}
		return nil
	}
}

func forwardEvents(ctx context.Context, p *Provider, request map[string]any, out chan<- Message, started *bool) error {
	events, errs := Events(ctx, p, "/chat/completions", request)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event, ok := <-events:
			if !ok {
				select {
				case err := <-errs:
					return err
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			*started = true
			select {
			case out <- event:
			case <-ctx.Done():
				return ctx.Err()
			}
		case err, ok := <-errs:
			if !ok {
				return nil
			}
			if err != nil {
				return err
			}
		}
	}
}

func snapshotRejected(route string) map[string]bool {
	rejectedMu.Lock()
	defer rejectedMu.Unlock()
	out := map[string]bool{}
	for feature, refused := range rejectedFields[route] {
		if refused {
			out[feature] = true
		}
	}
	return out
}

func storeRejected(route string, rejected map[string]bool) {
	copied := make(map[string]bool, len(rejected))
	for feature, refused := range rejected {
		if refused {
			copied[feature] = true
		}
	}
	rejectedMu.Lock()
	rejectedFields[route] = copied
	rejectedMu.Unlock()
}

func sentFieldIn(sent map[string]bool, text string) bool {
	for field := range sent {
		if hasWord(text, field) {
			return true
		}
	}
	return false
}

// ChatCompletions sends POST /chat/completions, streamed, and assembles the
// assistant's message.
func ChatCompletions(ctx context.Context, p *Provider, model string, messages []Message, onText func(string), tools []map[string]any) (Message, error) {
	if p == nil {
		return nil, errors.New("no provider")
	}
	clearUsage()
	body := map[string]any{
		"model":          model,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	for key, value := range p.Body {
		body[key] = value
	}
	modelValue := model
	if value, ok := body["model"]; ok {
		modelValue = config.String(value)
	}
	route := routeHash(p.Name, p.URL, modelValue)
	reply := Message{"role": "assistant", "content": ""}
	var reasoning, field, opaque string
	var details []map[string]any
	var calls []map[string]any
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	events, errs := ChatEvents(runCtx, p, messages, body, route)
	for event := range events {
		if errorValue, ok := event["error"]; ok && truthy(errorValue) {
			cancel()
			return nil, streamEventError(p, errorValue)
		}
		if update, ok := event["usage"].(map[string]any); ok && len(update) > 0 {
			mergeUsage(update)
		}
		choices, _ := toMapSlice(event["choices"])
		for _, choice := range choices {
			if choice == nil {
				continue
			}
			delta, _ := choice["delta"].(map[string]any)
			if delta == nil {
				continue
			}
			text, _ := delta["content"].(string)
			for _, name := range textFields {
				if piece, ok := delta[name].(string); ok && piece != "" {
					if field == "" {
						field = name
					}
					reasoning += piece
					break
				}
			}
			if pieces, ok := toMapSlice(delta["reasoning_details"]); ok {
				for _, piece := range pieces {
					if piece != nil && len(piece) > 0 {
						details = appendDetail(details, piece)
					}
				}
			}
			if piece, ok := delta["reasoning_opaque"].(string); ok {
				opaque += piece
			}
			current, _ := reply["content"].(string)
			if current == "" {
				text = strings.TrimLeftFunc(text, unicode.IsSpace)
			}
			if text != "" {
				reply["content"] = current + text
				if onText != nil {
					onText(text)
				}
			}
			if rawCalls, ok := delta["tool_calls"]; ok && truthy(rawCalls) {
				pieces, _ := toMapSlice(rawCalls)
				for _, piece := range pieces {
					if piece == nil {
						continue
					}
					Calling()
					index, hasIndex := exactIndex(piece["index"])
					if !hasIndex {
						index = len(calls)
					}
					if index >= len(calls) {
						calls = append(calls, emptyCall())
					}
					at := index
					if at < 0 {
						if len(calls) == 0 {
							calls = append(calls, emptyCall())
						}
						at = len(calls) + at
						if at < 0 {
							at = 0
						}
					}
					if at >= len(calls) {
						at = len(calls) - 1
					}
					call := calls[at]
					function, _ := piece["function"].(map[string]any)
					id, _ := call["id"].(string)
					if given, ok := piece["id"].(string); ok && given != "" {
						id = given
					}
					if id == "" {
						id = fmt.Sprintf("call_%d", len(calls))
					}
					call["id"] = id
					fields, _ := call["function"].(map[string]any)
					if fields == nil {
						fields = map[string]any{"name": "", "arguments": ""}
						call["function"] = fields
					}
					name, _ := fields["name"].(string)
					if pieceName, ok := function["name"].(string); ok {
						name += pieceName
					}
					fields["name"] = name
					arguments, _ := fields["arguments"].(string)
					if pieceArgs, ok := function["arguments"].(string); ok {
						arguments += pieceArgs
					}
					fields["arguments"] = arguments
				}
			}
		}
	}
	if err := <-errs; err != nil {
		return nil, err
	}
	if len(calls) > 0 {
		reply["tool_calls"] = calls
	}
	if len(details) > 0 || opaque != "" || field != "" {
		keptField := field
		var keptValue any
		if len(details) > 0 {
			keptField = "reasoning_details"
			keptValue = details
		} else if opaque != "" {
			keptField = "reasoning_opaque"
			keptValue = opaque
		}
		extras := map[string]any{
			"llm.route":  route,
			"llm.replay": []any{keptField, keptValue},
		}
		if reasoning != "" {
			extras["llm.reasoning"] = reasoning
		}
		reply["_extras"] = extras
	}
	return reply, nil
}

func emptyCall() map[string]any {
	return map[string]any{
		"id":       "",
		"type":     "function",
		"function": map[string]any{"name": "", "arguments": ""},
	}
}
