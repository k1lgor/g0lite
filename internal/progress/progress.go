// Package progress shows the work of the model as it happens: streamed reply
// lines in the scrollback, live rows above the input box, and the status line.
package progress

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/markdown"
	"github.com/k1lgor/g0lite/internal/tool"
	"github.com/k1lgor/g0lite/internal/ui"
)

const (
	shineReach = 3
	shineSpeed = 12
	shineRest  = 10
	beat       = 1.6
	slowSecs   = 10
	peekLines  = 5
	wide       = 400
)

// Modes maps how much of a tool call is shown to its description.
var MODES = map[string]string{
	"minimal": "No tool calls, only what the model does now",
	"compact": "A mark per tool call, in one row",
	"default": "A row per tool call, with what it runs",
	"preview": "The row and the first lines of the output",
}

var modeOrder = []string{"minimal", "compact", "default", "preview"}

var ends = map[string]struct {
	icon, color string
}{
	"Done":        {"✔", "success"},
	"Interrupted": {"■", "primary"},
	"Failed":      {"▲", "error"},
	"Paused":      {"‖", "warning"},
}

var (
	mu        sync.Mutex
	steps     []*tool.Step
	marks     []*tool.Step
	together  = [2]int{0, 0}
	reply     string
	partial   bool
	fenced    bool
	doing     string
	tail      = "blank"
	modelName string
	started   float64
	held      float64
	tokens    = [3]int64{}
	ticker    bool
	stopCh    chan struct{}
	works     int
)

var zero = time.Now()

func mono() float64 { return time.Since(zero).Seconds() }

func span(seconds float64) string {
	total := int64(seconds)
	minutes := total / 60
	secs := total % 60
	if minutes > 0 {
		return fmt.Sprintf("%dm %ds", minutes, secs)
	}
	return fmt.Sprintf("%ds", secs)
}

func tint(step *tool.Step, text string) string {
	res, err := hook.Do("extensions.progress.tint", []any{step, text}, func(c *hook.Call) error {
		c.SetResult(ui.Paint(text, "muted", false))
		return nil
	})
	if err == nil {
		if s, ok := res.(string); ok {
			return s
		}
	}
	return ui.Paint(text, "muted", false)
}

func lit(color string, light float64) string {
	code, ok := ui.COLORS[color]
	if !ok {
		return code
	}
	kind, parts, found := strings.Cut(code, ";2;")
	if !found || parts == "" {
		return kind
	}
	nums := strings.Split(parts, ";")
	for i, part := range nums {
		n, err := strconv.Atoi(part)
		if err != nil {
			continue
		}
		v := int(math.Round(float64(n) + float64(255-n)*light))
		nums[i] = strconv.Itoa(v)
	}
	return kind + ";2;" + strings.Join(nums, ";")
}

func shine(text string, now float64) string {
	runes := []rune(text)
	length := float64(len(runes))
	cycle := length + 2*shineReach + shineRest
	at := math.Mod(now*shineSpeed, cycle) - shineReach
	var b strings.Builder
	for i, ch := range runes {
		d := math.Abs(float64(i) - at)
		light := 1 - d/shineReach
		if light < 0 {
			light = 0
		}
		b.WriteString(ui.Paint(string(ch), lit("highlight", light), true))
	}
	return b.String()
}

func glow(now float64) string {
	beatPos := math.Mod(now, beat) / beat * 4
	light := 0.0
	if beatPos < 2 {
		frac := beatPos - math.Floor(beatPos)
		light = 0.6 * math.Pow(1-frac, 2)
	}
	return ui.Paint("◐", lit("highlight", light), false)
}

// RunningMark returns the pulsing mark of a running step, for extension rows.
func RunningMark() string { return glow(mono()) }

func mode() string {
	settings, err := config.Load()
	if err == nil {
		if v, ok := settings["verbosity"].(string); ok {
			if _, good := MODES[v]; good {
				return v
			}
		}
	}
	return "default"
}

