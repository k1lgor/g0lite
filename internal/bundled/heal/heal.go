// Package heal ports the bundled g0lite heal plugin: replies a model gets
// wrong are asked for again, so a turn neither ends nor breaks on them.
//
// Empty replies: a reply with neither text nor a tool call says nothing, and
// would end the turn as if the work were done.
//
// Hook contract:
//
//	extensions.llm.complete  after; Args [messages, onText, tools], Result
//	    llm.Message. An empty reply is asked for again as it was, then once
//	    more with EMPTY as a user message behind the conversation (for that
//	    request only); a third empty reply fails the call with
//	    "The model sent three empty replies in a row."
package heal

import (
	"encoding/json"
	"errors"

	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/llm"
)

// EMPTY is the user message that follows the conversation on the second retry.
const EMPTY = "[Your reply was empty. Reply with text or call a tool.]"

var errThreeEmpty = errors.New("The model sent three empty replies in a row.")

// truthy mirrors Python truthiness for the values a reply holds.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		f, err := x.Float64()
		return err != nil || f != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case []map[string]any:
		return len(x) > 0
	case []string:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// empty reports whether a reply holds neither text nor a tool call, as
// heal.py's empty() does: `not reply["content"] and not reply.get("tool_calls")`.
func emptyReply(reply llm.Message) bool {
	if reply == nil {
		return true
	}
	return !truthy(reply["content"]) && !truthy(reply["tool_calls"])
}

func messageResult(v any) llm.Message {
	m, _ := v.(map[string]any)
	return m
}

func answered(c *hook.Call) {
	if c.Extras == nil {
		c.Extras = map[string]any{}
	}
	if c.Extras["heal.answered"] == true {
		return
	}
	c.Extras["heal.answered"] = true
	if c.Err != nil || !emptyReply(messageResult(c.Result)) {
		return
	}
	if len(c.Args) == 0 {
		return
	}
	messages, ok := c.Args[0].([]llm.Message)
	if !ok {
		return
	}
	originalArgs := c.Args[0]
	defer func() { c.Args[0] = originalArgs }()

	for asked := 0; asked < 2; asked++ {
		var attempt []llm.Message
		if asked == 0 {
			attempt = messages
		} else {
			attempt = make([]llm.Message, 0, len(messages)+1)
			attempt = append(attempt, messages...)
			attempt = append(attempt, llm.Message{"role": "user", "content": EMPTY})
		}
		c.Args[0] = attempt
		c.Result, c.HasResult, c.Err = nil, false, nil
		err := c.Original(c)
		if err == nil {
			err = c.Err
		}
		if err != nil {
			c.Result, c.HasResult, c.Err = nil, false, err
			return
		}
		if !emptyReply(messageResult(c.Result)) {
			c.Err = nil
			return
		}
	}
	c.Result, c.HasResult, c.Err = nil, false, errThreeEmpty
}

// Register installs the empty reply hook. Calling it again is safe, also
// after hook.Reset: the hook de-duplicates within a call.
func Register() {
	hook.After("extensions.llm.complete", 0, answered)
}
