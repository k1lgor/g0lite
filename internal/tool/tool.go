// Package tool ports g0lite's extensions/tools.py: the tools the model can call,
// the steps their calls are, and the conventions every tool follows. Each hook
// target matches the Python extension point of the same name:
// extensions.tools.list_tools, schemas, title, shorten, group, start, finish, invoke.
package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/k1lgor/g0lite/internal/hook"
)

// LIMIT is the length in characters (Unicode code points) of a result the model
// gets; of more, the start and the end are kept.
const LIMIT = 20000

// INTERRUPTED ends the result of a call that was cut off, behind what it had so far.
const INTERRUPTED = "[Interrupted by the user]"

// BoolPtr returns a pointer to b, for Result.OK and Step.OK.
func BoolPtr(b bool) *bool { return &b }

// Result is what a tool may return in place of plain text, to say how it went.
// OK is true on success, false on failure, and nil for work that goes on, such
// as a command still running.
type Result struct {
	Text   string
	OK     *bool
	Extras map[string]any
}

// Step is one call of a tool as it is shown and told: running, then ended.
type Step struct {
	Text   string
	Tool   string
	OK     *bool
	Began  time.Time
	Took   *time.Duration
	Output string
	Extras map[string]any
}

type stepKey struct{}

// WithStep returns a context carrying the running step, so a tool can attach
// live details to it, for example through extensions.progress.under.
func WithStep(ctx context.Context, step *Step) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, stepKey{}, step)
}

// StepFrom returns the step carried by ctx, or nil when there is none.
func StepFrom(ctx context.Context) *Step {
	if ctx == nil {
		return nil
	}
	step, _ := ctx.Value(stepKey{}).(*Step)
	return step
}

// Tool is one tool the model can call. Run receives the arguments the model
// gave as a JSON object decoded with json.Number for numbers.
type Tool struct {
	Name        string
	Description string
	Parameters  map[string]any
	Run         func(ctx context.Context, args map[string]any) (Result, error)
	Extras      map[string]any
}

var (
	regMu    sync.RWMutex
	registry = map[string]Tool{}
	order    []string
)

// Register adds or replaces a tool. Registration order is kept for Schemas and
// for the tool names in the unknown-tool error; replacing keeps the old place.
func Register(t Tool) {
	regMu.Lock()
	defer regMu.Unlock()
	if t.Extras == nil {
		t.Extras = map[string]any{}
	}
	if _, exists := registry[t.Name]; !exists {
		order = append(order, t.Name)
	}
	registry[t.Name] = t
}

func baseTools() map[string]Tool {
	regMu.RLock()
	defer regMu.RUnlock()
	out := make(map[string]Tool, len(registry))
	for k, v := range registry {
		out[k] = v
	}
	return out
}

// List returns all tools by name, extended through extensions.tools.list_tools.
func List() map[string]Tool {
	res, err := hook.Do("extensions.tools.list_tools", nil, func(c *hook.Call) error {
		c.SetResult(baseTools())
		return nil
	})
	if err == nil {
		if m, ok := res.(map[string]Tool); ok && m != nil {
			return m
		}
	}
	return baseTools()
}

// orderedNames returns the names of tools in registration order, followed by
// any a hook added, sorted.
func orderedNames(tools map[string]Tool) []string {
	regMu.RLock()
	regOrder := append([]string(nil), order...)
	regMu.RUnlock()
	seen := make(map[string]bool, len(tools))
	names := make([]string, 0, len(tools))
	for _, n := range regOrder {
		if _, ok := tools[n]; ok && !seen[n] {
			names = append(names, n)
			seen[n] = true
		}
	}
	var rest []string
	for n := range tools {
		if !seen[n] {
			rest = append(rest, n)
		}
	}
	sort.Strings(rest)
	return append(names, rest...)
}

// Schemas returns the tools in the chat-completions `tools` format, in
// registration order, extended through extensions.tools.schemas.
func Schemas() []map[string]any {
	base := func() []map[string]any {
		tools := List()
		names := orderedNames(tools)
		out := make([]map[string]any, 0, len(names))
		for _, n := range names {
			t := tools[n]
			out = append(out, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        t.Name,
					"description": t.Description,
					"parameters":  t.Parameters,
				},
			})
		}
		return out
	}
	res, err := hook.Do("extensions.tools.schemas", nil, func(c *hook.Call) error {
		c.SetResult(base())
		return nil
	})
	if err == nil {
		if s, ok := res.([]map[string]any); ok {
			return s
		}
	}
	return base()
}

