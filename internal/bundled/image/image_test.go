package image

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/k1lgor/g0lite/internal/agent"
	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/llm"
)

func setup(t *testing.T) (writes *[]string) {
	t.Helper()
	oldHome, oldRoot := config.Home, config.Root
	home := filepath.Join(t.TempDir(), "home", ".g0lite")
	root := t.TempDir()
	hook.Reset()
	config.ResetState()
	config.SetDirs(home, root)
	agent.Reset()
	chat.Reset()
	Register()
	w := []string{}
	writes = &w
	hook.Before("core.ui.write", -1000, func(c *hook.Call) {
		if s, ok := c.Args[0].(string); ok {
			*writes = append(*writes, s)
		}
		c.SetResult(nil)
	})
	t.Cleanup(func() {
		hook.Reset()
		agent.Reset()
		chat.Reset()
		config.ResetState()
		config.SetDirs(oldHome, oldRoot)
	})
	return writes
}

func TestImageCommandAttachesTextAndPicture(t *testing.T) {
	writes := setup(t)
	dir := t.TempDir()
	data := []byte("\x89PNG\r\n\x1a\nfake")
	file := filepath.Join(dir, "pic.PNG")
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	var attached []map[string]any
	hook.After("extensions.agent.attach", 0, func(c *hook.Call) {
		part, _ := c.Args[0].(map[string]any)
		attached = append(attached, part)
	})
	code, err := imageCommand(`  "pic.PNG"  `)
	if err != nil || code != 0 {
		t.Fatalf("imageCommand = %d, %v", code, err)
	}
	if len(attached) != 2 {
		t.Fatalf("attached %d parts, want 2: %#v", len(attached), attached)
	}
	wantText := map[string]any{"type": "text", "text": "Image pic.PNG:"}
	if !reflect.DeepEqual(attached[0], wantText) {
		t.Fatalf("text part = %#v, want %#v", attached[0], wantText)
	}
	wantURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)
	gotImage, _ := attached[1]["image_url"].(map[string]any)
	if attached[1]["type"] != "image_url" || gotImage["url"] != wantURL {
		t.Fatalf("image part = %#v, want data url %q", attached[1], wantURL)
	}
	if len(*writes) == 0 || (*writes)[len(*writes)-1] != "Attached pic.PNG" {
		t.Fatalf("writes = %#v, want Attached pic.PNG", *writes)
	}
}

