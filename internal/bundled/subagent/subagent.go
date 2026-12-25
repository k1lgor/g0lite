// Package subagent ports the bundled g0lite subagent plugin: the model can
// delegate independent subtasks to parallel child agents (default cap 3,
// configurable up to 16) and receives one combined result to synthesize.
//
// Each task runs in its own `g0lite --isolated pipe` child process with a
// fresh chat and shell in the same working folder. Tasks declare exclusive
// write scopes (paths relative to the working folder); the tool rejects
// overlapping scopes before spawning anything, the child preamble repeats the
// rule, and after the run a git-based check warns about files changed outside
// the declared scopes. Concurrency is capped at subagents.max (default 3,
// maximum 16) across the process.
//
// Hooks and tool:
//
//	subagent                       tool; up to subagents.max parallel tasks, combined result
//	extensions.agent.sections      after; adds the "subagent" section from
//	                               config.Prompt("subagent")
//	extensions.tools.title         after; "N tasks" (shown after the tool name)
//	extensions.progress.under      after; task tree under the subagent row
//	extensions.tools.finish        after at order 1; drops the step's run state
package subagent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/progress"
	"github.com/k1lgor/g0lite/internal/termtext"
	"github.com/k1lgor/g0lite/internal/tool"
	"github.com/k1lgor/g0lite/internal/ui"
)

const (
	childEnvVar  = "G0LITE_SUBAGENT_CHILD"
	defaultMax   = 3
	hardMax      = 16
	perTaskLimit = 6000
)

const fallbackToolDescription = `Run up to {max} independent subtasks in parallel as subagents in the same folder.
Each task is {title, prompt, write?}; write lists the files or folders (ending with /) that subagent may modify, omit it for read-only. Write scopes must not overlap. Waits for all tasks and returns one combined result.`

type taskSpec struct {
	Title  string
	Prompt string
	Scopes []string
}

type childResult struct {
	Title   string
	Session string
	Answer  string
	Err     string
	OK      bool
}

// updateFn reports one task's live state and detail to its tree row.
type updateFn func(state, detail string)

const (
	stateWaiting = "waiting"
	stateRunning = "running"
	stateOK      = "ok"
	stateFailed  = "failed"
)

type taskStatus struct {
	State  string
	Detail string
}

type runStatus struct {
	mu   sync.Mutex
	rows []taskStatus
}

func newRunStatus(tasks []taskSpec) *runStatus {
	rows := make([]taskStatus, len(tasks))
	for i := range rows {
		rows[i] = taskStatus{State: stateWaiting}
	}
	return &runStatus{rows: rows}
}

func (r *runStatus) set(i int, state, detail string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if i < 0 || i >= len(r.rows) {
		return
	}
	r.rows[i] = taskStatus{State: state, Detail: detail}
}

func (r *runStatus) snapshot() []taskStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]taskStatus(nil), r.rows...)
}

type runEntry struct {
	tasks  []taskSpec
	status *runStatus
}

var (
	mu         sync.Mutex
	registered bool
	slots      chan struct{}

	runsMu sync.Mutex
	runs   = map[*tool.Step]*runEntry{}
)

// Register installs the subagent tool, prompt section and title hook. In a
// child process (G0LITE_SUBAGENT_CHILD=1) it registers nothing, so subagents
// cannot spawn subagents. It is idempotent.
func Register() {
	if os.Getenv(childEnvVar) == "1" {
		return
	}
	mu.Lock()
	if registered {
		mu.Unlock()
		return
	}
	registered = true
	limit := maxConcurrent()
	slots = make(chan struct{}, limit)
	mu.Unlock()
	desc, err := config.Prompt("subagent-tool")
	if err != nil || strings.TrimSpace(desc) == "" {
		desc = fallbackToolDescription
	}
	desc = strings.ReplaceAll(desc, "{max}", strconv.Itoa(limit))
	tool.Register(tool.Tool{
		Name:        "subagent",
		Description: desc,
		Parameters:  parameters(limit),
		Run:         runSubagent,
	})
	hook.After("extensions.agent.sections", 0, promptSection)
	hook.After("extensions.tools.title", 0, toolTitle)
	hook.After("extensions.progress.under", 0, underRows)
	// Order 1: runs after progress.finishStep (order 0) printed the final tree.
	hook.After("extensions.tools.finish", 1, cleanupRun)
}

