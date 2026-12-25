package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/k1lgor/g0lite/internal/agent"
	"github.com/k1lgor/g0lite/internal/assets"
	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/kernel"
	"github.com/k1lgor/g0lite/internal/steer"
	"github.com/k1lgor/g0lite/internal/wait"
)

var bootOnce sync.Once

func TestMessageFlowWithMockProvider(t *testing.T) {
	var mu sync.Mutex
	var requests []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			requests = append(requests, body)
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hello from Go!\"}}]}\n\n")
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{}}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":4,\"total_tokens\":14}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	t.Setenv("USERPROFILE", userHome)
	t.Setenv("G0LITE_SESSION", "")
	cwd := filepath.Join(userHome, "work")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	oldWD, _ := os.Getwd()
	if err := os.Chdir(cwd); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })

	instance := filepath.Join(userHome, ".g0lite")
	appRoot := filepath.Join(instance, "app")
	if err := assets.Materialize(appRoot); err != nil {
		t.Fatal(err)
	}
	config.SetDirs(instance, appRoot)
	config.ResetState()
	chat.Reset()
	agent.Reset()
	steer.Reset()
	wait.Reset()
	t.Cleanup(func() {
		chat.End()
		config.ResetState()
	})

	cfg := map[string]any{
		"provider": "mock",
		"model":    "mock-model",
		"providers": map[string]any{
			"mock": map[string]any{"url": srv.URL + "/v1", "key": "", "api": "chat", "title": "Mock"},
		},
	}
	data, _ := json.Marshal(cfg)
	if err := config.Write(filepath.Join(config.Personal(""), "config.json"), string(data)); err != nil {
		t.Fatal(err)
	}

	// Capture ui output.
	outFile, err := os.CreateTemp(t.TempDir(), "out-*")
	if err != nil {
		t.Fatal(err)
	}
	oldOut := os.Stdout
	os.Stdout = outFile
	t.Cleanup(func() { os.Stdout = oldOut })

	bootOnce.Do(func() {
		if err := boot(); err != nil {
			t.Fatalf("boot: %v", err)
		}
	})
	if _, err := chat.New(cwd); err != nil {
		t.Fatalf("chat new: %v", err)
	}
	if err := kernel.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := kernel.AnswerWait(context.Background(), "Say hi", false); err != nil {
		t.Fatalf("answer: %v", err)
	}

	os.Stdout = oldOut
	_ = outFile.Close()
	written, _ := os.ReadFile(outFile.Name())
	out := string(written)
	if !strings.Contains(out, "Hello from Go!") {
		t.Fatalf("stdout missing reply: %q", out)
	}
	if !strings.Contains(out, "mock-model") {
		t.Fatalf("stdout missing progress line: %q", out)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 1 {
		t.Fatalf("requests = %d", len(requests))
	}
	body := requests[0]
	if body["model"] != "mock-model" {
		t.Fatalf("model = %v", body["model"])
	}
	if tools, ok := body["tools"].([]any); !ok || len(tools) == 0 {
		t.Fatalf("tools not sent: %#v", body["tools"])
	}
	msgs, _ := body["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages = %#v", msgs)
	}
	first, _ := msgs[0].(map[string]any)
	if role := first["role"]; role != "system" {
		t.Fatalf("first role = %v", role)
	}
	if !strings.Contains(fmt.Sprint(first["content"]), "g0lite") {
		t.Fatalf("system prompt unexpected: %.100v", first["content"])
	}
	if id := chat.ID(); id == "" {
		t.Fatalf("chat id empty")
	}
	if !chat.Saved() {
		t.Fatalf("chat not saved")
	}
	if _, err := os.Stat(filepath.Join(chat.Dir(), "messages.jsonl")); err != nil {
		t.Fatalf("messages file: %v", err)
	}
}