// Title is a call in a few words for the user: its text arguments joined by
// spaces, or the tool's name when it has none. Extended through
// extensions.tools.title.
//
// Python keeps JSON object insertion order. Go maps have none, so Title sorts
// keys; Run instead decodes the arguments preserving JSON key order and uses
// that order for the default title.
func Title(name string, arguments map[string]any) string {
	return titleImpl(name, arguments, nil)
}

func titleImpl(name string, arguments map[string]any, keys []string) string {
	defaultTitle := func(n string, args map[string]any) string {
		return joinTitle(n, args, keys)
	}
	res, err := hook.Do("extensions.tools.title", []any{name, arguments}, func(c *hook.Call) error {
		n, args := name, arguments
		if len(c.Args) > 0 {
			if s, ok := c.Args[0].(string); ok {
				n = s
			}
		}
		if len(c.Args) > 1 {
			if m, ok := c.Args[1].(map[string]any); ok {
				args = m
			}
		}
		c.SetResult(defaultTitle(n, args))
		return nil
	})
	if err == nil {
		if s, ok := res.(string); ok {
			return s
		}
	}
	return defaultTitle(name, arguments)
}

func joinTitle(name string, arguments map[string]any, keys []string) string {
	seen := make(map[string]bool, len(arguments))
	var parts []string
	add := func(k string) {
		if seen[k] {
			return
		}
		seen[k] = true
		if v, ok := arguments[k].(string); ok && v != "" {
			parts = append(parts, v)
		}
	}
	if len(keys) == 0 {
		keys = make([]string, 0, len(arguments))
		for k := range arguments {
			keys = append(keys, k)
		}
		sort.Strings(keys)
	}
	for _, k := range keys {
		add(k)
	}
	if len(seen) < len(arguments) {
		var rest []string
		for k := range arguments {
			if !seen[k] {
				rest = append(rest, k)
			}
		}
		sort.Strings(rest)
		for _, k := range rest {
			add(k)
		}
	}
	if len(parts) == 0 {
		return name
	}
	return strings.Join(parts, " ")
}

// Shorten returns a text of at most LIMIT characters: of a longer one the
// start and the end. Extended through extensions.tools.shorten.
func Shorten(text string) string {
	res, err := hook.Do("extensions.tools.shorten", []any{text}, func(c *hook.Call) error {
		t := text
		if len(c.Args) > 0 {
			if s, ok := c.Args[0].(string); ok {
				t = s
			}
		}
		c.SetResult(shortenImpl(t))
		return nil
	})
	if err == nil {
		if s, ok := res.(string); ok {
			return s
		}
	}
	return shortenImpl(text)
}

func shortenImpl(text string) string {
	runes := []rune(text)
	if len(runes) <= LIMIT {
		return text
	}
	half := LIMIT / 2
	var b strings.Builder
	b.Grow(len(text))
	b.WriteString(string(runes[:half]))
	b.WriteString("\n[... output shortened ...]\n")
	b.WriteString(string(runes[len(runes)-half:]))
	return b.String()
}

