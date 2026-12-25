package llm

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
)

const requestTimeout = 600 * time.Second

var httpClient = &http.Client{Timeout: requestTimeout}

// passing reports whether an HTTP status is one another try can get past.
func passing(code int) bool {
	return code == 408 || code == 429 || code >= 500
}

// fetch opens a request to the provider: a POST when body is non-empty, a GET
// otherwise.
func fetch(ctx context.Context, p *Provider, path string, body map[string]any) (*http.Response, error) {
	var bodyArg any
	if body != nil {
		bodyArg = body
	}
	res, err := hook.Do("extensions.llm.fetch", []any{p, path, bodyArg}, func(c *hook.Call) error {
		provider := p
		if len(c.Args) > 0 {
			if x, ok := c.Args[0].(*Provider); ok && x != nil {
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

func doFetch(ctx context.Context, p *Provider, path string, body map[string]any) (*http.Response, error) {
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
	url := strings.TrimRight(p.URL, "/") + path
	method := http.MethodGet
	var reader io.Reader
	if payload != nil {
		method = http.MethodPost
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "g0lite")
	auth, err := authCall(p)
	if err != nil {
		return nil, err
	}
	for name, value := range auth {
		req.Header.Set(name, value)
	}
	for name, value := range p.Headers {
		req.Header.Set(name, config.Resolve(value))
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &UnavailableError{Message: fmt.Sprintf("%s cannot be reached at %s: %v", p.Name, p.URL, err)}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		_ = resp.Body.Close()
		text := strings.TrimSpace(strings.ToValidUTF8(string(data), "\uFFFD"))
		message := fmt.Sprintf("%s answered %d: %s", p.Name, resp.StatusCode, text)
		if passing(resp.StatusCode) {
			return nil, &UnavailableError{Message: message}
		}
		return nil, errors.New(message)
	}
	return resp, nil
}

// Models lists the model ids a provider offers from its GET /models.
func Models(ctx context.Context, p *Provider) ([]string, error) {
	res, err := hook.Do("extensions.llm.models", []any{p}, func(c *hook.Call) error {
		provider := p
		if len(c.Args) > 0 {
			if x, ok := c.Args[0].(*Provider); ok && x != nil {
				provider = x
			}
		}
		found, err := modelsImpl(ctx, provider)
		if err != nil {
			return err
		}
		c.SetResult(found)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if found, ok := res.([]string); ok {
		return found, nil
	}
	if list, ok := res.([]any); ok {
		found := make([]string, 0, len(list))
		for _, item := range list {
			id, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("extensions.llm.models returned a non-string model")
			}
			found = append(found, id)
		}
		return found, nil
	}
	if res == nil {
		return nil, nil
	}
	return nil, fmt.Errorf("extensions.llm.models returned %T", res)
}

func modelsImpl(ctx context.Context, p *Provider) ([]string, error) {
	resp, err := fetch(ctx, p, "/models", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var payload map[string]any
	if err := jsonv.DecodeReader(resp.Body, &payload); err != nil {
		return nil, err
	}
	data, ok := payload["data"].([]any)
	if !ok {
		return nil, fmt.Errorf("%s: models response has no data", p.Name)
	}
	found := make([]string, 0, len(data))
	for _, item := range data {
		model, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: invalid model entry", p.Name)
		}
		id, ok := model["id"].(string)
		if !ok {
			return nil, fmt.Errorf("%s: model without id", p.Name)
		}
		found = append(found, id)
	}
	sort.Strings(found)
	return found, nil
}

// Events yields the events of a streamed POST (or GET when body is empty) as
// they come. The events channel closes when the stream ends; any error is
// delivered on the error channel (buffered, closed after events).
func Events(ctx context.Context, p *Provider, path string, body map[string]any) (<-chan Message, <-chan error) {
	events := make(chan Message)
	errs := make(chan error, 1)
	go func() {
		defer close(errs)
		defer close(events)
		resp, err := fetch(ctx, p, path, body)
		if err != nil {
			errs <- err
			return
		}
		defer resp.Body.Close()
		reader := bufio.NewReader(resp.Body)
		for {
			line, readErr := reader.ReadString('\n')
			if len(line) > 0 && strings.HasPrefix(line, "data:") {
				payload := line[len("data:"):]
				if strings.TrimSpace(payload) != "[DONE]" {
					var event Message
					if err := jsonv.Decode([]byte(payload), &event); err != nil {
						errs <- err
						return
					}
					if event == nil {
						errs <- errors.New("invalid event: null")
						return
					}
					select {
					case events <- event:
					case <-ctx.Done():
						errs <- ctx.Err()
						return
					}
				}
			}
			if readErr != nil {
				if readErr == io.EOF {
					return
				}
				if ctx.Err() != nil {
					errs <- ctx.Err()
					return
				}
				errs <- &UnavailableError{Message: fmt.Sprintf("%s cannot be reached at %s: %v", p.Name, p.URL, readErr)}
				return
			}
		}
	}()
	return events, errs
}
