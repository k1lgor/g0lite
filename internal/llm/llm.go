// Package llm speaks to language model providers over chat completions and
// exposes providers from the config, streaming events, reasoning replay,
// prompt cache breakpoints and patient retries.
//
// Hook targets (args -> result):
//
//	extensions.llm.providers         [] -> map[string]*Provider
//	extensions.llm.current           [] -> []any{*Provider, string}
//	extensions.llm.auth              [provider] -> map[string]string
//	extensions.llm.fetch             [provider, path, body] -> *http.Response
//	extensions.llm.models            [provider] -> []string
//	extensions.llm.stream            [text] -> (a result skips the default write)
//	extensions.llm.calling           [] -> none
//	extensions.llm.complete          [messages, onText, tools] -> Message
//	extensions.llm.waiting           [error] -> (a result skips the default write)
//	extensions.llm.pace              [error, tries, since] -> float64
//	extensions.llm.cache_breakpoints [provider, model] -> bool
//	extensions.llm.mark_cache        [provider, model, body] -> (mutates body)
//	extensions.llm.replay            [messages, outgoing, route] -> map[string]bool
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strings"
	"sync"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
)

// Message is a chat-completions message, a plain dict such as
// {"role": "user", "content": "hi"}. `_extras` holds what extensions keep.
type Message = map[string]any

// Provider is one model provider from the config.
type Provider struct {
	Name             string
	URL              string
	Key              string
	API              string
	Title            string
	Description      string
	Placement        string
	Body             map[string]any
	Headers          map[string]string
	Ask              []string
	CacheBreakpoints []string
	Extras           map[string]any
}

// APIFunc talks to a provider and returns the assistant's message.
type APIFunc func(ctx context.Context, p *Provider, model string, messages []Message, onText func(string), tools []map[string]any) (Message, error)

// Presets holds provider defaults registered by bundled plugins.
var Presets = map[string]map[string]any{}

// APIs maps a provider's api name to its implementation.
var APIs = map[string]APIFunc{"chat": ChatCompletions}

// Usage holds the token counts reported with the last reply; reset each request.
var Usage = map[string]any{}

var (
	usageMu   sync.Mutex
	nonWordRe = regexp.MustCompile(`\W`)
)

// UnavailableError marks a failure that may go away with another try: no
// connection, a timeout, a rate limit, or a server error.
type UnavailableError struct {
	Message string
}

func (e UnavailableError) Error() string { return e.Message }

