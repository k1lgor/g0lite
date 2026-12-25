package providers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/llm"
)

// requestTimeout matches llm's HTTP timeout.
const requestTimeout = 600 * time.Second

var providerHTTP = &http.Client{Timeout: requestTimeout}

// fetch opens a request to a provider through the same extensions.llm.fetch
// hook and with the same headers and errors as llm's own fetch, which is
// unexported. It is used by the provider plugins' models hooks and Anthropic's
// model limit lookup.
func fetch(ctx context.Context, p *llm.Provider, path string, body map[string]any) (*http.Response, error) {
	var bodyArg any
	if body != nil {
		bodyArg = body
	}
	res, err := hook.Do("extensions.llm.fetch", []any{p, path, bodyArg}, func(c *hook.Call) error {
		provider := p
		if len(c.Args) > 0 {
			if x, ok := c.Args[0].(*llm.Provider); ok && x != nil {
				provider = x
			}
		}
		requestPath := path
		if len(c.Args) > 1 {
			if s, ok := c.Args[1].(string); ok {
				requestPath = s
			}
		}
		requestBody := body
		if len(c.Args) > 2 {
			if c.Args[2] == nil {
				requestBody = nil
			} else if m, ok := c.Args[2].(map[string]any); ok {
				requestBody = m
			}
		}
		response, err := doFetch(ctx, provider, requestPath, requestBody)
		if err != nil {
			return err
		}
		c.SetResult(response)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, errors.New("extensions.llm.fetch returned no response")
	}
	response, ok := res.(*http.Response)
	if !ok {
		return nil, fmt.Errorf("extensions.llm.fetch returned %T", res)
	}
	return response, nil
}

func doFetch(ctx context.Context, p *llm.Provider, path string, body map[string]any) (*http.Response, error) {
	if p == nil {
		return nil, errors.New("no provider")
	}
	var payload []byte
	if len(body) > 0 {
		var err error
		payload, err = jsonv.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	address := strings.TrimRight(p.URL, "/") + path
	method := http.MethodGet
	var reader io.Reader
	if payload != nil {
		method = http.MethodPost
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, address, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "g0lite")
	auth := llm.Auth(p)
	for name, value := range auth {
		req.Header.Set(name, value)
	}
	for name, value := range p.Headers {
		req.Header.Set(name, config.Resolve(value))
	}
	resp, err := providerHTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &llm.UnavailableError{Message: fmt.Sprintf("%s cannot be reached at %s: %v", p.Name, p.URL, err)}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		_ = resp.Body.Close()
		text := strings.TrimSpace(strings.ToValidUTF8(string(data), "\uFFFD"))
		message := fmt.Sprintf("%s answered %d: %s", p.Name, resp.StatusCode, text)
		if passingStatus(resp.StatusCode) {
			return nil, &llm.UnavailableError{Message: message}
		}
		return nil, errors.New(message)
	}
	return resp, nil
}
