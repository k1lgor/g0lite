package image

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/k1lgor/g0lite/internal/agent"
	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/llm"
	"github.com/k1lgor/g0lite/internal/ui"
)

// REMOVED stands where an image was in a message sent without it.
const REMOVED = "[An image was here. The model refused the request with it, so it was removed from the conversation. Images cannot be shown to this model now: do not load more.]"

// refusal reports whether a request failed because the provider turned it
// down, not because it could not be reached or the turn was interrupted.
func refusal(err error) bool {
	if err == nil || llm.IsUnavailable(err) {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	return true
}

func imageURLPart(part map[string]any) bool {
	return part != nil && part["type"] == "image_url"
}

// wasPictured reports whether a message's content is a list holding an image.
func wasPictured(message llm.Message) bool {
	switch parts := message["content"].(type) {
	case []map[string]any:
		for _, part := range parts {
			if imageURLPart(part) {
				return true
			}
		}
	case []any:
		for _, item := range parts {
			if part, ok := item.(map[string]any); ok && imageURLPart(part) {
				return true
			}
		}
	}
	return false
}

// pictured returns the messages that hold an image.
func pictured(messages []llm.Message) []llm.Message {
	var out []llm.Message
	for _, message := range messages {
		if wasPictured(message) {
			out = append(out, message)
		}
	}
	return out
}

func removedPart() map[string]any {
	return map[string]any{"type": "text", "text": REMOVED}
}

// replaceImages puts REMOVED in the place of every image part, returning the
// new content and whether any image was replaced.
func replaceImages(content any) (any, bool) {
	switch parts := content.(type) {
	case []map[string]any:
		out := make([]map[string]any, len(parts))
		changed := false
		for i, part := range parts {
			if imageURLPart(part) {
				out[i] = removedPart()
				changed = true
			} else {
				out[i] = part
			}
		}
		return out, changed
	case []any:
		out := make([]any, len(parts))
		changed := false
		for i, item := range parts {
			if part, ok := item.(map[string]any); ok && imageURLPart(part) {
				out[i] = removedPart()
				changed = true
			} else {
				out[i] = item
			}
		}
		return out, changed
	}
	return content, false
}

func sameMessage(a, b llm.Message) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer()
}

type takenImage struct {
	message llm.Message
	content any
}

// recoverRefused asks again without the images of a refused request: first
// those since the model last replied, then the older ones too. Each image is
// replaced where it was by REMOVED. On success the user is told how many
// messages lost their images and a saved chat is restarted without them; on
// failure the images are put back and the first error stands.
func recoverRefused(c *hook.Call) {
	if c.Extras == nil {
		c.Extras = map[string]any{}
	}
	if c.Extras["image.refused"] == true {
		return
	}
	c.Extras["image.refused"] = true
	if !refusal(c.Err) {
		return
	}
	if len(c.Args) == 0 {
		return
	}
	messages, ok := c.Args[0].([]llm.Message)
	if !ok || len(messages) == 0 {
		return
	}
	firstErr := c.Err
	replied := 0
	for i := len(messages) - 1; i >= 0; i-- {
		if role, _ := messages[i]["role"].(string); role == "assistant" {
			replied = i + 1
			break
		}
	}
	groups := [2][]llm.Message{
		pictured(messages[replied:]),
		pictured(messages[:replied]),
	}

	var taken []takenImage
	restore := func() {
		for _, entry := range taken {
			entry.message["content"] = entry.content
		}
	}

	succeeded := false
	for _, group := range groups {
		if len(group) == 0 {
			continue
		}
		for _, message := range group {
			content := message["content"]
			replaced, changed := replaceImages(content)
			if !changed {
				continue
			}
			taken = append(taken, takenImage{message: message, content: content})
			message["content"] = replaced
		}
		c.Result, c.HasResult, c.Err = nil, false, nil
		err := c.Original(c)
		if err == nil {
			err = c.Err
		}
		if err != nil {
			if refusal(err) {
				c.Result, c.HasResult, c.Err = nil, false, nil
				continue
			}
			restore()
			c.Result, c.HasResult, c.Err = nil, false, firstErr
			return
		}
		succeeded = true
		break
	}

	if !succeeded {
		restore()
		c.Result, c.HasResult, c.Err = nil, false, firstErr
		return
	}
	c.Err = nil

	if len(taken) > 0 {
		ui.Write(ui.Paint(fmt.Sprintf("The model refused the images of this conversation: %d removed.", len(taken)), "warning", false), false, "\n", "")
		if chat.Saved() {
			kept := agent.Messages()
			anyKept := false
			for _, entry := range taken {
				for _, message := range kept {
					if sameMessage(entry.message, message) {
						anyKept = true
						break
					}
				}
				if anyKept {
					break
				}
			}
			if anyKept {
				_ = agent.Restart(agent.Messages())
			}
		}
	}
}
