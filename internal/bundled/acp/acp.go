// Package acp ports the bundled g0lite acp plugin: g0lite as an agent of the
// Agent Client Protocol, version 1. A client starts `acp` and talks JSON-RPC,
// one object a line, on standard input and output. That process is the router;
// every ACP session is a worker process of its own, started as
// `--isolated [resume <id>] acp worker`, which talks to the router over its
// session socket as message type "acp".
//
// Hooks and command:
//
//	acp                               command; "worker" is the worker process
//	extensions.session.receive        before; worker handles {"type":"acp"}
//	extensions.agent.stream           after; agent_message_chunk update
//	extensions.tools.start            after; tool_call update
//	extensions.tools.finish           after; tool_call_update
//	extensions.chat.change            before; a worker cannot change chats
//	extensions.progress.begin         before; no terminal draws a worker turn
//	                                  (progress.go does not invoke this hook
//	                                  yet; registered for when it does)
package acp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"

	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/kernel"
	"github.com/k1lgor/g0lite/internal/llm"
	"github.com/k1lgor/g0lite/internal/sessionipc"
	"github.com/k1lgor/g0lite/internal/sessionstate"
	"github.com/k1lgor/g0lite/internal/tool"
	"github.com/k1lgor/g0lite/internal/ui"
)

// VERSION is the ACP protocol version this agent speaks.
const VERSION = 1

var (
	stateMu    sync.Mutex
	working    bool
	client     func(sessionipc.Message) error
	numbers    atomic.Int64
	registered bool
)

// rpcError is a JSON-RPC error with its code; anything else maps to -32603.
type rpcError struct {
	code    int
	message string
}

func (e *rpcError) Error() string { return e.message }

func isWorking() bool {
	stateMu.Lock()
	defer stateMu.Unlock()
	return working
}

func setWorking(v bool) {
	stateMu.Lock()
	working = v
	stateMu.Unlock()
}

func getClient() func(sessionipc.Message) error {
	stateMu.Lock()
	defer stateMu.Unlock()
	return client
}

func setClient(fn func(sessionipc.Message) error) {
	stateMu.Lock()
	client = fn
	stateMu.Unlock()
}

// Reset clears the plugin's runtime state (for tests).
func Reset() {
	stateMu.Lock()
	working = false
	client = nil
	stateMu.Unlock()
	numbers.Store(0)
	workersMu.Lock()
	workersMap = map[string]*worker{}
	workersMu.Unlock()
}

// resetForTest clears registered so Register installs its hooks again after
// hook.Reset.
func resetForTest() {
	Reset()
	stateMu.Lock()
	registered = false
	stateMu.Unlock()
}

// Register installs the acp command and its hooks. It is idempotent.
func Register() {
	stateMu.Lock()
	if registered {
		stateMu.Unlock()
		return
	}
	registered = true
	stateMu.Unlock()
	command.Register(command.Command{
		Name:        "acp",
		Description: "Be an agent of the Agent Client Protocol on standard input and output; a client starts this",
		Run:         acpCommand,
	})
	hook.Before("extensions.session.receive", 0, receive)
	hook.After("extensions.agent.stream", 0, streamed)
	hook.After("extensions.tools.start", 0, started)
	hook.After("extensions.tools.finish", 0, finished)
	hook.Before("extensions.chat.change", 0, fixed)
	hook.Before("extensions.progress.begin", 0, unseen)
}

func acpCommand(args string) (int, error) {
	args = strings.TrimSpace(args)
	if inputbox.OnTerminal() {
		return 1, errors.New("acp is started by an ACP client, which talks to it; it is not for a terminal")
	}
	ctx := context.Background()
	if args == "worker" {
		return 0, work(ctx)
	}
	return 0, serve(ctx)
}

// work is the worker of one ACP session until the router closes its input.
func work(ctx context.Context) error {
	if config.Local() == "" {
		return errors.New("An ACP worker needs --isolated")
	}
	proto := os.Stdout
	os.Stdout = os.Stderr
	ui.Terminal = os.Stderr // ui.Terminal captured os.Stdout at init
	defer func() { os.Stdout = proto }()

	setWorking(true)
	if !sessionstate.ServerActive() {
		if err := kernel.Start(ctx); err != nil {
			return err
		}
	}
	if _, err := io.WriteString(proto, chat.ID()+"\n"); err != nil {
		return err
	}
	_, err := io.Copy(io.Discard, os.Stdin)
	return err
}

