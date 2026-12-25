// Package goal ports the bundled g0lite goal plugin: `/goal`, an objective the
// agent keeps working on.
//
// While the goal is active the agent is asked again after every turn, with
// config.Prompt("goal") and its {goal} replaced by the text, until the goal
// rests: the agent finishes it, fails it or pauses it from its own shell, or
// the user does. Rounds are counted and the goal pauses after LIMIT rounds in a
// row (or goal.limit in the config) or after STALLED rounds in a row answered
// without a tool call; an interrupted or failed turn pauses it too.
//
// Hooks and command:
//
//	goal                             command with the words pause, resume,
//	                                 finish, fail, edit, clear and limit
//	extensions.agent.turn            after; follows a turn that ended
//	extensions.statusline.items      after at order 1; the "goal" item
//	extensions.input.draw            before; remembers the session box so
//	                                 `goal edit` can put the goal into it
package goal

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/k1lgor/g0lite/internal/agent"
	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/kernel"
	"github.com/k1lgor/g0lite/internal/statusline"
	"github.com/k1lgor/g0lite/internal/steer"
	"github.com/k1lgor/g0lite/internal/ui"
	"github.com/k1lgor/g0lite/internal/wait"
)

// RESTS are the states the agent or the user ends the work with.
var RESTS = map[string]string{
	"pause":  "paused",
	"finish": "finished",
	"fail":   "failed",
}

// WORDS are the whole arguments that are words rather than the text of a goal.
var WORDS = []string{"pause", "finish", "fail", "resume", "clear", "edit"}

// OPTIONS describes the command's words for its menu.
var OPTIONS = map[string]string{
	"pause":  "Let the goal rest until it is resumed",
	"resume": "Work on the goal again",
	"finish": "The goal is reached",
	"fail":   "The goal cannot be reached",
	"edit":   "Put the goal into the input box to change it",
	"clear":  "Take the goal away",
	"limit":  "Rounds in a row after which the goal is paused: limit <rounds>",
}

const (
	// LIMIT is the default rounds in a row, unless `goal.limit` in the config
	// says otherwise.
	LIMIT = 50
	// STALLED is the rounds in a row without a tool call that pause the goal.
	STALLED = 2
)

var (
	stateMu sync.Mutex
	rounds  int // asked in a row since the goal was set or resumed
	idle    int // of the last rounds, those answered without a tool call

	askMu sync.Mutex

	boxMu      sync.Mutex
	sessionBox *inputbox.Box
)

// resetForTest clears state so tests can start clean.
func resetForTest() {
	stateMu.Lock()
	rounds, idle = 0, 0
	stateMu.Unlock()
	boxMu.Lock()
	sessionBox = nil
	boxMu.Unlock()
}

// Goal returns the goal of the chat as {"text": ..., "state": ...}, empty
// without one.
func Goal() map[string]any {
	meta := chat.Meta()
	if g, ok := meta["goal"].(map[string]any); ok && g != nil {
		return g
	}
	return map[string]any{}
}

// Limit returns the rounds in a row after which the goal is paused, from
// goal.limit in the config or LIMIT.
func Limit() int {
	settings, err := config.Load()
	if err == nil {
		if section, ok := settings["goal"].(map[string]any); ok {
			if value, exists := section["limit"]; exists {
				if n, ok := jsonv.AsInt(value); ok {
					return int(n)
				}
			}
		}
	}
	return LIMIT
}

// Describe returns the goal and its state in words, or "No goal".
func Describe() string {
	g := Goal()
	if len(g) == 0 {
		return "No goal"
	}
	state, _ := g["state"].(string)
	text, _ := g["text"].(string)
	return fmt.Sprintf("Goal %s: %s", state, text)
}

// Reset resets the rounds and idle counters (as goal.py's reset()).
func Reset() {
	stateMu.Lock()
	rounds, idle = 0, 0
	stateMu.Unlock()
}

// Put gives the goal a state; "" takes the goal away. A non-empty text sets
// the text too; otherwise the current text is kept. It is saved with the chat.
func Put(state, text string) {
	current := Goal()
	if text != "" {
		current = map[string]any{"text": text}
	}
	if state != "" {
		if current == nil {
			current = map[string]any{}
		}
		current["state"] = state
		chat.Update("goal", current)
	} else {
		chat.Update("goal", nil)
	}
	inputbox.Refresh()
}

