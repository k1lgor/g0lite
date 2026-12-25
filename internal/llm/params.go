package llm

import "github.com/k1lgor/g0lite/internal/config"

// sent drops nulls and objects that leave empty, recursively, matching
// params.py: null takes back a value from a config further away.
func sent(body map[string]any) map[string]any {
	found := make(map[string]any, len(body))
	for key, value := range body {
		if value == nil {
			continue
		}
		if object, ok := value.(map[string]any); ok {
			cleaned := sent(object)
			if len(cleaned) == 0 {
				continue
			}
			value = cleaned
		}
		found[key] = value
	}
	return found
}

// mergeBody puts over over base (recursing into maps) and filters the result
// the way a request body is sent.
func mergeBody(base, over map[string]any) map[string]any {
	if base == nil {
		base = map[string]any{}
	}
	config.Merge(base, over)
	return sent(base)
}

// toMapSlice reads a JSON-like slice of objects as []map[string]any.
func toMapSlice(value any) ([]map[string]any, bool) {
	switch list := value.(type) {
	case []map[string]any:
		return list, true
	case []any:
		out := make([]map[string]any, len(list))
		for i, item := range list {
			if item == nil {
				continue
			}
			object, ok := item.(map[string]any)
			if !ok {
				return nil, false
			}
			out[i] = object
		}
		return out, true
	}
	return nil, false
}

// keepingSliceKind stores items in the same slice kind the original content
// had: JSON-decoded content parts ([]any) stay []any.
func keepingSliceKind(original any, items []map[string]any) any {
	if _, ok := original.([]any); ok {
		out := make([]any, len(items))
		for i, item := range items {
			out[i] = item
		}
		return out
	}
	return items
}