// receive handles one message of the worker's ACP session.
func receive(c *hook.Call) {
	if !isWorking() || len(c.Args) < 2 {
		return
	}
	message, _ := c.Args[0].(sessionipc.Message)
	if message == nil || message["type"] != "acp" {
		return
	}
	reply, ok := c.Args[1].(func(sessionipc.Message) error)
	if !ok {
		return
	}
	c.SetResult(nil)
	inner, _ := message["message"].(map[string]any)
	if inner == nil {
		return
	}
	setClient(reply)
	answer := map[string]any{"jsonrpc": "2.0", "id": inner["id"]}
	result, err := dispatch(c.Ctx, inner)
	if err != nil {
		code := -32603
		var re *rpcError
		if errors.As(err, &re) {
			code = re.code
		}
		answer["error"] = map[string]any{"code": code, "message": err.Error()}
	} else {
		answer["result"] = result
	}
	if _, has := inner["id"]; has {
		_ = reply(answer)
	}
}

func dispatch(ctx context.Context, message map[string]any) (any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rawMethod, has := message["method"]
	if !has {
		return nil, errors.New("'method'")
	}
	method, ok := rawMethod.(string)
	if !ok {
		return nil, &rpcError{code: -32601, message: "g0lite has no " + fmt.Sprint(rawMethod)}
	}
	params, _ := message["params"].(map[string]any)
	if params == nil {
		params = map[string]any{}
	}
	switch method {
	case "session/new", "session/resume":
		return opened(params)
	case "session/set_config_option":
		return setOption(params)
	case "session/prompt":
		return prompt(ctx, params)
	case "session/cancel":
		return cancel(params)
	default:
		return nil, &rpcError{code: -32601, message: "g0lite has no " + method}
	}
}

// update tells the ACP client what happens in the session.
func update(kind string, fields map[string]any) {
	reply := getClient()
	if reply == nil {
		return
	}
	upd := map[string]any{"sessionUpdate": kind}
	for k, v := range fields {
		upd[k] = v
	}
	params := map[string]any{"sessionId": chat.ID(), "update": upd}
	_ = reply(sessionipc.Message{
		"jsonrpc": "2.0",
		"method":  "session/update",
		"params":  params,
	})
}

func say(text string) {
	update("agent_message_chunk", map[string]any{
		"content": map[string]any{"type": "text", "text": text},
	})
}

// modelOptionFor is the model config option of the given settings.
func modelOptionFor(settings map[string]any) map[string]any {
	provider, _ := settings["provider"].(string)
	model, _ := settings["model"].(string)
	current := ""
	if provider != "" && model != "" {
		current = provider + "/" + model
	}
	choices := []map[string]any{}
	if current != "" {
		choices = append(choices, map[string]any{"value": current, "name": current})
	}
	return map[string]any{
		"id":           "model",
		"name":         "Model",
		"category":     "model",
		"type":         "select",
		"currentValue": current,
		"options":      choices,
	}
}

func modelOption() (map[string]any, error) {
	settings, err := config.Load()
	if err != nil {
		return nil, err
	}
	return modelOptionFor(settings), nil
}

// parseModelValue validates `<provider>/<model id>` against the known
// providers and returns the two parts.
func parseModelValue(configID, value string, providers map[string]*llm.Provider) (name, model string, err error) {
	name, model, _ = strings.Cut(value, "/")
	if configID != "model" || providers[name] == nil || model == "" {
		names := make([]string, 0, len(providers))
		for n := range providers {
			names = append(names, n)
		}
		sort.Strings(names)
		return "", "", fmt.Errorf("The model is set as <provider>/<model id>, with one of the providers %s", strings.Join(names, ", "))
	}
	return name, model, nil
}

func opened(params map[string]any) (any, error) {
	opt, err := modelOption()
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"sessionId":     chat.ID(),
		"configOptions": []map[string]any{opt},
	}, nil
}

