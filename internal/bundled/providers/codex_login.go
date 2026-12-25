package providers

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/llm"
)

const (
	codexAuthDefault   = "https://auth.openai.com"
	codexClient        = "app_EMoamEEZ73f0CkXaXp7hrann" // the Codex command line's client id
	codexValid         = 15 * 60                        // seconds a code to sign in with can be used
	codexAccess        = "CODEX_ACCESS_TOKEN"
	codexRefresh       = "CODEX_REFRESH_TOKEN"
	codexSignInMessage = "Not signed in to ChatGPT. Run /provider and choose it again."
	codexTimeoutNote   = "the code is no longer valid. Leave with Esc and choose the provider again"
)

// codexAuth is the auth service base address; a variable so tests can point
// it at a local test server.
var codexAuth = codexAuthDefault

// nowUnix is the clock used for token expiry; replaced in tests.
var nowUnix = func() int64 { return time.Now().Unix() }

// codexHTTP is the client for the auth service: 30 second timeout like the
// original's urlopen timeout.
var codexHTTP = &http.Client{Timeout: 30 * time.Second}

// codexStatusError is an HTTP error answer from the auth service.
type codexStatusError struct {
	Status int
}

func (e *codexStatusError) Error() string {
	text := http.StatusText(e.Status)
	if text == "" {
		text = fmt.Sprintf("status code %d", e.Status)
	}
	return fmt.Sprintf("HTTP Error %d: %s", e.Status, text)
}

func codexStatusOf(err error) (int, bool) {
	var status *codexStatusError
	if errors.As(err, &status) {
		return status.Status, true
	}
	return 0, false
}

// postJSON posts values as JSON or as a form and returns the JSON object.
func postJSON(ctx context.Context, address string, values map[string]any, form bool) (map[string]any, error) {
	var payload io.Reader
	contentType := "application/json"
	if form {
		formValues := url.Values{}
		for key, value := range values {
			formValues.Set(key, config.String(value))
		}
		payload = strings.NewReader(formValues.Encode())
		contentType = "application/x-www-form-urlencoded"
	} else {
		encoded, err := jsonv.Marshal(values)
		if err != nil {
			return nil, err
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, payload)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", "g0lite")
	resp, err := codexHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, &codexStatusError{Status: resp.StatusCode}
	}
	var out map[string]any
	if err := jsonv.DecodeReader(resp.Body, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// codexClaims reads what an access token says: its expiry and account.
func codexClaims(token string) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return nil, errors.New("invalid ChatGPT access token")
	}
	part := parts[1]
	padding := (4 - len(part)%4) % 4
	data, err := base64.URLEncoding.DecodeString(part + strings.Repeat("=", padding))
	if err != nil {
		return nil, err
	}
	var claims map[string]any
	if err := jsonv.Decode(data, &claims); err != nil {
		return nil, err
	}
	if claims == nil {
		return nil, errors.New("invalid ChatGPT access token claims")
	}
	return claims, nil
}

// codexGrant trades a code or a refresh token for new tokens and saves them in
// the .env of the local or global root.
func codexGrant(ctx context.Context, values map[string]any) (string, error) {
	payload := map[string]any{"client_id": codexClient}
	for key, value := range values {
		payload[key] = value
	}
	tokens, err := postJSON(ctx, codexAuth+"/oauth/token", payload, true)
	if err != nil {
		return "", err
	}
	refresh, ok := tokens["refresh_token"].(string)
	if !ok {
		return "", errors.New("the ChatGPT token response has no refresh_token")
	}
	access, ok := tokens["access_token"].(string)
	if !ok {
		return "", errors.New("the ChatGPT token response has no access_token")
	}
	if err := config.SetEnv(codexRefresh, refresh); err != nil {
		return "", err
	}
	if err := config.SetEnv(codexAccess, access); err != nil {
		return "", err
	}
	return access, nil
}

type codexDevice struct {
	deviceAuthID string
	userCode     string
	interval     time.Duration
}

func codexRequestDevice(ctx context.Context) (*codexDevice, error) {
	device, err := postJSON(ctx, codexAuth+"/api/accounts/deviceauth/usercode", map[string]any{"client_id": codexClient}, false)
	if err != nil {
		return nil, err
	}
	authID, ok := device["device_auth_id"].(string)
	if !ok {
		return nil, errors.New("the device code response has no device_auth_id")
	}
	userCode, ok := device["user_code"].(string)
	if !ok {
		return nil, errors.New("the device code response has no user_code")
	}
	var interval int64
	if n, ok := jsonv.AsInt(device["interval"]); ok {
		interval = n
	} else if s, ok := device["interval"].(string); ok {
		parsed, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid device code interval: %v", device["interval"])
		}
		interval = parsed
	} else {
		return nil, errors.New("the device code response has no interval")
	}
	return &codexDevice{deviceAuthID: authID, userCode: userCode, interval: time.Duration(interval) * time.Second}, nil
}