// Flat turns text into one line: whitespace runs collapsed to one space,
// control characters written as text (Ctrl+C as ^C, those beyond ASCII as
// \x9b), and other non-printable characters dropped.
func Flat(text string) string {
	fields := strings.FieldsFunc(text, isPySpace)
	joined := strings.Join(fields, " ")
	var b strings.Builder
	b.Grow(len(joined))
	for _, r := range joined {
		if out, ok := controlText(r); ok {
			b.WriteString(out)
			continue
		}
		if unicode.IsPrint(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isPySpace matches Python's str.isspace: Unicode white space plus the four
// C0 separators U+001C..U+001F, which Python treats as white space.
func isPySpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// controlText writes a control character as text, all but tab and line break.
func controlText(r rune) (string, bool) {
	if r == '\t' || r == '\n' {
		return "", false
	}
	if r >= 0 && r < 32 {
		return "^" + string(rune(r^64)), true
	}
	if r == 127 {
		return "^?", true
	}
	if r >= 128 && r <= 159 {
		return fmt.Sprintf("\\x%x", r), true
	}
	return "", false
}

// Group says that the next count steps run at the same time, as the calls of
// one answer do. Extended through extensions.tools.group.
func Group(count int) {
	_, _ = hook.Do("extensions.tools.group", []any{count}, func(c *hook.Call) error {
		return nil
	})
}

// Start begins a step of that tool. Its text is one line (Flat). Extended
// through extensions.tools.start.
func Start(text, toolName string) *Step {
	makeStep := func(txt, tl string) *Step {
		return &Step{Text: Flat(txt), Tool: tl, Began: time.Now(), Extras: map[string]any{}}
	}
	res, err := hook.Do("extensions.tools.start", []any{text, toolName}, func(c *hook.Call) error {
		txt, tl := text, toolName
		if len(c.Args) > 0 {
			if s, ok := c.Args[0].(string); ok {
				txt = s
			}
		}
		if len(c.Args) > 1 {
			if s, ok := c.Args[1].(string); ok {
				tl = s
			}
		}
		c.SetResult(makeStep(txt, tl))
		return nil
	})
	if err == nil {
		switch s := res.(type) {
		case *Step:
			if s != nil {
				return s
			}
		case Step:
			return &s
		}
	}
	return makeStep(text, toolName)
}

// Finish ends a step, well or not; with a nil ok it is left going on. It sets
// step.OK and step.Took. Extended through extensions.tools.finish.
func Finish(step *Step, ok *bool) {
	if step == nil {
		return
	}
	_, _ = hook.Do("extensions.tools.finish", []any{step, ok}, func(c *hook.Call) error {
		st := step
		if len(c.Args) > 0 {
			if s, isStep := c.Args[0].(*Step); isStep && s != nil {
				st = s
			}
		}
		st.OK = ok
		if len(c.Args) > 1 {
			if o, isOK := c.Args[1].(*bool); isOK {
				st.OK = o
			}
		}
		took := time.Since(st.Began)
		st.Took = &took
		return nil
	})
}

// Invoke calls a tool with the arguments the model gave. Extended through
// extensions.tools.invoke, where a hook may ask first, change the arguments or
// answer in the tool's place.
func Invoke(ctx context.Context, t Tool, arguments map[string]any) (Result, error) {
	res, err := hook.Do("extensions.tools.invoke", []any{t, arguments}, func(c *hook.Call) error {
		def := t
		if len(c.Args) > 0 {
			if tt, ok := c.Args[0].(Tool); ok {
				def = tt
			}
		}
		args := arguments
		if len(c.Args) > 1 {
			if a, ok := c.Args[1].(map[string]any); ok {
				args = a
			}
		}
		if args == nil {
			args = map[string]any{}
		}
		r, rerr := callTool(ctx, def, args)
		c.SetResult(r)
		return rerr
	})
	result, convErr := toResult(res)
	if err != nil {
		return result, err
	}
	if convErr != nil {
		return Result{}, convErr
	}
	return result, nil
}

func callTool(ctx context.Context, t Tool, args map[string]any) (r Result, err error) {
	defer func() {
		if p := recover(); p != nil {
			r = Result{}
			err = fmt.Errorf("%v", p)
		}
	}()
	if t.Run == nil {
		return Result{}, fmt.Errorf("AttributeError: 'NoneType' object is not callable")
	}
	return t.Run(ctx, args)
}

func toResult(v any) (Result, error) {
	switch x := v.(type) {
	case Result:
		if x.Extras == nil {
			x.Extras = map[string]any{}
		}
		return x, nil
	case *Result:
		if x == nil {
			return Result{OK: BoolPtr(true), Extras: map[string]any{}}, nil
		}
		r := *x
		if r.Extras == nil {
			r.Extras = map[string]any{}
		}
		return r, nil
	case string:
		return Result{Text: x, OK: BoolPtr(true), Extras: map[string]any{}}, nil
	case nil:
		return Result{OK: BoolPtr(true), Extras: map[string]any{}}, nil
	default:
		return Result{}, fmt.Errorf("TypeError: unsupported tool result type %T", v)
	}
}

// Run runs one tool call of the model as a step and returns the result as
// text, also when it failed. Extended targets: extensions.tools.start, finish,
// title, invoke, shorten and list_tools.
//
// A call whose tool returned context.Canceled still returns: its partial text
// (the Result.Text it returned with the error) and INTERRUPTED, with ok false.
func Run(ctx context.Context, call map[string]any) string {
	result, step, name := runCall(ctx, call)
	if step == nil {
		step = Start(nameOrQuestion(name), "")
	}
	step.Output = result.Text
	Finish(step, result.OK)
	return Shorten(result.Text)
}

func nameOrQuestion(name string) string {
	if name == "" {
		return "?"
	}
	return name
}

func runCall(ctx context.Context, call map[string]any) (result Result, step *Step, name string) {
	fail := func(msg string) (Result, *Step, string) {
		return Result{Text: msg, OK: BoolPtr(false), Extras: map[string]any{}}, nil, name
	}
	defer func() {
		if p := recover(); p != nil {
			result = Result{Text: fmt.Sprintf("Error: %v", p), OK: BoolPtr(false), Extras: map[string]any{}}
		}
	}()

	tools := List()
	fnRaw, ok := call["function"]
	if !ok {
		return fail("Error: 'function'")
	}
	fn, ok := fnRaw.(map[string]any)
	if !ok {
		return fail("Error: 'function'")
	}
	nameRaw, ok := fn["name"]
	if !ok {
		return fail("Error: 'name'")
	}
	nameVal, isString := nameRaw.(string)
	if !isString {
		return fail(fmt.Sprintf("Error: Unknown tool %s. The tools are: %s", pyRepr(nameRaw), strings.Join(orderedNames(tools), ", ")))
	}
	name = nameVal
	def, exists := tools[name]
	if !exists {
		return fail(fmt.Sprintf("Error: Unknown tool %s. The tools are: %s", pyRepr(name), strings.Join(orderedNames(tools), ", ")))
	}

	argText := "{}"
	if av, has := fn["arguments"]; has && av != nil {
		s, isStr := av.(string)
		if !isStr {
			return fail("Error: the JSON object must be str, bytes or bytearray, not " + pyTypeName(av))
		}
		if s != "" {
			argText = s
		}
	}
	args, keys, err := decodeArguments(argText)
	if err != nil {
		return fail("Error: " + err.Error())
	}
	step = Start(titleImpl(name, args, keys), name)
	result, err = Invoke(WithStep(ctx, step), def, args)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			parts := make([]string, 0, 2)
			if result.Text != "" {
				parts = append(parts, result.Text)
			}
			parts = append(parts, INTERRUPTED)
			result = Result{Text: strings.Join(parts, "\n"), OK: BoolPtr(false), Extras: map[string]any{}}
		} else {
			result = Result{Text: "Error: " + err.Error(), OK: BoolPtr(false), Extras: map[string]any{}}
		}
	}
	if result.Extras == nil {
		result.Extras = map[string]any{}
	}
	return result, step, name
}

func pyTypeName(v any) string {
	switch v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case json.Number:
		return "float"
	case string:
		return "str"
	case []any:
		return "list"
	case map[string]any:
		return "dict"
	default:
		return fmt.Sprintf("%T", v)
	}
}

func pyRepr(v any) string {
	switch x := v.(type) {
	case string:
		if strings.Contains(x, "'") && !strings.Contains(x, `"`) {
			return `"` + x + `"`
		}
		return "'" + strings.ReplaceAll(x, "'", `\'`) + "'"
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case json.Number:
		return x.String()
	default:
		return fmt.Sprint(x)
	}
}

// decodeArguments parses a tool call's JSON arguments object, keeping numbers
// as json.Number and returning top-level keys in their JSON order, which the
// default Title uses like Python's argument dict insertion order.
func decodeArguments(text string) (map[string]any, []string, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, nil, fmt.Errorf("arguments must be a JSON object")
	}
	args := map[string]any{}
	keys := []string{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, nil, err
		}
		k, ok := kt.(string)
		if !ok {
			return nil, nil, fmt.Errorf("invalid object key")
		}
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, nil, err
		}
		if _, seen := args[k]; !seen {
			keys = append(keys, k)
		}
		args[k] = v
	}
	if _, err := dec.Token(); err != nil {
		return nil, nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return nil, nil, fmt.Errorf("Extra data")
		}
		return nil, nil, err
	}
	return args, keys, nil
}