func markIcon(step *tool.Step) string {
	if step.Took == nil {
		return glow(mono())
	}
	switch {
	case step.OK == nil:
		return ui.Paint("◌", "warning", false)
	case *step.OK:
		return ui.Paint("✔", "success", false)
	default:
		return ui.Paint("✖", "error", false)
	}
}

func clock(step *tool.Step) string {
	var elapsed float64
	if step.Took != nil {
		elapsed = step.Took.Seconds()
	} else {
		elapsed = time.Since(step.Began).Seconds()
	}
	if elapsed >= slowSecs {
		return span(elapsed)
	}
	return ""
}

func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func shortSpan(d time.Duration) string {
	secs := d.Seconds()
	if secs < 0 {
		secs = 0
	}
	if secs < 10 {
		return fmt.Sprintf("%.1fs", secs)
	}
	return span(secs)
}

func tookText(step *tool.Step) string {
	if step.Took == nil {
		return ""
	}
	return shortSpan(*step.Took)
}

func rowStr(step *tool.Step) string {
	out := markIcon(step) + " "
	if step.Tool != "" {
		out += ui.Paint(step.Tool, "goLight", true) + "  "
	}
	out += tint(step, truncRunes(step.Text, wide)) + ui.CUT
	if took := tookText(step); took != "" {
		meta := ui.Paint(took, "muted", false)
		pad := 2
		if room := width() - inputbox.Cells(out) - inputbox.Cells(meta); room > pad {
			pad = room
		}
		out += strings.Repeat(" ", pad) + meta
	}
	return out
}

func placeOf(step *tool.Step) (int, int) {
	if step.Extras != nil {
		if v, ok := step.Extras["progress.place"]; ok {
			switch p := v.(type) {
			case [2]int:
				return p[0], p[1]
			case []int:
				if len(p) == 2 {
					return p[0], p[1]
				}
			case []any:
				if len(p) == 2 {
					a, _ := jsonv.AsInt(p[0])
					b, _ := jsonv.AsInt(p[1])
					return int(a), int(b)
				}
			}
		}
	}
	for i, s := range steps {
		if s == step {
			return together[1] + i, together[0]
		}
	}
	return together[1], together[0]
}

func dots(shown []*tool.Step, width int) []string {
	var rows []string
	room := 0
	for _, step := range shown {
		took := strings.ReplaceAll(clock(step), " ", "")
		at, count := placeOf(step)
		joined := count > 1 && at > 0
		if room < 2+len(took) {
			rows = append(rows, "")
			room = width
			if !joined {
				room++
			}
		}
		lead := ""
		if joined {
			lead = ui.Paint("─", "muted", false)
		} else if rows[len(rows)-1] != "" {
			lead = " "
		}
		rows[len(rows)-1] += lead + markIcon(step)
		if took != "" {
			rows[len(rows)-1] += ui.Paint(took, "muted", false)
		}
		room -= 2 + len(took)
	}
	// Python: lead = ui.paint("─", "muted") if joined else " " * bool(rows[-1])
	// bool(rows[-1]) checks the existing accumulated string, not rows non-empty;
	// adjust rows that were empty before adding a leading space.
	_ = rows
	return rows
}

func cleanOutputLine(line string) string {
	var clean strings.Builder
	for _, r := range expandTabs(line) {
		if isPrintable(r) {
			clean.WriteRune(r)
		}
	}
	return truncRunes(clean.String(), wide)
}

func outputRole(line string) string {
	lower := strings.ToLower(line)
	for _, word := range []string{"error", "failed", "panic", "fatal", "exception"} {
		if strings.Contains(lower, word) {
			return "error"
		}
	}
	if strings.Contains(lower, "warn") {
		return "warning"
	}
	return "muted"
}

func exitStatus(step *tool.Step) string {
	if step.OK == nil {
		return "still running"
	}
	if *step.OK {
		if step.Tool == "terminal" {
			return "exit 0"
		}
		return ""
	}
	if step.Tool == "terminal" {
		if i := strings.LastIndex(step.Output, "[exit code "); i >= 0 {
			rest := step.Output[i+len("[exit code "):]
			if j := strings.IndexByte(rest, ']'); j > 0 {
				if code := strings.TrimSpace(rest[:j]); code != "" {
					return "exit " + code
				}
			}
		}
	}
	return "failed"
}

