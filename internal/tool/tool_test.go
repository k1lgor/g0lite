package tool

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/k1lgor/g0lite/internal/hook"
)

func resetRegistry() {
	regMu.Lock()
	registry = map[string]Tool{}
	order = nil
	regMu.Unlock()
}

func resetAll() {
	hook.Reset()
	resetRegistry()
}

func registerFake(name string, fn func(ctx context.Context, args map[string]any) (Result, error)) {
	Register(Tool{
		Name:        name,
		Description: name + " tool",
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
		Run:         fn,
	})
}

func TestShorten(t *testing.T) {
	resetAll()
	if got := Shorten("short"); got != "short" {
		t.Fatalf("Shorten(short) = %q", got)
	}
	exact := strings.Repeat("a", LIMIT)
	if got := Shorten(exact); got != exact {
		t.Fatalf("Shorten at LIMIT changed text (len %d)", len(got))
	}
	long := strings.Repeat("é", LIMIT+1)
	got := Shorten(long)
	half := LIMIT / 2
	want := strings.Repeat("é", half) + "\n[... output shortened ...]\n" + strings.Repeat("é", half)
	if got != want {
		t.Fatalf("Shorten long text mismatch: got %d runes, want %d", len([]rune(got)), len([]rune(want)))
	}
}

func TestFlat(t *testing.T) {
	resetAll()
	cases := []struct{ in, want string }{
		{"hello", "hello"},
		{"  a\tb\n c\r\nd  ", "a b c d"},
		{"x\x03y", "x^Cy"},
		{"\x00", "^@"},
		{"\x1b", "^["},
		{"\x7f", "^?"},
		{"\u009b", `\x9b`},
		{"a\u0085b", "a b"},
		{"a\u00a0b", "a b"},
		{"a\u001cb", "a b"},
		{"a\u200bb", "ab"},
		{"caf\u00e9 \u4e16\u754c", "caf\u00e9 \u4e16\u754c"},
		{"", ""},
		{" \n\t ", ""},
	}
	for _, c := range cases {
		if got := Flat(c.in); got != c.want {
			t.Errorf("Flat(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestTitle(t *testing.T) {
	resetAll()
	args := map[string]any{"z": "one", "a": "two", "n": 3, "empty": ""}
	if got := Title("mytool", args); got != "two one" {
		t.Fatalf("Title default = %q, want sorted string values", got)
	}
	if got := Title("mytool", map[string]any{"n": 3}); got != "mytool" {
		t.Fatalf("Title no strings = %q, want tool name", got)
	}
	if got := Title("", nil); got != "" {
		t.Fatalf("Title empty = %q, want empty", got)
	}
	hook.After("extensions.tools.title", 0, func(c *hook.Call) {
		name := c.Args[0].(string)
		a := c.Args[1].(map[string]any)
		if name == "terminal" && a["command"] == nil && a["input"] == nil {
			c.Result = fmt.Sprintf("Waiting for session %v", a["session"])
		}
	})
	if got := Title("terminal", map[string]any{"session": 2}); got != "Waiting for session 2" {
		t.Fatalf("Title hook = %q", got)
	}
}

func TestRunPreservesArgumentOrderInTitle(t *testing.T) {
	resetAll()
	var stepText string
	hook.After("extensions.tools.start", 0, func(c *hook.Call) {
		if s, ok := c.Result.(*Step); ok {
			stepText = s.Text
		}
	})
	registerFake("order", func(ctx context.Context, args map[string]any) (Result, error) {
		return Result{Text: "ok", OK: BoolPtr(true)}, nil
	})
	out := Run(context.Background(), map[string]any{
		"function": map[string]any{
			"name":      "order",
			"arguments": `{"z":"first","a":"second"}`,
		},
	})
	if out != "ok" {
		t.Fatalf("Run = %q", out)
	}
	if stepText != "first second" {
		t.Fatalf("step title = %q, want JSON argument order", stepText)
	}
}

func TestRunCarriesStepInContext(t *testing.T) {
	resetAll()
	var got *Step
	registerFake("probe", func(ctx context.Context, args map[string]any) (Result, error) {
		got = StepFrom(ctx)
		return Result{Text: "ok", OK: BoolPtr(true)}, nil
	})
	if StepFrom(context.Background()) != nil {
		t.Fatal("plain context has a step")
	}
	if out := Run(context.Background(), map[string]any{"function": map[string]any{"name": "probe", "arguments": "{}"}}); out != "ok" {
		t.Fatalf("Run = %q", out)
	}
	if got == nil || got.Tool != "probe" {
		t.Fatalf("step in context = %#v", got)
	}
	if got := StepFrom(WithStep(nil, got)); got == nil || got.Tool != "probe" {
		t.Fatal("WithStep(nil) lost the step")
	}
}

func TestRunSuccessAndStep(t *testing.T) {
	resetAll()
	var step *Step
	hook.After("extensions.tools.start", 0, func(c *hook.Call) {
		if s, ok := c.Result.(*Step); ok {
			step = s
		}
	})
	var gotArgs map[string]any
	registerFake("echo", func(ctx context.Context, args map[string]any) (Result, error) {
		gotArgs = args
		return Result{Text: "said " + args["text"].(string), OK: BoolPtr(true)}, nil
	})
	out := Run(context.Background(), map[string]any{
		"function": map[string]any{
			"name":      "echo",
			"arguments": `{"text":"hi","n":42}`,
		},
	})
	if out != "said hi" {
		t.Fatalf("Run = %q", out)
	}
	if n, ok := gotArgs["n"].(interface{ String() string }); !ok || n.String() != "42" {
		t.Fatalf("number argument not kept exact: %#v", gotArgs["n"])
	}
	if step == nil {
		t.Fatal("start hook did not see step")
	}
	if step.Text != "hi" || step.Tool != "echo" {
		t.Fatalf("step text/tool = %q/%q", step.Text, step.Tool)
	}
	if step.OK == nil || !*step.OK {
		t.Fatalf("step.OK = %v, want true", step.OK)
	}
	if step.Output != "said hi" {
		t.Fatalf("step.Output = %q", step.Output)
	}
	if step.Took == nil || *step.Took < 0 {
		t.Fatalf("step.Took = %v", step.Took)
	}
}

func TestRunStringResultDefaultsOK(t *testing.T) {
	resetAll()
	registerFake("str", func(ctx context.Context, args map[string]any) (Result, error) {
		return Result{Text: "plain", OK: BoolPtr(true)}, nil
	})
	// A hook that answers in place with a plain string is wrapped like Python's Result(result).
	hook.Before("extensions.tools.invoke", 0, func(c *hook.Call) {
		c.SetResult("direct")
	})
	var step *Step
	hook.After("extensions.tools.finish", 0, func(c *hook.Call) {
		if s, ok := c.Args[0].(*Step); ok {
			step = s
		}
	})
	if got := Run(context.Background(), map[string]any{"function": map[string]any{"name": "str", "arguments": ""}}); got != "direct" {
		t.Fatalf("Run = %q, want direct", got)
	}
	if step == nil || step.OK == nil || !*step.OK || step.Output != "direct" {
		t.Fatalf("step = %#v", step)
	}
}

func TestRunNilOKStaysRunning(t *testing.T) {
	resetAll()
	registerFake("bg", func(ctx context.Context, args map[string]any) (Result, error) {
		return Result{Text: "still going"}, nil
	})
	var step *Step
	hook.After("extensions.tools.finish", 0, func(c *hook.Call) {
		step = c.Args[0].(*Step)
	})
	if got := Run(context.Background(), map[string]any{"function": map[string]any{"name": "bg", "arguments": "{}"}}); got != "still going" {
		t.Fatalf("Run = %q", got)
	}
	if step == nil || step.OK != nil {
		t.Fatalf("step.OK = %v, want nil", step)
	}
	if step.Took == nil {
		t.Fatal("step.Took not set")
	}
}

func TestRunUnknownTool(t *testing.T) {
	resetAll()
	registerFake("alpha", func(ctx context.Context, args map[string]any) (Result, error) { return Result{}, nil })
	registerFake("beta", func(ctx context.Context, args map[string]any) (Result, error) { return Result{}, nil })
	var step *Step
	hook.After("extensions.tools.finish", 0, func(c *hook.Call) {
		step = c.Args[0].(*Step)
	})
	out := Run(context.Background(), map[string]any{
		"function": map[string]any{"name": "gamma", "arguments": "{not json"},
	})
	want := "Error: Unknown tool 'gamma'. The tools are: alpha, beta"
	if out != want {
		t.Fatalf("Run unknown = %q, want %q", out, want)
	}
	if step == nil || step.Tool != "" || step.Text != "gamma" || step.Output != want {
		t.Fatalf("step = %#v", step)
	}
	if step.OK == nil || *step.OK {
		t.Fatalf("step.OK = %v, want false", step.OK)
	}
}

func TestRunArgumentsErrors(t *testing.T) {
	resetAll()
	registerFake("noop", func(ctx context.Context, args map[string]any) (Result, error) {
		t.Fatal("tool should not run")
		return Result{}, nil
	})
	cases := []map[string]any{
		{},
		{"function": "bad"},
		{"function": map[string]any{}},
		{"function": map[string]any{"name": "noop", "arguments": "{bad"}},
		{"function": map[string]any{"name": "noop", "arguments": "[]"}},
		{"function": map[string]any{"name": "noop", "arguments": `{"a":1} trailing`}},
		{"function": map[string]any{"name": "noop", "arguments": map[string]any{}}},
	}
	for _, call := range cases {
		out := Run(context.Background(), call)
		if !strings.HasPrefix(out, "Error: ") {
			t.Errorf("Run(%v) = %q, want Error: prefix", call, out)
		}
	}
	// Missing or empty arguments default to {}.
	var gotArgs map[string]any
	registerFake("collect", func(ctx context.Context, args map[string]any) (Result, error) {
		gotArgs = args
		return Result{Text: "ok", OK: BoolPtr(true)}, nil
	})
	if out := Run(context.Background(), map[string]any{"function": map[string]any{"name": "collect"}}); out != "ok" {
		t.Fatalf("Run missing arguments = %q", out)
	}
	if gotArgs == nil || len(gotArgs) != 0 {
		t.Fatalf("args = %#v, want empty object", gotArgs)
	}
}

func TestRunToolErrorAndPanic(t *testing.T) {
	resetAll()
	registerFake("fail", func(ctx context.Context, args map[string]any) (Result, error) {
		return Result{Text: "ignored"}, errors.New("boom")
	})
	registerFake("panic", func(ctx context.Context, args map[string]any) (Result, error) {
		panic("kaboom")
	})
	registerFake("nilrun", nil)
	var step *Step
	hook.After("extensions.tools.finish", 0, func(c *hook.Call) {
		step = c.Args[0].(*Step)
	})
	if got := Run(context.Background(), map[string]any{"function": map[string]any{"name": "fail", "arguments": "{}"}}); got != "Error: boom" {
		t.Fatalf("Run error = %q", got)
	}
	if step.OK == nil || *step.OK || step.Tool != "fail" {
		t.Fatalf("step = %#v", step)
	}
	if got := Run(context.Background(), map[string]any{"function": map[string]any{"name": "panic", "arguments": "{}"}}); got != "Error: kaboom" {
		t.Fatalf("Run panic = %q", got)
	}
	if got := Run(context.Background(), map[string]any{"function": map[string]any{"name": "nilrun", "arguments": "{}"}}); !strings.HasPrefix(got, "Error: ") {
		t.Fatalf("Run nil run = %q", got)
	}
}

func TestRunCanceled(t *testing.T) {
	resetAll()
	registerFake("partial", func(ctx context.Context, args map[string]any) (Result, error) {
		return Result{Text: "output so far"}, context.Canceled
	})
	registerFake("empty", func(ctx context.Context, args map[string]any) (Result, error) {
		return Result{}, fmt.Errorf("wrapped: %w", context.Canceled)
	})
	var step *Step
	hook.After("extensions.tools.finish", 0, func(c *hook.Call) {
		step = c.Args[0].(*Step)
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := Run(ctx, map[string]any{"function": map[string]any{"name": "partial", "arguments": "{}"}})
	want := "output so far\n[Interrupted by the user]"
	if got != want {
		t.Fatalf("Run canceled = %q, want %q", got, want)
	}
	if step == nil || step.OK == nil || *step.OK || step.Output != want {
		t.Fatalf("step = %#v", step)
	}
	got = Run(ctx, map[string]any{"function": map[string]any{"name": "empty", "arguments": "{}"}})
	if got != "[Interrupted by the user]" {
		t.Fatalf("Run canceled empty = %q", got)
	}
	// A canceled call's result is still shortened like any other.
	registerFake("hugepartial", func(ctx context.Context, args map[string]any) (Result, error) {
		return Result{Text: strings.Repeat("x", LIMIT+10)}, context.Canceled
	})
	got = Run(ctx, map[string]any{"function": map[string]any{"name": "hugepartial", "arguments": "{}"}})
	if !strings.Contains(got, "[... output shortened ...]") {
		t.Fatalf("shortened canceled result missing marker")
	}
}

func TestInvokeHookCanChangeArgsAndAnswer(t *testing.T) {
	resetAll()
	registerFake("sum", func(ctx context.Context, args map[string]any) (Result, error) {
		return Result{Text: fmt.Sprint(args["a"]) + "+" + fmt.Sprint(args["b"]), OK: BoolPtr(true)}, nil
	})
	hook.Before("extensions.tools.invoke", 0, func(c *hook.Call) {
		m := c.Args[1].(map[string]any)
		m["b"] = "changed"
	})
	res, err := Invoke(context.Background(), List()["sum"], map[string]any{"a": "1", "b": "2"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "1+changed" {
		t.Fatalf("Invoke changed args = %q", res.Text)
	}
	hook.Reset()
	registerFake("sum", func(ctx context.Context, args map[string]any) (Result, error) {
		t.Fatal("original should be skipped")
		return Result{}, nil
	})
	hook.Before("extensions.tools.invoke", 0, func(c *hook.Call) { c.SetResult(Result{Text: "answered", OK: BoolPtr(false)}) })
	res, err = Invoke(context.Background(), List()["sum"], nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "answered" || res.OK == nil || *res.OK {
		t.Fatalf("Invoke answered = %#v", res)
	}
}

func TestStartFinishGroupAndShortenHooks(t *testing.T) {
	resetAll()
	var started *Step
	hook.After("extensions.tools.start", 0, func(c *hook.Call) {
		started = c.Result.(*Step)
		started.Extras["mark"] = true
	})
	s := Start("a\nb\x03", "toolX")
	if s.Text != "a b^C" || s.Tool != "toolX" {
		t.Fatalf("Start = %#v", s)
	}
	if started != s || s.Extras["mark"] != true || s.Began.IsZero() {
		t.Fatalf("Start hook/fields = %#v", s)
	}
	var finished *Step
	hook.After("extensions.tools.finish", 0, func(c *hook.Call) {
		finished = c.Args[0].(*Step)
	})
	Finish(s, BoolPtr(false))
	if s.OK == nil || *s.OK || s.Took == nil {
		t.Fatalf("Finish fields = %#v", s)
	}
	if finished != s {
		t.Fatal("finish hook did not see step")
	}
	var grouped = -1
	hook.After("extensions.tools.group", 0, func(c *hook.Call) { grouped = c.Args[0].(int) })
	Group(3)
	if grouped != 3 {
		t.Fatalf("Group = %d", grouped)
	}
	hook.After("extensions.tools.shorten", 0, func(c *hook.Call) { c.Result = "short!" })
	if got := Shorten("anything"); got != "short!" {
		t.Fatalf("Shorten hook = %q", got)
	}
}

func TestSchemasAndListHooks(t *testing.T) {
	resetAll()
	registerFake("alpha", func(ctx context.Context, args map[string]any) (Result, error) { return Result{}, nil })
	registerFake("beta", func(ctx context.Context, args map[string]any) (Result, error) { return Result{}, nil })
	schemas := Schemas()
	if len(schemas) != 2 {
		t.Fatalf("Schemas len = %d", len(schemas))
	}
	for i, name := range []string{"alpha", "beta"} {
		fn := schemas[i]["function"].(map[string]any)
		if fn["name"] != name || schemas[i]["type"] != "function" {
			t.Fatalf("schema %d = %#v", i, schemas[i])
		}
	}
	hook.After("extensions.tools.list_tools", 0, func(c *hook.Call) {
		m := c.Result.(map[string]Tool)
		m["added"] = Tool{Name: "added", Description: "from hook", Parameters: map[string]any{}}
	})
	names := orderedNames(List())
	if strings.Join(names, ",") != "alpha,beta,added" {
		t.Fatalf("names = %v", names)
	}
	if len(Schemas()) != 3 {
		t.Fatalf("Schemas after list hook = %d", len(Schemas()))
	}
	hook.After("extensions.tools.schemas", 0, func(c *hook.Call) {
		c.Result = []map[string]any{{"type": "function", "function": map[string]any{"name": "only"}}}
	})
	if got := Schemas(); len(got) != 1 || got[0]["function"].(map[string]any)["name"] != "only" {
		t.Fatalf("Schemas hook = %#v", got)
	}
}
