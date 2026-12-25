package paste

import (
	"context"
	"sync"
	"unicode/utf8"

	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
)

var handlersOnce sync.Once

// Register installs the paste hooks, key bindings and input key handlers.
// Calling it again is safe, also after hook.Reset: the input key handlers are
// registered once and the hooks de-duplicate within a call.
func Register() {
	inputbox.RegisterKey("\x16", "paste")               // Ctrl+V
	inputbox.RegisterKey("\x1b[200~\x1b[201~", "paste") // an empty bracketed paste
	handlersOnce.Do(func() {
		inputbox.On("paste", pasteHandler)
		inputbox.On("backspace", removeHandler)
		inputbox.On("delete", removeHandler)
	})
	hook.Before("extensions.input.insert", 0, collapseHook)
	hook.After("extensions.agent.content", 0, expandHook)
}

// collapseHook turns long text inserted into a session input into a marker;
// dialogs take pastes as they are.
func collapseHook(c *hook.Call) {
	if c.Extras == nil {
		c.Extras = map[string]any{}
	}
	if c.Extras["paste.collapsed"] == true {
		return
	}
	c.Extras["paste.collapsed"] = true
	if len(c.Args) < 2 {
		return
	}
	target, ok := c.Args[0].(*inputbox.Box)
	if !ok || target == nil {
		return
	}
	text, ok := c.Args[1].(string)
	if !ok {
		return
	}
	if target.Label == "" && isLong(text) {
		c.Args[1] = Mark(text)
	}
}

// pasteHandler takes an image from the clipboard in the session input and
// swallows every paste key, also when the clipboard holds no image.
func pasteHandler(target *inputbox.Box, key string) bool {
	if target != nil && target.Label == "" {
		if found := ClipboardImage(context.Background()); len(found) > 0 {
			if path, err := Upload(found); err == nil {
				inputbox.Insert(target, Mark(Image(path)))
			}
		}
	}
	return true
}

func known(marker string) bool {
	pastesMu.Lock()
	_, ok := pastes[marker]
	pastesMu.Unlock()
	return ok
}

// removeHandler removes a whole known marker behind Backspace or ahead of
// Delete, as one piece.
func removeHandler(target *inputbox.Box, key string) bool {
	if target == nil || target.Anchor != nil {
		return false
	}
	text := target.Text
	cursor := target.Cursor
	for _, loc := range MARK.FindAllStringIndex(text, -1) {
		marker := text[loc[0]:loc[1]]
		if !known(marker) {
			continue
		}
		start := utf8.RuneCountInString(text[:loc[0]])
		end := utf8.RuneCountInString(text[:loc[1]])
		if (key == "backspace" && cursor == end) || (key == "delete" && cursor == start) {
			target.Edit(start, end)
			return true
		}
	}
	return false
}

// expandHook expands pasted markers in the content for the model. The content
// is call.Result when it is a string, else call.Args[0].
func expandHook(c *hook.Call) {
	if c.Extras == nil {
		c.Extras = map[string]any{}
	}
	if c.Extras["paste.expanded"] == true {
		return
	}
	c.Extras["paste.expanded"] = true
	var text string
	switch v := c.Result.(type) {
	case string:
		text = v
	case nil:
		if len(c.Args) == 0 {
			return
		}
		s, ok := c.Args[0].(string)
		if !ok {
			return
		}
		text = s
	default:
		return
	}
	c.SetResult(Expand(text))
}