// stepUnder asks extensions for the rows shown under a step: the live rows of
// a running tool and its final rows when it finishes. Args are the step and
// the usable width; an After hook appends its rows to the []string result.
func stepUnder(step *tool.Step) []string {
	if step == nil {
		return nil
	}
	res, err := hook.Do("extensions.progress.under", []any{step, width()}, func(c *hook.Call) error {
		c.SetResult([]string{})
		return nil
	})
	if err != nil {
		return nil
	}
	switch v := res.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, it := range v {
			if s, ok := it.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func previewLines(step *tool.Step) []string {
	text := strings.Trim(step.Output, "\n")
	var lines []string
	if text != "" {
		lines = strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n")
	}
	if len(lines) == 0 {
		return nil
	}
	truncated := len(lines) > peekLines
	show := len(lines)
	if truncated {
		show = peekLines - 1
	}
	out := make([]string, 0, show+1)
	for i := 0; i < show; i++ {
		lead := "  ├ "
		if truncated {
			lead = "  │ "
		} else if i == show-1 {
			lead = "  └ "
		}
		out = append(out, ui.Paint(lead+cleanOutputLine(lines[i]), outputRole(lines[i]), false)+ui.CUT)
	}
	if truncated {
		hidden := len(lines) - show
		noun := "lines"
		if hidden == 1 {
			noun = "line"
		}
		parts := []string{fmt.Sprintf("… %d more %s", hidden, noun)}
		if status := exitStatus(step); status != "" {
			parts = append(parts, status)
		}
		role := "muted"
		switch {
		case step.OK == nil:
			role = "warning"
		case !*step.OK:
			role = "error"
		}
		out = append(out, ui.Paint("  └ "+strings.Join(parts, " · "), role, false)+ui.CUT)
	}
	return out
}

func expandTabs(s string) string {
	var b strings.Builder
	col := 0
	for _, r := range s {
		if r == '\t' {
			n := 8 - col%8
			b.WriteString(strings.Repeat(" ", n))
			col += n
		} else {
			b.WriteRune(r)
			col++
		}
	}
	return b.String()
}

func isPrintable(r rune) bool {
	if r == ' ' {
		return true
	}
	return unicode.IsPrint(r)
}

func termSize() (int, int) {
	if w, h := inputbox.TerminalSize(); w > 0 && h > 0 {
		return w, h
	}
	return 80, 24
}

func width() int {
	w, _ := termSize()
	w -= 2
	if w < 1 {
		w = 1
	}
	return w
}

// Width returns the usable progress width (terminal columns minus padding).
func Width() int { return width() }

func line(text string, final bool, active []string) string {
	endsMeta, isEnd := ends[text]
	var head string
	if final || isEnd {
		icon, color := "✻", "highlight"
		if isEnd {
			icon, color = endsMeta.icon, endsMeta.color
		}
		head = ui.Paint(icon+" "+text, color, true)
	} else {
		head = shine(text+"...", mono())
	}
	facts := []string{}
	if final {
		facts = append(facts, ui.Paint(time.Now().Format("15:04"), "muted", false))
	}
	if modelName != "" {
		facts = append(facts, ui.Paint(modelName, "muted", false))
	}
	if len(active) > 0 {
		facts = append(facts, ui.Paint(strings.Join(active, " "), "goLight", false))
	}
	elapsed := mono() - started
	if _, pausedState := ends[doing]; pausedState {
		elapsed = held - started
	}
	facts = append(facts, ui.Paint(span(elapsed), "muted", false))
	if tokens[0] != 0 {
		facts = append(facts, ui.Paint("↻"+ui.Number(tokens[0]), "muted", false))
	}
	if tokens[1] != 0 || tokens[2] != 0 {
		facts = append(facts, ui.Paint("↑"+ui.Number(tokens[1])+" ↓"+ui.Number(tokens[2]), "muted", false))
	}
	return head + "  " + strings.Join(facts, ui.Paint(" · ", "muted", false))
}

func bracket(at int, under bool) string {
	if together[0] < 2 {
		return ""
	}
	last := at == together[0]-1
	var piece string
	switch {
	case under:
		if last {
			piece = " "
		} else {
			piece = "│"
		}
	case at == 0:
		piece = "┌"
	case last:
		piece = "└"
	default:
		piece = "│"
	}
	return "\b" + ui.Paint(piece, "muted", false)
}

func source(text string) string {
	apart := tail == "reply" && !fenced && (strings.HasPrefix(strings.TrimLeft(text, " "), "|") || strings.HasPrefix(strings.TrimLeft(text, " "), "```"))
	if apart {
		return "\n" + text
	}
	return text
}

func render(text string) []string {
	return markdown.Render(source(text), width())
}

func activeTools() []string {
	if len(steps) == 0 {
		return nil
	}
	if len(steps) == 1 {
		if steps[0].Tool != "" {
			return []string{steps[0].Tool}
		}
		return []string{"tool"}
	}
	return []string{fmt.Sprintf("%d tools", len(steps))}
}

func phaseSpan(steps []*tool.Step) string {
	if len(steps) == 0 {
		return ""
	}
	var first, last time.Time
	now := time.Now()
	for _, step := range steps {
		if first.IsZero() || step.Began.Before(first) {
			first = step.Began
		}
		end := now
		if step.Took != nil {
			end = step.Began.Add(*step.Took)
		}
		if end.After(last) {
			last = end
		}
	}
	if first.IsZero() {
		return ""
	}
	return shortSpan(last.Sub(first))
}

func compactLines(shown []*tool.Step, w int) []string {
	if len(shown) == 0 {
		return nil
	}
	summary := ""
	if len(shown) > 1 || (len(shown) == 1 && clock(shown[0]) == "") {
		summary = phaseSpan(shown)
	}
	label := ui.Paint("tools", "goLight", true) + "  "
	prefixCells := inputbox.Cells(label)
	suffix := ""
	if summary != "" {
		suffix = ui.Paint(" · "+summary, "muted", false)
	}
	avail := w - prefixCells - inputbox.Cells(suffix)
	if avail < 1 {
		avail = 1
	}
	lines := dots(shown, avail)
	if len(lines) == 0 {
		return nil
	}
	for i := range lines {
		if i == 0 {
			lines[i] = label + lines[i]
		} else {
			lines[i] = strings.Repeat(" ", prefixCells) + lines[i]
		}
	}
	if summary != "" {
		lines[len(lines)-1] += suffix
	}
	return lines
}

func rows() []string {
	if !ticker {
		return nil
	}
	shown := mode()
	var calls []string
	if shown == "compact" {
		shownSteps := append([]*tool.Step{}, marks...)
		shownSteps = append(shownSteps, steps...)
		calls = compactLines(shownSteps, width())
	} else if len(marks) > 0 {
		calls = dots(marks, width())
	}
	if shown == "default" || shown == "preview" {
		for at, step := range steps {
			calls = append(calls, bracket(together[1]+at, false)+rowStr(step))
			for _, line := range stepUnder(step) {
				calls = append(calls, bracket(together[1]+at, true)+line)
			}
		}
	}
	lines := append([]string{}, calls...)
	if len(calls) > 0 && reply != "" {
		lines = append(lines, "")
	}
	if reply != "" {
		lines = append(lines, render(reply)...)
	}
	apart := tail != "blank" && !(len(calls) > 0 && tail == "step") && tail != "reply"
	out := []string{}
	if apart {
		out = append(out, "")
	}
	out = append(out, lines...)
	if len(lines) > 0 {
		out = append(out, "")
	}
	doingText := doing
	if doingText == "" {
		doingText = "Working"
	}
	var active []string
	if shown != "minimal" {
		active = activeTools()
	}
	out = append(out, line(doingText, false, active))
	res, err := hook.Do("extensions.progress.rows", nil, func(c *hook.Call) error {
		c.SetResult(out)
		return nil
	})
	if err == nil {
		switch v := res.(type) {
		case []string:
			return v
		case []any:
			converted := make([]string, 0, len(v))
			for _, it := range v {
				if s, ok := it.(string); ok {
					converted = append(converted, s)
				}
			}
			return converted
		}
	}
	return out
}

func update() {
	mu.Lock()
	all := rows()
	_, h := termSize()
	limit := h - 12
	if limit < 3 {
		limit = 3
	}
	if len(all) > limit {
		all = all[len(all)-limit:]
	}
	mu.Unlock()
	inputbox.SetLive(all)
	inputbox.Refresh()
}

func put(lines []string, kind string, mark string) {
	mu.Lock()
	if len(marks) > 0 {
		ended := compactLines(marks, width())
		marks = nil
		mu.Unlock()
		if len(ended) > 0 {
			put(ended, "step", "")
		}
		mu.Lock()
	}
	apart := tail != "blank" && tail != "reply" && !(kind == "step" && tail == "step")
	tail = kind
	all := rows()
	mu.Unlock()
	inputbox.SetLive(all)
	text := strings.Join(lines, "\n")
	if kind == "blank" && len(lines) > 0 {
		text += "\n"
	}
	if apart {
		text = "\n" + text
	}
	if len(lines) > 0 && mark != "" {
		ui.Write(text, false, "\n", mark)
	} else {
		ui.Write(text, false, "\n", "")
	}
	mu.Lock()
	tail = kind
	mu.Unlock()
}

func flow() {
	mu.Lock()
	if !strings.Contains(reply, "\n") {
		mu.Unlock()
		return
	}
	lines := strings.Split(reply, "\n")
	lines = lines[:len(lines)-1]
	count := 0
	for _, l := range lines {
		if strings.HasPrefix(strings.TrimLeft(l, " \t"), "```") {
			count++
		}
	}
	inside := fenced != (count%2 == 1)
	trimmedFence := func(s string) bool { return strings.HasPrefix(strings.TrimLeft(s, " \t"), "```") }
	trimmedTable := func(s string) bool { return strings.HasPrefix(strings.TrimLeft(s, " \t"), "|") || trimmedFence(s) }
	for len(lines) > 0 {
		last := lines[len(lines)-1]
		if strings.TrimSpace(last) == "" {
			lines = lines[:len(lines)-1]
			continue
		}
		if trimmedTable(last) && !inside {
			if trimmedFence(last) {
				inside = !inside
			}
			lines = lines[:len(lines)-1]
			continue
		}
		break
	}
	if len(lines) == 0 {
		mu.Unlock()
		return
	}
	text := strings.Join(lines, "\n")
	piece := source(text)
	reply = reply[len(text)+1:]
	fenced = inside
	mu.Unlock()
	put([]string{piece}, "reply", "md")
}

func begin() {
	mu.Lock()
	if ticker {
		mu.Unlock()
		return
	}
	started = mono()
	tokens = [3]int64{}
	ticker = true
	stop := make(chan struct{})
	stopCh = stop
	mu.Unlock()
	go func() {
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				mu.Lock()
				on := ticker
				mu.Unlock()
				if !on {
					return
				}
				flow()
				update()
			}
		}
	}()
}