func TestImageCommandRejectsNonImages(t *testing.T) {
	setup(t)
	dir := t.TempDir()
	textFile := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(textFile, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".png"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	cases := []struct {
		args string
		want string
	}{
		{"", "Not an image file: "},
		{"missing.png", "Not an image file: missing.png"},
		{"note.txt", "Not an image file: note.txt"},
		{".png", "Not an image file: .png"},
	}
	if pythonSuffix("a/b.PNG") != ".PNG" || pythonSuffix(".png") != "" || pythonSuffix("foo.") != "" || pythonSuffix("x..jpg") != ".jpg" {
		t.Fatal("pythonSuffix does not match pathlib")
	}
	for _, tc := range cases {
		code, err := imageCommand(tc.args)
		if code != 1 || err == nil || err.Error() != tc.want {
			t.Fatalf("imageCommand(%q) = %d, %v; want 1, %q", tc.args, code, err, tc.want)
		}
	}
}

func TestImagePromptSection(t *testing.T) {
	setup(t)
	root := config.Root
	if err := os.MkdirAll(filepath.Join(root, "prompts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "prompts", "image.md"), []byte("See an image.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := hook.Do("extensions.agent.sections", nil, func(c *hook.Call) error {
		c.SetResult(map[string]string{})
		return nil
	})
	if err != nil {
		t.Fatalf("sections: %v", err)
	}
	parts, _ := res.(map[string]string)
	if parts["image"] != "See an image." {
		t.Fatalf("image section = %q, want See an image.", parts["image"])
	}
}

func TestReplaceImagesOnCopiesAndRemovedPlaceholder(t *testing.T) {
	originalParts := []map[string]any{
		{"type": "text", "text": "see"},
		{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AA=="}},
	}
	content := any(originalParts)
	replaced, changed := replaceImages(content)
	if !changed {
		t.Fatal("replaceImages did not report a change")
	}
	out, ok := replaced.([]map[string]any)
	if !ok || len(out) != 2 {
		t.Fatalf("replaced = %#v", replaced)
	}
	if out[0]["type"] != "text" || out[0]["text"] != "see" {
		t.Fatalf("text part changed: %#v", out[0])
	}
	if out[1]["type"] != "text" || out[1]["text"] != REMOVED {
		t.Fatalf("image part = %#v, want REMOVED text", out[1])
	}
	if originalParts[1]["type"] != "image_url" {
		t.Fatalf("original slice mutated: %#v", originalParts)
	}

	mixed := []any{
		map[string]any{"type": "text", "text": "see"},
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "x"}},
	}
	replaced, changed = replaceImages(mixed)
	if !changed {
		t.Fatal("replaceImages on []any did not report a change")
	}
	outAny, ok := replaced.([]any)
	if !ok || len(outAny) != 2 {
		t.Fatalf("replaced []any = %#v", replaced)
	}
	if part := outAny[1].(map[string]any); part["type"] != "text" || part["text"] != REMOVED {
		t.Fatalf("image part in []any = %#v", part)
	}
	if _, changed = replaceImages("plain text"); changed {
		t.Fatal("string content reported a change")
	}
}

func TestPicturedAndRefusalPredicate(t *testing.T) {
	messages := []llm.Message{
		{"role": "user", "content": "no image"},
		{"role": "user", "content": []map[string]any{{"type": "image_url"}}},
		{"role": "assistant", "content": []any{map[string]any{"type": "text"}, map[string]any{"type": "image_url"}}},
	}
	got := pictured(messages)
	if len(got) != 2 {
		t.Fatalf("pictured = %d messages, want 2", len(got))
	}
	if refusal(nil) || !refusal(errors.New("x")) || refusal(llm.UnavailableError{Message: "down"}) || refusal(fmt.Errorf("wrapped: %w", context.Canceled)) {
		t.Fatal("refusal predicate wrong")
	}
}

func imageCount(messages []llm.Message) int {
	n := 0
	for _, message := range messages {
		switch parts := message["content"].(type) {
		case []map[string]any:
			for _, part := range parts {
				if part["type"] == "image_url" {
					n++
				}
			}
		case []any:
			for _, item := range parts {
				if part, ok := item.(map[string]any); ok && part["type"] == "image_url" {
					n++
				}
			}
		}
	}
	return n
}

func userWithImage(text string) llm.Message {
	return llm.Message{"role": "user", "content": []map[string]any{
		{"type": "text", "text": text},
		{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AA=="}},
	}}
}

func TestRefusedRemovesNewerThenOlderAndResends(t *testing.T) {
	writes := setup(t)
	older := userWithImage("older")
	assistant := llm.Message{"role": "assistant", "content": "hi"}
	newer := userWithImage("newer")
	messages := []llm.Message{older, assistant, newer}
	calls := 0
	var counts []int
	got, err := hook.Do("extensions.llm.complete", []any{messages, nil, nil}, func(c *hook.Call) error {
		calls++
		msgs := c.Args[0].([]llm.Message)
		counts = append(counts, imageCount(msgs))
		if calls == 1 {
			return errors.New("refused first")
		}
		if imageCount(msgs) > 0 {
			return errors.New("refused again")
		}
		c.SetResult(llm.Message{"role": "assistant", "content": "ok"})
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if reply := got.(llm.Message); reply["content"] != "ok" {
		t.Fatalf("result = %#v, want ok", got)
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
	wantCounts := []int{2, 1, 0}
	if !reflect.DeepEqual(counts, wantCounts) {
		t.Fatalf("image counts per call = %v, want %v", counts, wantCounts)
	}
	for _, message := range []llm.Message{older, newer} {
		parts := message["content"].([]map[string]any)
		if parts[0]["type"] != "text" || parts[0]["text"] == REMOVED {
			t.Fatalf("non-image part changed: %#v", parts[0])
		}
		if parts[1]["type"] != "text" || parts[1]["text"] != REMOVED {
			t.Fatalf("image part = %#v, want REMOVED", parts[1])
		}
	}
	if len(*writes) != 1 || (*writes)[0] != "The model refused the images of this conversation: 2 removed." {
		t.Fatalf("writes = %#v", *writes)
	}
}

func TestRefusedOnlyNewerWhenEnough(t *testing.T) {
	writes := setup(t)
	older := userWithImage("older")
	assistant := llm.Message{"role": "assistant", "content": "hi"}
	newer := userWithImage("newer")
	messages := []llm.Message{older, assistant, newer}
	calls := 0
	_, err := hook.Do("extensions.llm.complete", []any{messages, nil, nil}, func(c *hook.Call) error {
		calls++
		if calls == 1 {
			return errors.New("too many images")
		}
		c.SetResult(llm.Message{"role": "assistant", "content": "done"})
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	if imageCount([]llm.Message{older}) != 1 {
		t.Fatal("older image was removed though only the newer ones needed to go")
	}
	if imageCount([]llm.Message{newer}) != 0 {
		t.Fatal("newer image was not removed")
	}
	if len(*writes) != 1 || (*writes)[0] != "The model refused the images of this conversation: 1 removed." {
		t.Fatalf("writes = %#v", *writes)
	}
}

func TestRefusedAllImagesRestoresAndKeepsFirstError(t *testing.T) {
	writes := setup(t)
	older := userWithImage("older")
	assistant := llm.Message{"role": "assistant", "content": "hi"}
	newer := userWithImage("newer")
	messages := []llm.Message{older, assistant, newer}
	beforeOlder := jsonv.DeepCopy(older["content"])
	beforeNewer := jsonv.DeepCopy(newer["content"])
	calls := 0
	_, err := hook.Do("extensions.llm.complete", []any{messages, nil, nil}, func(c *hook.Call) error {
		calls++
		return fmt.Errorf("refusal %d", calls)
	})
	if err == nil || err.Error() != "refusal 1" {
		t.Fatalf("err = %v, want refusal 1", err)
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
	if jsonv.String(older["content"]) != jsonv.String(beforeOlder) {
		t.Fatalf("older content not restored: %#v", older["content"])
	}
	if jsonv.String(newer["content"]) != jsonv.String(beforeNewer) {
		t.Fatalf("newer content not restored: %#v", newer["content"])
	}
	if len(*writes) != 0 {
		t.Fatalf("writes = %#v, want none", *writes)
	}
}

func TestRefusedWithoutImagesDoesNothing(t *testing.T) {
	setup(t)
	messages := []llm.Message{{"role": "user", "content": "plain"}}
	calls := 0
	_, err := hook.Do("extensions.llm.complete", []any{messages, nil, nil}, func(c *hook.Call) error {
		calls++
		return errors.New("bad request")
	})
	if err == nil || err.Error() != "bad request" {
		t.Fatalf("err = %v, want bad request", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
}

func TestRefusedIgnoresUnavailableAndInterruptedOriginalErrors(t *testing.T) {
	setup(t)
	for _, boom := range []error{llm.UnavailableError{Message: "down"}, fmt.Errorf("wrapped: %w", context.Canceled)} {
		messages := []llm.Message{userWithImage("x")}
		calls := 0
		_, err := hook.Do("extensions.llm.complete", []any{messages, nil, nil}, func(c *hook.Call) error {
			calls++
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if calls != 1 {
			t.Fatalf("calls = %d, want 1 for %v", calls, boom)
		}
	}
}

func TestRefusedRetryUnavailableRestoresAndKeepsFirstError(t *testing.T) {
	setup(t)
	message := userWithImage("x")
	messages := []llm.Message{message}
	before := jsonv.DeepCopy(message["content"])
	calls := 0
	_, err := hook.Do("extensions.llm.complete", []any{messages, nil, nil}, func(c *hook.Call) error {
		calls++
		if calls == 1 {
			return errors.New("refused")
		}
		return llm.UnavailableError{Message: "lost connection"}
	})
	if err == nil || err.Error() != "refused" {
		t.Fatalf("err = %v, want first error refused", err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	if jsonv.String(message["content"]) != jsonv.String(before) {
		t.Fatalf("content not restored: %#v", message["content"])
	}
}

func TestRefusedSavedChatRestartsWithoutImages(t *testing.T) {
	writes := setup(t)
	if _, err := chat.New(""); err != nil {
		t.Fatal(err)
	}
	if err := chat.Save(); err != nil {
		t.Fatal(err)
	}
	message := userWithImage("look")
	assistant := llm.Message{"role": "assistant", "content": "seen"}
	if err := agent.Keep(message); err != nil {
		t.Fatal(err)
	}
	if err := agent.Keep(assistant); err != nil {
		t.Fatal(err)
	}
	calls := 0
	_, err := hook.Do("extensions.llm.complete", []any{agent.Messages(), nil, nil}, func(c *hook.Call) error {
		calls++
		if calls == 1 {
			return errors.New("refused")
		}
		c.SetResult(llm.Message{"role": "assistant", "content": "ok"})
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	kept := agent.Messages()
	if len(kept) != 2 || imageCount(kept) != 0 {
		t.Fatalf("kept messages = %#v, want no images", kept)
	}
	parts, ok := kept[0]["content"].([]map[string]any)
	if !ok || len(parts) != 2 || parts[1]["type"] != "text" || parts[1]["text"] != REMOVED {
		t.Fatalf("kept user content = %#v, want REMOVED text", kept[0]["content"])
	}
	dir := chat.Dir()
	current, err := os.ReadFile(filepath.Join(dir, "messages.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(current), "image_url") {
		t.Fatalf("messages.jsonl still holds an image: %s", current)
	}
	archived, err := os.ReadFile(filepath.Join(dir, "messages.1.jsonl"))
	if err != nil {
		t.Fatalf("archived file: %v", err)
	}
	if !strings.Contains(string(archived), "image_url") {
		t.Fatalf("archive does not hold the old conversation: %s", archived)
	}
	if len(*writes) != 1 || !strings.Contains((*writes)[0], "1 removed") {
		t.Fatalf("writes = %#v", *writes)
	}
}