func sleepCtx(ctx context.Context, wait time.Duration) error {
	if wait <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// codexWait polls for the device sign-in to be approved and grants the tokens.
func codexWait(ctx context.Context, device *codexDevice) error {
	until := time.Now().Add(codexValid * time.Second)
	asked := map[string]any{"device_auth_id": device.deviceAuthID, "user_code": device.userCode}
	for {
		if time.Now().After(until) {
			return errors.New(codexTimeoutNote)
		}
		if err := sleepCtx(ctx, device.interval); err != nil {
			return err
		}
		code, err := postJSON(ctx, codexAuth+"/api/accounts/deviceauth/token", asked, false)
		if err != nil {
			if status, ok := codexStatusOf(err); ok && (status == 403 || status == 404) {
				continue
			}
			return err
		}
		authCode, ok := code["authorization_code"].(string)
		if !ok {
			return errors.New("the device token response has no authorization_code")
		}
		verifier, ok := code["code_verifier"].(string)
		if !ok {
			return errors.New("the device token response has no code_verifier")
		}
		_, err = codexGrant(ctx, map[string]any{
			"grant_type":    "authorization_code",
			"redirect_uri":  codexAuth + "/deviceauth/callback",
			"code":          authCode,
			"code_verifier": verifier,
		})
		return err
	}
}

// Login runs the device-code sign-in. show is called once with the address to
// open and the code to enter there; returning false leaves the sign-in as not
// done. Login then polls until the user approves, the code expires after 15
// minutes, ctx is cancelled or the request fails. Tokens are saved in .env
// through config.SetEnv.
func Login(ctx context.Context, show func(url, code string) bool) (bool, error) {
	device, err := codexRequestDevice(ctx)
	if err != nil {
		return false, err
	}
	if show != nil && !show(codexAuth+"/codex/device", device.userCode) {
		return false, nil
	}
	if err := codexWait(ctx, device); err != nil {
		return false, err
	}
	return true, nil
}

// PromptLogin runs the device-code sign-in with an input box dialog. The
// dialog shows the address and code and closes by itself once signed in; Esc
// leaves it and cancels the wait. On failure the dialog closes and the error
// is returned for the caller to show (the Python dialog keeps the error in its
// note until Esc; the Go input box offers no race-free way to update a note
// while it is open). On success it returns true, nil.
func PromptLogin(ctx context.Context) (bool, error) {
	device, err := codexRequestDevice(ctx)
	if err != nil {
		return false, err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	box := &inputbox.Box{
		Label:   fmt.Sprintf("Open %s and enter the code %s", codexAuth+"/codex/device", device.userCode),
		Choices: []inputbox.Choice{},
		Note:    "Waiting for you to sign in...",
	}
	var signed atomic.Bool
	polled := make(chan error, 1)
	go func() {
		err := codexWait(runCtx, device)
		if err == nil {
			signed.Store(true)
		}
		cancel()
		polled <- err
	}()
	_, _, runErr := inputbox.Run(runCtx, box)
	cancel()
	pollErr := <-polled
	if signed.Load() {
		return true, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if pollErr != nil && !errors.Is(pollErr, context.Canceled) {
		return false, pollErr
	}
	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		return false, runErr
	}
	return false, nil
}

// NeedsLogin reports whether the named provider (empty for the current one) is
// served by the codex API and has no CODEX_REFRESH_TOKEN saved in the .env
// files.
func NeedsLogin(name string) bool {
	if name == "" {
		if p, _, err := llm.Current(); err == nil && p != nil {
			name = p.Name
		}
	}
	if name == "" {
		return false
	}
	known, err := llm.Providers()
	if err != nil {
		return false
	}
	p := known[name]
	if p == nil || p.API != "codex" {
		return false
	}
	env, err := config.Env()
	if err != nil {
		return false
	}
	return env[codexRefresh] == ""
}

// codexSignInHook is the @after of extensions.model.choose_provider: choosing
// a codex provider in the dialog signs in, unless the user keeps a sign-in
// that is there.
func codexSignInHook(c *hook.Call) {
	if c.Err != nil {
		return
	}
	name, _ := c.Result.(string)
	if name == "" {
		return
	}
	known, err := llm.Providers()
	if err != nil {
		return
	}
	p := known[name]
	if p == nil || p.API != "codex" {
		return
	}
	if !inputbox.Asking() {
		return
	}
	answer := "again"
	env, err := config.Env()
	if err != nil {
		c.SetError(err)
		return
	}
	if env[codexRefresh] != "" {
		box := &inputbox.Box{
			Label: "Signed in to ChatGPT",
			Choices: []inputbox.Choice{
				{Text: "keep", Description: "Stay signed in"},
				{Text: "again", Description: "Sign in again"},
			},
		}
		picked, ok, err := inputbox.Run(context.Background(), box)
		if err != nil {
			c.SetError(err)
			return
		}
		if !ok || picked == "" {
			c.SetResult(nil)
			return
		}
		answer = picked
	}
	if answer == "again" {
		ok, err := PromptLogin(context.Background())
		if err != nil {
			c.SetError(err)
			return
		}
		if !ok {
			c.SetResult(nil)
		}
	}
}