// Ask has the agent work on the goal for another round: when it is active, and
// nothing else is going on or comes first.
func Ask() {
	askMu.Lock()
	defer askMu.Unlock()
	g := Goal()
	if state, _ := g["state"].(string); state != "active" {
		return
	}
	if wait.Item() != "" || len(steer.Waiting()) > 0 || len(steer.Queued()) > 0 {
		return
	}
	last := ""
	messages := agent.Messages()
	for i := len(messages) - 1; i >= 0; i-- {
		role, _ := messages[i]["role"].(string)
		if role == "tool" || role == "user" {
			last = role
			break
		}
	}
	lim := Limit()
	stateMu.Lock()
	if rounds > 0 && last != "tool" {
		idle++
	} else {
		idle = 0
	}
	idleNow, roundsNow := idle, rounds
	if idleNow >= STALLED || roundsNow >= lim {
		stateMu.Unlock()
		Put("paused", "")
		why := fmt.Sprintf("%d rounds", lim)
		if idleNow >= STALLED {
			why = "no progress"
		}
		ui.Write(fmt.Sprintf("Goal paused after %s. It goes on with /goal resume.", why), false, "\n", "")
		return
	}
	rounds++
	round := rounds
	stateMu.Unlock()
	ui.Write(ui.Paint(fmt.Sprintf("Goal round %d", round), "muted", false), false, "\n", "")
	prompt, err := config.Prompt("goal")
	if err != nil {
		ui.Fail(err)
		return
	}
	text, _ := Goal()["text"].(string)
	prompt = strings.ReplaceAll(prompt, "{goal}", text)
	_ = chat.Start(func(ctx context.Context) error {
		return kernel.AnswerWait(ctx, prompt, false)
	})
}

func watch(c *hook.Call) {
	if c.Extras == nil {
		c.Extras = map[string]any{}
	}
	if c.Extras["goal.watch"] == true {
		return
	}
	c.Extras["goal.watch"] = true
	if state, _ := Goal()["state"].(string); state != "active" {
		return
	}
	if c.Err != nil {
		Put("paused", "")
		return
	}
	Ask()
}

func statusItem() statusline.Item {
	g := Goal()
	text, _ := g["text"].(string)
	state, _ := g["state"].(string)
	short := strings.Join(strings.Fields(text), " ")
	if r := []rune(short); len(r) > 30 {
		short = string(r[:30])
	}
	if utf8.RuneCountInString(text) > 30 {
		short += "…"
	}
	out := ""
	if text != "" {
		out = "◎ " + short
		if state != "active" {
			out += " (" + state + ")"
		}
	}
	return statusline.Item{Text: out, Title: "Goal"}
}

func captureBox(c *hook.Call) {
	if len(c.Args) == 0 {
		return
	}
	box, _ := c.Args[0].(*inputbox.Box)
	if box == nil || box.Label != "" || box.Choices != nil || box.Secret || box.KeysOnly {
		return
	}
	boxMu.Lock()
	sessionBox = box
	boxMu.Unlock()
}

func editGoal(text string) {
	if agent.IsLocal == nil || !agent.IsLocal() {
		return
	}
	boxMu.Lock()
	box := sessionBox
	boxMu.Unlock()
	if box == nil {
		return
	}
	box.Edit(0, utf8.RuneCountInString(box.TextValue()), "/goal "+text)
	inputbox.Refresh()
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func isWord(word string) bool {
	for _, w := range WORDS {
		if w == word {
			return true
		}
	}
	return false
}

func setGoal(args string) (int, error) {
	word := strings.TrimSpace(args)
	amount := strings.TrimSpace(strings.TrimPrefix(word, "limit "))
	if len(chat.Meta()) == 0 {
		return 1, errors.New("There is no chat to give a goal outside a session")
	}
	if word == "" {
		ui.Write(Describe(), false, "\n", "")
		return 0, nil
	}
	if strings.HasPrefix(word, "limit ") && isDigits(amount) {
		if n, err := strconv.Atoi(amount); err == nil {
			if err := config.Save(map[string]any{"goal": map[string]any{"limit": n}}, true); err != nil {
				return 1, err
			}
			agent.Note("/goal "+word, fmt.Sprintf("A goal is paused after %s rounds in a row", amount))
			return 0, nil
		}
	}
	g := Goal()
	if isWord(word) && len(g) == 0 {
		return 1, errors.New("There is no goal")
	}
	if word == "edit" {
		if agent.IsLocal != nil && agent.IsLocal() {
			text, _ := g["text"].(string)
			editGoal(text)
		}
		return 0, nil
	}
	if _, rests := RESTS[word]; !rests && word != "clear" {
		Reset()
		if word == "resume" {
			Put("active", "")
		} else {
			Put("active", word)
		}
	} else {
		Put(RESTS[word], "")
	}
	result := "Goal cleared"
	if len(Goal()) > 0 {
		result = Describe()
	}
	agent.Note("/goal "+word, result)
	if !kernel.Busy() {
		Ask()
	}
	return 0, nil
}

// Register installs the goal command, hooks and status item. Calling it again
// is safe, also after hook.Reset: the hooks de-duplicate within a call.
func Register() {
	hook.After("extensions.agent.turn", 0, watch)
	statusline.RegisterItem("goal", 1, statusItem)
	hook.Before("extensions.input.draw", -1000, captureBox)
	command.Register(command.Command{
		Name:        "goal",
		Description: "Keep the agent working on a goal: goal <text>",
		Options:     OPTIONS,
		Run:         setGoal,
	})
}