// IsUnavailable reports whether err is one another try can get past.
func IsUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if err == context.Canceled || errors.Is(err, context.Canceled) {
		return false
	}
	if err == context.DeadlineExceeded {
		return false
	}
	var pointer *UnavailableError
	if errors.As(err, &pointer) {
		return true
	}
	var value UnavailableError
	if errors.As(err, &value) {
		return true
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

// Providers returns the providers by name from `providers` in the config,
// with plugin presets supplying defaults (the user's settings win, nested
// fields included).
func Providers() (map[string]*Provider, error) {
	res, err := hook.Do("extensions.llm.providers", nil, func(c *hook.Call) error {
		found, err := providersImpl()
		if err != nil {
			return err
		}
		c.SetResult(found)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if found, ok := res.(map[string]*Provider); ok {
		return found, nil
	}
	return nil, fmt.Errorf("extensions.llm.providers returned %T", res)
}

func providerConfigs(settings map[string]any) (map[string]any, error) {
	base := make(map[string]any, len(Presets))
	for name, values := range Presets {
		base[name] = jsonv.DeepCopy(values)
	}
	raw, ok := settings["providers"]
	if !ok || raw == nil {
		return base, nil
	}
	user, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("providers must be an object")
	}
	config.Merge(base, jsonv.DeepCopy(user))
	return base, nil
}

func providersImpl() (map[string]*Provider, error) {
	settings, err := config.Load()
	if err != nil {
		return nil, err
	}
	configs, err := providerConfigs(settings)
	if err != nil {
		return nil, err
	}
	found := make(map[string]*Provider, len(configs))
	for name, raw := range configs {
		values, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("provider %s is not an object", name)
		}
		urlValue, hasURL := values["url"]
		if !hasURL {
			return nil, fmt.Errorf("provider %s has no url", name)
		}
		key := "$" + strings.ToUpper(nonWordRe.ReplaceAllString(name, "_")) + "_API_KEY"
		if value, ok := values["key"]; ok {
			key = config.String(value)
		}
		api := "chat"
		if value, ok := values["api"]; ok {
			api = config.String(value)
		}
		title := name
		if value, ok := values["title"]; ok && value != nil {
			title = config.String(value)
		}
		description := ""
		if value, ok := values["description"]; ok && value != nil {
			description = config.String(value)
		}
		placement := ""
		if value, ok := values["placement"]; ok && value != nil {
			placement = config.String(value)
		}
		found[name] = &Provider{
			Name:             name,
			URL:              config.String(urlValue),
			Key:              key,
			API:              api,
			Title:            title,
			Description:      description,
			Placement:        placement,
			Body:             mapBody(values["body"]),
			Headers:          stringMap(values["headers"]),
			Ask:              stringSlice(values["ask"]),
			CacheBreakpoints: stringSlice(values["cache_breakpoints"]),
			Extras:           map[string]any{},
		}
	}
	return found, nil
}

func mapBody(value any) map[string]any {
	if object, ok := value.(map[string]any); ok {
		return jsonv.DeepCopy(object)
	}
	return map[string]any{}
}

func stringMap(value any) map[string]string {
	out := map[string]string{}
	switch headers := value.(type) {
	case map[string]any:
		for name, v := range headers {
			out[name] = config.String(v)
		}
	case map[string]string:
		for name, v := range headers {
			out[name] = v
		}
	}
	return out
}

func stringSlice(value any) []string {
	out := make([]string, 0)
	switch list := value.(type) {
	case []string:
		out = append(out, list...)
	case []any:
		for _, item := range list {
			if s, ok := item.(string); ok {
				out = append(out, s)
			} else if item != nil {
				out = append(out, config.String(item))
			}
		}
	}
	return out
}

// Current returns the provider and model named by `provider` and `model` in
// the config, with the model's body merged over the provider's.
func Current() (*Provider, string, error) {
	res, err := hook.Do("extensions.llm.current", nil, func(c *hook.Call) error {
		provider, model, err := currentImpl()
		if err != nil {
			return err
		}
		c.SetResult([]any{provider, model})
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	if pair, ok := res.([]any); ok && len(pair) >= 2 {
		if provider, ok := pair[0].(*Provider); ok && provider != nil {
			if model, ok := pair[1].(string); ok {
				return provider, model, nil
			}
		}
	}
	return nil, "", errors.New("extensions.llm.current returned an invalid result")
}

func currentImpl() (*Provider, string, error) {
	settings, err := config.Load()
	if err != nil {
		return nil, "", err
	}
	known, err := Providers()
	if err != nil {
		return nil, "", err
	}
	name, _ := settings["provider"].(string)
	model, _ := settings["model"].(string)
	provider, ok := known[name]
	if !ok || model == "" {
		return nil, "", errors.New("No model is set. Run /model to choose one.")
	}
	configs, err := providerConfigs(settings)
	if err != nil {
		return nil, "", err
	}
	body := map[string]any{}
	if provider.Body != nil {
		body = jsonv.DeepCopy(provider.Body)
	}
	if raw, ok := configs[provider.Name].(map[string]any); ok {
		if models, ok := raw["models"].(map[string]any); ok {
			if entry, ok := models[model].(map[string]any); ok {
				if own, ok := entry["body"].(map[string]any); ok {
					body = mergeBody(body, jsonv.DeepCopy(own))
				}
			}
		}
	}
	current := *provider
	current.Body = sent(body)
	return &current, model, nil
}

// Auth returns the headers carrying the provider's key: a bearer token, or
// none without a key.
func Auth(p *Provider) map[string]string {
	headers, err := authCall(p)
	if err != nil {
		return map[string]string{}
	}
	return headers
}

func authCall(p *Provider) (map[string]string, error) {
	res, err := hook.Do("extensions.llm.auth", []any{p}, func(c *hook.Call) error {
		provider := p
		if len(c.Args) > 0 {
			if x, ok := c.Args[0].(*Provider); ok && x != nil {
				provider = x
			}
		}
		c.SetResult(authImpl(provider))
		return nil
	})
	if err != nil {
		return nil, err
	}
	if headers, ok := res.(map[string]string); ok {
		return headers, nil
	}
	if raw, ok := res.(map[string]any); ok {
		headers := make(map[string]string, len(raw))
		for name, value := range raw {
			headers[name] = config.String(value)
		}
		return headers, nil
	}
	return map[string]string{}, nil
}

func authImpl(p *Provider) map[string]string {
	if p == nil {
		return map[string]string{}
	}
	key := config.Resolve(p.Key)
	if key != "" {
		return map[string]string{"Authorization": "Bearer " + key}
	}
	return map[string]string{}
}

func clearUsage() {
	usageMu.Lock()
	clear(Usage)
	usageMu.Unlock()
}

func mergeUsage(update map[string]any) {
	usageMu.Lock()
	for key, value := range update {
		Usage[key] = value
	}
	usageMu.Unlock()
}

// truthy mirrors Python truthiness for JSON-like values.
func truthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case json.Number:
		f, err := v.Float64()
		return err != nil || f != 0
	case int:
		return v != 0
	case int64:
		return v != 0
	case float64:
		return v != 0
	case []any:
		return len(v) > 0
	case []map[string]any:
		return len(v) > 0
	case []string:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}