func resetForTest() {
	mu.Lock()
	registered = false
	slots = nil
	mu.Unlock()
	runsMu.Lock()
	runs = map[*tool.Step]*runEntry{}
	runsMu.Unlock()
	runTask = runChild
}

func registerRun(step *tool.Step, tasks []taskSpec, status *runStatus) {
	runsMu.Lock()
	runs[step] = &runEntry{tasks: append([]taskSpec(nil), tasks...), status: status}
	runsMu.Unlock()
}

func lookupRun(step *tool.Step) *runEntry {
	runsMu.Lock()
	defer runsMu.Unlock()
	return runs[step]
}

func cleanupRun(c *hook.Call) {
	if len(c.Args) == 0 {
		return
	}
	step, _ := c.Args[0].(*tool.Step)
	if step == nil {
		return
	}
	runsMu.Lock()
	delete(runs, step)
	runsMu.Unlock()
}

// underRows adds the per-task tree under a running or finished subagent row.
func underRows(c *hook.Call) {
	if c.Err != nil || len(c.Args) == 0 {
		return
	}
	step, _ := c.Args[0].(*tool.Step)
	if step == nil || step.Tool != "subagent" {
		return
	}
	width := 0
	if len(c.Args) > 1 {
		if n, ok := jsonv.AsInt(c.Args[1]); ok {
			width = int(n)
		}
	}
	entry := lookupRun(step)
	if entry == nil || entry.status == nil {
		return
	}
	lines := statusLines(entry.tasks, entry.status.snapshot(), width)
	if len(lines) == 0 {
		return
	}
	switch rows := c.Result.(type) {
	case []string:
		c.SetResult(append(rows, lines...))
	case []any:
		out := append([]any{}, rows...)
		for _, line := range lines {
			out = append(out, line)
		}
		c.SetResult(out)
	default:
		c.SetResult(lines)
	}
}

func statusLines(tasks []taskSpec, rows []taskStatus, width int) []string {
	if len(tasks) == 0 {
		return nil
	}
	out := make([]string, 0, len(tasks))
	for i, t := range tasks {
		if i >= len(rows) {
			break
		}
		glyph := "  ├ "
		if i == len(tasks)-1 {
			glyph = "  └ "
		}
		st := rows[i]
		title := oneLine(t.Title, 40)
		detail := strings.TrimSpace(st.Detail)
		if st.State == stateWaiting && detail == "" {
			detail = "queued"
		}
		var b strings.Builder
		b.WriteString(ui.Paint(glyph, "muted", false))
		b.WriteString(statusMark(st.State))
		b.WriteString(" ")
		b.WriteString(ui.Paint(title, "primary", true))
		if detail != "" {
			b.WriteString(ui.Paint(": ", "muted", false))
			color := "muted"
			if st.State == stateFailed {
				color = "error"
			}
			b.WriteString(ui.Paint(oneLine(detail, 80), color, false))
		}
		line := b.String()
		if width > 0 {
			line = termtext.Cut(line, width)
		}
		out = append(out, line+ui.CUT)
	}
	return out
}

func statusMark(state string) string {
	switch state {
	case stateOK:
		return ui.Paint("✔", "success", false)
	case stateFailed:
		return ui.Paint("✖", "error", false)
	case stateWaiting:
		return ui.Paint("◌", "warning", false)
	default:
		return progress.RunningMark()
	}
}

func answerPreview(answer string) string {
	for _, line := range strings.Split(answer, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return oneLine(t, 80)
		}
	}
	return ""
}

func failurePreview(errText string) string {
	if msg := oneLine(errText, 80); msg != "" {
		return msg
	}
	return "failed"
}

// maxConcurrent reads subagents.max, clamped to 1..hardMax (default defaultMax).
func maxConcurrent() int {
	settings, err := config.Load()
	if err == nil {
		if m, ok := settings["subagents"].(map[string]any); ok {
			if n, ok := jsonv.AsInt(m["max"]); ok {
				if n < 1 {
					n = 1
				}
				if n > hardMax {
					n = hardMax
				}
				return int(n)
			}
		}
	}
	return defaultMax
}