func setOption(params map[string]any) (any, error) {
	providers, err := llm.Providers()
	if err != nil {
		return nil, err
	}
	configID, _ := params["configId"].(string)
	value, _ := params["value"].(string)
	name, model, err := parseModelValue(configID, value, providers)
	if err != nil {
		return nil, err
	}
	if err := config.Save(map[string]any{"provider": name, "model": model}, true); err != nil {
		return nil, err
	}
	opt, err := modelOption()
	if err != nil {
		return nil, err
	}
	return map[string]any{"configOptions": []map[string]any{opt}}, nil
}

// promptText joins the text or uri of each prompt block, as prompt() does.
func promptText(params map[string]any) (string, error) {
	raw, ok := params["prompt"]
	if !ok {
		return "", errors.New("'prompt'")
	}
	blocks, ok := raw.([]any)
	if !ok {
		if maps, isMaps := raw.([]map[string]any); isMaps {
			blocks = make([]any, len(maps))
			for i, m := range maps {
				blocks[i] = m
			}
		} else {
			return "", errors.New("'prompt'")
		}
	}
	parts := make([]string, 0, len(blocks))
	for _, item := range blocks {
		block, _ := item.(map[string]any)
		if block == nil {
			continue
		}
		text, _ := block["text"].(string)
		if text == "" {
			text, _ = block["uri"].(string)
		}
		parts = append(parts, text)
	}
	return strings.TrimSpace(strings.Join(parts, "\n")), nil
}

func prompt(ctx context.Context, params map[string]any) (any, error) {
	if kernel.Busy() {
		return nil, errors.New("A message is being answered")
	}
	text, err := promptText(params)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(text, "/") {
		buf := sessionstate.Begin()
		herr := kernel.Handle(ctx, text)
		output := sessionstate.End(buf)
		if herr != nil {
			// command.Run prefixes Python exception names; ACP reports the
			// message alone, as g0lite does.
			return nil, errors.New(strings.TrimPrefix(herr.Error(), "LookupError: "))
		}
		say(inputbox.CODE.ReplaceAllString(output, ""))
		return map[string]any{"stopReason": "end_turn"}, nil
	}
	err = kernel.AnswerWait(ctx, text, true)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return map[string]any{"stopReason": "cancelled"}, nil
		}
		return nil, err
	}
	return map[string]any{"stopReason": "end_turn"}, nil
}

func cancel(params map[string]any) (any, error) {
	if kernel.Busy() {
		kernel.CancelTurn()
	}
	return nil, nil
}

func streamed(c *hook.Call) {
	if getClient() == nil || len(c.Args) == 0 {
		return
	}
	text, _ := c.Args[0].(string)
	say(text)
}

func started(c *hook.Call) {
	if getClient() == nil {
		return
	}
	step, _ := c.Result.(*tool.Step)
	if step == nil {
		return
	}
	if step.Extras == nil {
		step.Extras = map[string]any{}
	}
	id := strconv.FormatInt(numbers.Add(1), 10)
	step.Extras["acp.id"] = id
	update("tool_call", map[string]any{
		"toolCallId": id,
		"title":      step.Text,
		"status":     "in_progress",
	})
}

func finished(c *hook.Call) {
	if getClient() == nil || len(c.Args) < 2 {
		return
	}
	step, _ := c.Args[0].(*tool.Step)
	if step == nil {
		return
	}
	ok, _ := c.Args[1].(*bool)
	status := "completed"
	if ok != nil && !*ok {
		status = "failed"
	}
	id := ""
	if step.Extras != nil {
		id, _ = step.Extras["acp.id"].(string)
	}
	if id == "" {
		return
	}
	update("tool_call_update", map[string]any{
		"toolCallId": id,
		"title":      step.Text,
		"status":     status,
	})
}

func fixed(c *hook.Call) {
	if isWorking() && len(chat.Meta()) > 0 {
		c.SetError(errors.New("Start or resume another ACP session to change chats"))
	}
}

func unseen(c *hook.Call) {
	if getClient() != nil {
		c.SetResult(nil)
	}
}

func isAlnum(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}