func state(text string) {
	mu.Lock()
	now := mono()
	settings, _ := config.Load()
	model := ""
	if v, ok := settings["model"].(string); ok {
		if idx := strings.LastIndex(v, "/"); idx >= 0 {
			model = v[idx+1:]
		} else {
			model = v
		}
	}
	modelName = model
	if _, paused := ends[doing]; paused {
		started += now - held
	}
	doing = text
	held = now
	mu.Unlock()
	update()
}

func stream(text string) {
	mu.Lock()
	doing = "Writing"
	if partial {
		reply += text
	} else {
		reply += strings.TrimLeft(text, " \t\r\n")
	}
	partial = reply != ""
	mu.Unlock()
}

func calling() {
	mu.Lock()
	doing = "Writing"
	mu.Unlock()
}

func count(usage map[string]any) {
	mu.Lock()
	defer mu.Unlock()
	tokens[0]++
	if n, ok := jsonv.AsInt(usage["prompt_tokens"]); ok {
		tokens[1] += n
	}
	if n, ok := jsonv.AsInt(usage["completion_tokens"]); ok {
		tokens[2] += n
	}
}

func say(text string) {
	mu.Lock()
	var rest string
	if partial {
		rest = strings.TrimRight(reply, " \t\r\n")
	} else {
		rest = strings.TrimSpace(text)
	}
	var piece []string
	if rest != "" {
		piece = []string{source(rest)}
	}
	reply = ""
	partial = false
	fenced = false
	mu.Unlock()
	put(piece, "blank", "md")
}