const parametersJSON = `{
  "type": "object",
  "properties": {
    "tasks": {
      "type": "array",
      "description": "1-{max} independent subtasks to run in parallel.",
      "minItems": 1,
      "maxItems": {max},
      "items": {
        "type": "object",
        "properties": {
          "title": {"type": "string", "description": "Short name for progress and the combined result."},
          "prompt": {"type": "string", "description": "Complete, self-contained task for the subagent: it does not see this conversation."},
          "write": {
            "type": "array",
            "items": {"type": "string"},
            "description": "Exclusive paths this subagent may modify, relative to the working folder: files, or folders ending with '/'. Omit for a read-only task."
          }
        },
        "required": ["title", "prompt"]
      }
    }
  },
  "required": ["tasks"]
}`

func parameters(limit int) map[string]any {
	text := strings.ReplaceAll(parametersJSON, "{max}", strconv.Itoa(limit))
	obj, err := jsonv.ParseObject(text, "subagent parameters")
	if err != nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return obj
}

func promptSection(c *hook.Call) {
	if c.Extras == nil {
		c.Extras = map[string]any{}
	}
	if c.Extras["subagent.section"] == true {
		return
	}
	c.Extras["subagent.section"] = true
	if c.Err != nil {
		return
	}
	text, err := config.Prompt("subagent")
	if err != nil {
		c.SetError(err)
		return
	}
	text = strings.ReplaceAll(text, "{max}", strconv.Itoa(maxConcurrent()))
	switch parts := c.Result.(type) {
	case map[string]string:
		parts["subagent"] = text
	case map[string]any:
		parts["subagent"] = text
	default:
		c.SetResult(map[string]string{"subagent": text})
	}
}

func toolTitle(c *hook.Call) {
	if len(c.Args) < 2 {
		return
	}
	name, _ := c.Args[0].(string)
	if name != "subagent" {
		return
	}
	args, _ := c.Args[1].(map[string]any)
	n := 0
	if list, ok := args["tasks"].([]any); ok {
		n = len(list)
	}
	if n <= 0 {
		return
	}
	word := "tasks"
	if n == 1 {
		word = "task"
	}
	c.SetResult(fmt.Sprintf("%d %s", n, word))
}

func runSubagent(ctx context.Context, args map[string]any) (tool.Result, error) {
	tasks, err := parseTasks(args)
	if err != nil {
		return tool.Result{}, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}
	status := newRunStatus(tasks)
	if step := tool.StepFrom(ctx); step != nil {
		registerRun(step, tasks, status)
	}
	before := takeSnapshot(ctx, cwd)
	results := make([]childResult, len(tasks))
	var wg sync.WaitGroup
	for i, t := range tasks {
		wg.Add(1)
		go func(i int, t taskSpec) {
			defer wg.Done()
			results[i].Title = t.Title
			if !withSlot(ctx, func() {
				status.set(i, stateRunning, "")
				r := runTask(ctx, cwd, t, func(state, detail string) {
					status.set(i, state, detail)
				})
				if r.Title == "" {
					r.Title = t.Title
				}
				results[i] = r
				if r.OK {
					status.set(i, stateOK, answerPreview(r.Answer))
				} else {
					status.set(i, stateFailed, failurePreview(r.Err))
				}
			}) {
				results[i].Err = "interrupted"
				status.set(i, stateFailed, "interrupted")
			}
		}(i, t)
	}
	wg.Wait()
	warnings := []string(nil)
	checked := false
	if ctx.Err() == nil && before.ok {
		after := takeSnapshot(ctx, cwd)
		if after.ok {
			checked = true
			warnings = changedOutside(before, after, tasks, cwd)
		}
	}
	ok := true
	for _, r := range results {
		if !r.OK {
			ok = false
			break
		}
	}
	text := combineResults(results, warnings, checked)
	if ctx.Err() != nil {
		return tool.Result{Text: text, OK: tool.BoolPtr(false)}, ctx.Err()
	}
	return tool.Result{Text: text, OK: tool.BoolPtr(ok)}, nil
}

// withSlot runs fn while holding one of the process-wide subagent slots. It
// returns false without running fn when ctx is canceled while waiting.
func withSlot(ctx context.Context, fn func()) bool {
	mu.Lock()
	s := slots
	mu.Unlock()
	if s != nil {
		select {
		case s <- struct{}{}:
			defer func() { <-s }()
		case <-ctx.Done():
			return false
		}
	}
	fn()
	return true
}

