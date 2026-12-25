// Package jsonv holds JSON helpers that keep numbers exact and output
// readable without Go's default HTML escaping.
package jsonv

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

// Decode parses one JSON value, keeping numbers as json.Number.
func Decode(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec.Decode(v)
}

// ReadObject reads one JSON object from file.
func ReadObject(file string) (map[string]any, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var v any
	if err := Decode(data, &v); err != nil {
		return nil, fmt.Errorf("%s: %v", file, err)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("Expected a JSON object in %s", file)
	}
	return obj, nil
}

// ParseObject parses one JSON object from text, naming source on failure.
func ParseObject(text, source string) (map[string]any, error) {
	var v any
	if err := Decode([]byte(text), &v); err != nil {
		return nil, fmt.Errorf("%s: %v", source, err)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("Expected a JSON object in %s", source)
	}
	return obj, nil
}

// Indent encodes v with two-space indentation like Python's json.dumps(..., indent=2),
// without HTML escaping.
func Indent(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Marshal encodes compact JSON without HTML escaping.
func Marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// String returns compact JSON text.
func String(v any) string {
	b, err := Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// DeepCopy copies a JSON-like value; numbers stay json.Number.
func DeepCopy[T any](v T) T {
	data, err := Marshal(v)
	if err != nil {
		return v
	}
	var out T
	if err := Decode(data, &out); err != nil {
		return v
	}
	return out
}

// DecodeReader decodes JSON keeping numbers exact.
func DecodeReader(r io.Reader, v any) error {
	dec := json.NewDecoder(r)
	dec.UseNumber()
	return dec.Decode(v)
}

// AsInt converts json.Number, float64 or integer kinds to int64.
func AsInt(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i, true
		}
		if f, err := n.Float64(); err == nil {
			return int64(f), true
		}
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		return int64(n), true
	}
	return 0, false
}

// AsFloat converts JSON numbers to float64.
func AsFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}