func startStep(step *tool.Step) {
	mu.Lock()
	steps = append(steps, step)
	mu.Unlock()
	update()
}

func group(n int) {
	mu.Lock()
	together = [2]int{n, 0}
	mu.Unlock()
}

func finishStep(step *tool.Step, ok *bool) {
	mu.Lock()
	for i, s := range steps {
		if s == step {
			steps = append(steps[:i], steps[i+1:]...)
			break
		}
	}
	shown := mode()
	at := together[1]
	if step.Extras == nil {
		step.Extras = map[string]any{}
	}
	step.Extras["progress.place"] = [2]int{at, together[0]}
	var lines []string
	var kind = "step"
	var mark = ""
	if shown == "compact" {
		marks = append(marks, step)
	} else if shown != "minimal" {
		var under []string
		if tree := stepUnder(step); len(tree) > 0 {
			under = tree
		} else if shown == "preview" {
			under = previewLines(step)
		}
		lines = append(lines, bracket(at, false)+rowStr(step))
		for _, line := range under {
			lines = append(lines, bracket(at, true)+line)
		}
	}
	together[1]++
	mu.Unlock()
	if shown == "compact" {
		update()
		return
	}
	if shown != "minimal" {
		put(lines, kind, mark)
	}
}

func end(outcome string) {
	mu.Lock()
	if !ticker {
		mu.Unlock()
		return
	}
	remaining := append([]*tool.Step{}, steps...)
	mu.Unlock()
	state("")
	for _, step := range remaining {
		f := false
		tool.Finish(step, &f)
	}
	mu.Lock()
	if stopCh != nil {
		close(stopCh)
		stopCh = nil
	}
	ticker = false
	needSay := partial
	mu.Unlock()
	if needSay {
		say("")
	}
	put([]string{line(outcome, true, nil)}, "other", "")
}