func parseTasks(args map[string]any) ([]taskSpec, error) {
	limit := maxConcurrent()
	raw, ok := args["tasks"]
	if !ok {
		return nil, fmt.Errorf("subagent requires tasks: a JSON array of 1-%d objects", limit)
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("subagent: tasks must be a JSON array of 1-%d objects", limit)
	}
	if len(list) == 0 {
		return nil, errors.New("subagent: tasks must have at least 1 task")
	}
	if len(list) > limit {
		return nil, fmt.Errorf("subagent: at most %d tasks per call (got %d)", limit, len(list))
	}
	tasks := make([]taskSpec, 0, len(list))
	for i, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("subagent: task %d must be an object with title, prompt and optional write", i+1)
		}
		prompt, _ := m["prompt"].(string)
		prompt = strings.TrimSpace(prompt)
		if prompt == "" {
			return nil, fmt.Errorf("subagent: task %d needs a prompt", i+1)
		}
		title, _ := m["title"].(string)
		title = oneLine(title, 80)
		if title == "" {
			title = fallbackTitle(prompt, i+1)
		}
		scopes, err := parseScopes(m["write"])
		if err != nil {
			return nil, fmt.Errorf("subagent: task %d (%s): %w", i+1, title, err)
		}
		tasks = append(tasks, taskSpec{Title: title, Prompt: prompt, Scopes: scopes})
	}
	if err := checkOverlaps(tasks); err != nil {
		return nil, err
	}
	return tasks, nil
}

func checkOverlaps(tasks []taskSpec) error {
	for i := range tasks {
		for j := i + 1; j < len(tasks); j++ {
			for _, a := range tasks[i].Scopes {
				for _, b := range tasks[j].Scopes {
					if overlaps(a, b) {
						path := b
						if within(b, a) {
							path = a
						}
						return fmt.Errorf("subagent: write scopes overlap: %q is in both %q and %q; give every task disjoint paths or make one read-only", path, tasks[i].Title, tasks[j].Title)
					}
				}
			}
		}
	}
	return nil
}

func fallbackTitle(prompt string, n int) string {
	first, _, _ := strings.Cut(prompt, "\n")
	first = oneLine(first, 40)
	if first == "" {
		return fmt.Sprintf("task %d", n)
	}
	return first
}

func combineResults(results []childResult, warnings []string, checked bool) string {
	okCount := 0
	for _, r := range results {
		if r.OK {
			okCount++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Subagent results (%d/%d ok", okCount, len(results))
	if okCount < len(results) {
		fmt.Fprintf(&b, ", %d failed", len(results)-okCount)
	}
	b.WriteString(")\n")
	for i, r := range results {
		title := oneLine(r.Title, 80)
		if title == "" {
			title = fmt.Sprintf("task %d", i+1)
		}
		fmt.Fprintf(&b, "\n== %d. %s", i+1, title)
		if r.Session != "" {
			fmt.Fprintf(&b, " (session %s)", r.Session)
		}
		if r.OK {
			b.WriteString(" ==\n")
			b.WriteString(clipAnswer(r.Answer, r.Session))
			b.WriteString("\n")
		} else {
			b.WriteString(" — FAILED")
			if msg := oneLine(r.Err, 300); msg != "" {
				b.WriteString(": " + msg)
			}
			b.WriteString(" ==\n")
		}
	}
	if checked {
		if len(warnings) > 0 {
			b.WriteString("\nScope check: WARNING: files changed outside any declared write scope: " + strings.Join(warnings, ", ") + "\n")
		} else {
			b.WriteString("\nScope check: no writes outside declared scopes.\n")
		}
	}
	if len(results) > 0 {
		b.WriteString("\nSynthesize these results into one answer for the user: key findings, disagreements and failures. Do not repeat the raw sections.\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func clipAnswer(s, session string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "(no reply)"
	}
	runes := []rune(s)
	if len(runes) <= perTaskLimit {
		return s
	}
	notice := "\n[... truncated ...]"
	if session != "" {
		notice = fmt.Sprintf("\n[... truncated; full reply in session %s ...]", session)
	}
	return string(runes[:perTaskLimit]) + notice
}

// oneLine collapses text to one flat line and cuts it to limit runes.
func oneLine(s string, limit int) string {
	s = tool.Flat(s)
	runes := []rune(s)
	if limit > 0 && len(runes) > limit {
		if limit > 1 {
			return string(runes[:limit-1]) + "…"
		}
		return string(runes[:limit])
	}
	return s
}