func beganHook(c *hook.Call) {
	mu.Lock()
	works++
	first := works == 1
	mu.Unlock()
	if first {
		begin()
	}
}

func endedHook(c *hook.Call) {
	mu.Lock()
	works--
	if works < 0 {
		works = 0
	}
	done := works == 0
	mu.Unlock()
	if !done {
		return
	}
	outcome := "Done"
	if c.Err != nil {
		if errors.Is(c.Err, context.Canceled) {
			outcome = "Interrupted"
		} else {
			outcome = "Failed"
		}
	}
	end(outcome)
}

func wroteHook(c *hook.Call) {
	if c.HasResult {
		return
	}
	text, _ := c.Args[0].(string)
	mu.Lock()
	if strings.Trim(text, "\n") == "" || strings.HasSuffix(text, "\n") {
		tail = "blank"
	} else {
		tail = "other"
	}
	mu.Unlock()
}

func echoHook(c *hook.Call) {
	mu.Lock()
	tail = "blank"
	mu.Unlock()
}

func traceHook(c *hook.Call) {
	mu.Lock()
	tail = "other"
	mu.Unlock()
}

func verbosityCommand(args string) (int, error) {
	args = strings.TrimSpace(args)
	if args == "" && !inputbox.Asking() {
		ui.Write(mode(), false, "\n", "")
		return 0, nil
	}
	chosen := args
	if chosen == "" {
		pick := 0
		for i, m := range modeOrder {
			if m == mode() {
				pick = i
				break
			}
		}
		idx := pick
		choices := make([]inputbox.Choice, 0, len(modeOrder))
		for _, m := range modeOrder {
			choices = append(choices, inputbox.Choice{Text: m, Description: MODES[m]})
		}
		val, ok, err := inputbox.Run(context.Background(), &inputbox.Box{Label: "Verbosity", Choices: choices, Pick: &idx})
		if err != nil {
			return 1, err
		}
		if !ok || val == "" {
			return 0, nil
		}
		chosen = val
	}
	if _, ok := MODES[chosen]; !ok {
		return 1, fmt.Errorf("No verbosity %s. They are: %s", chosen, strings.Join(modeOrder, " "))
	}
	if err := config.Save(map[string]any{"verbosity": chosen}, true); err != nil {
		return 1, err
	}
	if inputbox.Typed() != "" {
		inputbox.SetTyped("/verbosity " + chosen)
	}
	ui.Write("Verbosity changed to "+chosen+": applies from the next tool call", false, "\n", "")
	return 0, nil
}

// Register installs progress hooks and the /verbosity command.
func Register() {
	hook.Before("core.ui.write", 0, wroteHook)
	hook.After("extensions.input.echo", 0, echoHook)
	hook.After("extensions.input.trace", 0, traceHook)
	hook.Before("extensions.agent.work", 0, beganHook)
	hook.After("extensions.agent.work", 0, endedHook)
	hook.After("extensions.agent.state", 0, func(c *hook.Call) {
		if !isActive() {
			return
		}
		text, _ := c.Args[0].(string)
		state(text)
	})
	hook.After("extensions.agent.stream", 0, func(c *hook.Call) {
		if !isActive() {
			return
		}
		text, _ := c.Args[0].(string)
		stream(text)
	})
	hook.After("extensions.agent.count", 0, func(c *hook.Call) {
		if !isActive() {
			return
		}
		if usage, ok := c.Args[0].(map[string]any); ok {
			count(usage)
		}
	})
	hook.After("extensions.agent.say", 0, func(c *hook.Call) {
		if !isActive() {
			return
		}
		text, _ := c.Args[0].(string)
		say(text)
	})
	hook.After("extensions.llm.calling", 0, func(c *hook.Call) {
		if isActive() {
			calling()
		}
	})
	hook.After("extensions.tools.group", 0, func(c *hook.Call) {
		if !isActive() {
			return
		}
		if n, ok := jsonv.AsInt(c.Args[0]); ok {
			group(int(n))
		}
	})
	hook.After("extensions.tools.start", 0, func(c *hook.Call) {
		if !isActive() {
			return
		}
		if step, ok := c.Result.(*tool.Step); ok && step != nil {
			startStep(step)
		}
	})
	hook.After("extensions.tools.finish", 0, func(c *hook.Call) {
		if !isActive() {
			return
		}
		step, _ := c.Args[0].(*tool.Step)
		if step == nil {
			return
		}
		ok, _ := c.Args[1].(*bool)
		finishStep(step, ok)
	})
	command.Register(command.Command{
		Name:        "verbosity",
		Description: "How much of a tool call is shown",
		Aliases:     []string{"verbose"},
		Options:     MODES,
		Run:         verbosityCommand,
	})
}

func isActive() bool {
	mu.Lock()
	defer mu.Unlock()
	return ticker
}

// Reset clears progress state (for tests).
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	if stopCh != nil {
		close(stopCh)
		stopCh = nil
	}
	steps, marks = nil, nil
	together = [2]int{0, 0}
	reply, partial, fenced, doing, tail, modelName = "", false, false, "", "blank", ""
	started, held, tokens, ticker, works = 0, 0, [3]int64{}, false, 0
}
