// Package terminal ports g0lite's extensions/terminal.py and the background
// part of extensions/background.py: the terminal tool, persistent shell
// sessions in a pseudo-terminal, the sessions listing and its command, and
// background completion messages.
//
// Importing the package registers the "terminal" tool and the "terminals"
// command (alias "terminal"). Hook targets:
//   - extensions.terminal.spawn (marker string -> SpawnSpec)
//   - extensions.tools.list_tools (refreshes the description from prompts/terminal.md)
//   - extensions.tools.title (terminal's session titles)
//   - extensions.progress.tint (terminal command syntax coloring)
//   - extensions.compact.summary (running sessions appended to a summary)
//   - extensions.chat.end (closes all shells)
//
// Unix sessions use a Linux pseudo-terminal running bash. Windows sessions use
// a ConPTY pseudo console running PowerShell; a small dispatcher script reads
// script paths from a named pipe and prints the marker with each exit code, so
// typed commands are not echoed into the output. Interactive input goes through
// the pseudo console. Two Windows limitations: Ctrl+C is sent as 0x03 into the
// pseudo console, which ConPTY may not turn into CTRL_C_EVENT when the host
// process has no console of its own (as in headless test runs); and the
// dispatcher does not exist when a spawn hook replaces the default command, so
// such a shell gets dot-source lines typed into its console and must print the
// marker prompt itself. Other Unix platforms compile but return an error when
// a session is created.
package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/tool"
	"github.com/k1lgor/g0lite/internal/ui"
)

// TIMEOUT_HINT tells the agent how to keep going with a running session.
const timeoutHint = "Same session, omit command. Wait by default, background=true to notify on completion, reset=true to kill session."

const (
	shown      = 100 // characters of a command in the plain session list
	head       = "#   BG  Time      Command"
	grace      = 1   // seconds a background command is followed
	wide       = 400 // characters of a command kept for a colored screen row
	dialogNote = "[It seems to wait for an answer. Type one with `input` alone, \"\\n\" for Enter, or call without arguments to wait if it does not.]"
)

// times: seconds until control goes back: without any output, without new
// output, in total, quiet at a question. "run" is for a command or input,
// "wait" for a call without either.
var timesMap = map[string][4]int{
	"run":  {30, 30, 240, 2},
	"wait": {120, 60, 600, 2},
}

var (
	dialogRE = regexp.MustCompile(`(?i)y/n|yes/no|:\s*$|\?\s*$`)
	// codesRE strips terminal control codes: CSI, OSC, two-byte escapes and
	// control characters other than tab and newline.
	codesRE = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]|[\x00-\x08\x0b-\x0c\x0e-\x1f\x7f]`)
	// wordsRE splits a command line into quoted text, words, and what parts them.
	wordsRE = regexp.MustCompile(`'[^']*'?|"(?:\\.|[^"\\])*"?|&&|[^\s|;&()'"]+|\s+|.`)
	// keystrokeStartRE matches a leading double-escaped control code (\u0000-\u001f, \u007f).
	keystrokeStartRE = regexp.MustCompile(`(?i)^\\u00(?:[01][0-9a-f]|7f)`)
	controlRE        = regexp.MustCompile(`[\x00-\x1f\x7f]`)
)

const parametersJSON = `{
  "type": "object",
  "properties": {
    "command": {"type": "string"},
    "input": {"type": "string"},
    "reset": {"type": "boolean"},
    "session": {"type": "integer"},
    "wait": {"type": "integer", "description": "seconds to wait. 0 adaptive - preferred"},
    "background": {"type": "boolean"}
  }
}`

// fallbackDescription is prompts/terminal.md, used when the prompt cannot be
// read yet at package init (before the app sets config dirs).
const fallbackDescription = `persistent shell per session, default 0, starts in cwd (bash on Unix, PowerShell on Windows); max 4 shells at once
g0lite commands: $G0LITE <name> [args] in bash; & $env:G0LITE <name> [args] in PowerShell (session id: $G0LITE_SESSION / $env:G0LITE_SESSION)
batch related steps; keep session 0 for sequential calls; use sessions 1-3 only for calls running in parallel in the same reply (at most 4 shells total)
sample large inputs, compute in shell, filter output
if running use same session, omit command to wait
never send a key as command: send keys alone with input (e.g. input "\u0003" for Ctrl+C); reset replaces the shell and kills its command
if a session is busy, wait, send input, or reset it; do not open a new session for a sequential command (idle sessions above 0 are closed when the turn ends)
background notifies on completion, ends with agent; detach (nohup / Start-Process) to outlive it`

// RegisterTool registers (or refreshes) the terminal tool with the description
// from config.Prompt("terminal"). init calls it; call it again after config dirs
// are set if a closer config root or plugin overrides the prompt.
func RegisterTool() {
	desc, err := config.Prompt("terminal")
	if err != nil || desc == "" {
		desc = fallbackDescription
	}
	tool.Register(tool.Tool{
		Name:        "terminal",
		Description: desc,
		Parameters:  parameters(),
		Run:         runTerminal,
	})
}

func parameters() map[string]any {
	obj, err := jsonv.ParseObject(parametersJSON, "terminal parameters")
	if err != nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return obj
}

func init() {
	RegisterTool()
	command.Register(command.Command{
		Name:        "terminals",
		Description: "List the terminal sessions that run a command",
		Aliases:     []string{"terminal"},
		Options:     map[string]string{"kill": "End one or all of them: kill <session>|all"},
		Run:         runTerminalsCommand,
	})
	hook.After("extensions.tools.list_tools", 0, terminalDescription)
	hook.After("extensions.tools.title", 0, terminalTitle)
	hook.After("extensions.progress.tint", 0, terminalTint)
	hook.After("extensions.compact.summary", 0, terminalRemind)
	hook.After("extensions.chat.end", 0, func(c *hook.Call) { CloseAll() })
	hook.After("extensions.agent.turn", 0, func(c *hook.Call) { closeIdleExtraSessions() })
}

// shells holds sessions by number.
var (
	shellsMu sync.Mutex
	shells   = map[int]*Shell{}
)

// terminalDescription refreshes the tool description from prompts/terminal.md
// when it exists, so a custom prompt applies even though init registered the
// tool before the app set config dirs.
func terminalDescription(c *hook.Call) {
	desc, err := config.Prompt("terminal")
	if err != nil || desc == "" {
		return
	}
	if m, ok := c.Result.(map[string]tool.Tool); ok {
		if t, ok := m["terminal"]; ok && t.Description != desc {
			t.Description = desc
			m["terminal"] = t
		}
	}
}

func terminalTitle(c *hook.Call) {
	if len(c.Args) < 2 {
		return
	}
	name, _ := c.Args[0].(string)
	if name != "terminal" {
		return
	}
	args, ok := c.Args[1].(map[string]any)
	if !ok || args == nil {
		return
	}
	if pyTruthy(args["command"]) || pyTruthy(args["input"]) {
		return
	}
	action := "Waiting for"
	if pyTruthy(args["reset"]) {
		action = "Reset"
	} else if pyTruthy(args["background"]) {
		action = "Background"
	}
	var session any = 0
	if v, has := args["session"]; has {
		session = v
	}
	c.Result = fmt.Sprintf("%s session %s", action, pyStr(session))
}

func terminalTint(c *hook.Call) {
	if len(c.Args) < 2 {
		return
	}
	var stepTool string
	switch s := c.Args[0].(type) {
	case *tool.Step:
		if s != nil {
			stepTool = s.Tool
		}
	case tool.Step:
		stepTool = s.Tool
	}
	if stepTool != "terminal" {
		return
	}
	text, ok := c.Args[1].(string)
	if !ok {
		return
	}
	c.Result = colored(text)
}

func terminalRemind(c *hook.Call) {
	lines := Listing(false)
	if len(lines) == 0 {
		return
	}
	extra := "\n\nterminal sessions still running:\n" + strings.Join(lines, "\n")
	switch r := c.Result.(type) {
	case string:
		c.Result = r + extra
	case nil:
		c.Result = strings.TrimPrefix(extra, "\n\n")
	}
}

// clean returns terminal output as plain text: without control codes, and of a
// line that was redrawn only its last state.
func clean(text string) string {
	text = codesRE.ReplaceAllString(text, "")
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		line = strings.TrimRight(line, "\r")
		if j := strings.LastIndexByte(line, '\r'); j >= 0 {
			line = line[j+1:]
		}
		lines[i] = line
	}
	return strings.Join(lines, "\n")
}

// keystrokes adds Enter to plain text only. Models sometimes double-escape
// control keys; a leading \u00xx control code is decoded to the key itself.
func keystrokes(text string) string {
	if loc := keystrokeStartRE.FindStringIndex(text); loc != nil && loc[0] == 0 {
		if code, err := strconv.ParseInt(text[2:6], 16, 32); err == nil {
			return string(rune(code)) + text[6:]
		}
	}
	if controlRE.MatchString(text) {
		return text
	}
	return strings.TrimSuffix(text, `\n`) + "\n"
}

// span formats an elapsed duration in seconds and minutes, as progress.span does.
func span(d time.Duration) string {
	total := int64(d / time.Second)
	minutes, seconds := total/60, total%60
	if minutes > 0 {
		return fmt.Sprintf("%dm %ds", minutes, seconds)
	}
	return fmt.Sprintf("%ds", seconds)
}

func isAllSpace(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// colored colors a command: what is run in blue, options in purple, quoted
// text in green, the rest muted.
func colored(text string) string {
	var out strings.Builder
	lead := true // the next word is what is run
	for _, word := range wordsRE.FindAllString(text, -1) {
		if word == "" {
			continue
		}
		c0 := word[0]
		quoted := c0 == '\'' || c0 == '"'
		option := c0 == '-'
		named := lead && !quoted && !option && !strings.Contains(word, "=") && !strings.ContainsRune("|;&()", rune(c0))
		color := "muted"
		if quoted {
			color = "green"
		} else if named {
			color = "blue"
		} else if option {
			color = "purple"
		}
		lead = word == "|" || word == ";" || word == "(" || word == "&&" || (lead && (isAllSpace(word) || strings.Contains(word, "=")))
		if isAllSpace(word) {
			out.WriteString(word)
		} else {
			out.WriteString(ui.Paint(word, color, false))
		}
	}
	return out.String()
}

func runePrefix(text string, n int) string {
	runes := []rune(text)
	if len(runes) > n {
		runes = runes[:n]
	}
	return string(runes)
}

func listingRow(number int, background bool, elapsed time.Duration, command string, screen bool) string {
	text := tool.Flat(command)
	bg := "N"
	if background {
		bg = "Y"
	}
	lead := fmt.Sprintf(" %-3s %-9s ", bg, span(elapsed))
	num := fmt.Sprintf("%-3d", number)
	if screen {
		return ui.Paint(num, "1", false) + lead + colored(runePrefix(text, wide)) + ui.CUT
	}
	if utf8.RuneCountInString(text) <= shown {
		return num + lead + text
	}
	return num + lead + runePrefix(text, shown) + "…"
}

type runningSession struct {
	number     int
	background bool
	elapsed    time.Duration
	command    string
}

// runningSessions returns the sessions in which a command runs, by number.
func runningSessions() []runningSession {
	shellsMu.Lock()
	type entry struct {
		number int
		shell  *Shell
	}
	entries := make([]entry, 0, len(shells))
	for n, sh := range shells {
		entries = append(entries, entry{n, sh})
	}
	shellsMu.Unlock()
	sort.Slice(entries, func(i, j int) bool { return entries[i].number < entries[j].number })
	now := time.Now()
	rows := []runningSession{}
	for _, e := range entries {
		sh := e.shell
		sh.mu.Lock()
		sh.absorbLocked() // one that ended since it was last looked at no longer runs
		started, busy, background, command, since := sh.started, sh.busy, sh.background, sh.command, sh.since
		sh.mu.Unlock()
		if started && busy && !sh.hasExited() {
			rows = append(rows, runningSession{number: e.number, background: background, elapsed: now.Sub(since), command: command})
		}
	}
	return rows
}

// Listing returns the sessions in which a command runs as a table under HEAD:
// the number, Y when in the background, how long it has run, and the command
// on one line. Plain, the command is its first SHOWN characters; for screen it
// has its colors and ends in ui.CUT.
func Listing(screen bool) []string {
	rows := runningSessions()
	if len(rows) == 0 {
		return []string{}
	}
	header := head
	if screen {
		header = ui.Paint(head, "highlight", true)
	}
	out := make([]string, 0, len(rows)+1)
	out = append(out, header)
	for _, r := range rows {
		out = append(out, listingRow(r.number, r.background, r.elapsed, r.command, screen))
	}
	return out
}

// RunningCount returns the number of sessions in which a command runs.
func RunningCount() int {
	return len(runningSessions())
}

// HasBackground reports whether any session still owes the agent a completion
// message (its background flag is set).
func HasBackground() bool {
	shellsMu.Lock()
	list := make([]*Shell, 0, len(shells))
	for _, sh := range shells {
		list = append(list, sh)
	}
	shellsMu.Unlock()
	for _, sh := range list {
		if sh.backgroundFlag() {
			return true
		}
	}
	return false
}

// Kill ends the session with that number when it is running a command.
func Kill(session int) (bool, error) {
	running := false
	for _, r := range runningSessions() {
		if r.number == session {
			running = true
			break
		}
	}
	if !running {
		return false, nil
	}
	shellsMu.Lock()
	sh := shells[session]
	if sh != nil {
		delete(shells, session)
	}
	shellsMu.Unlock()
	if sh == nil {
		return false, nil
	}
	sh.close()
	return true, nil
}

// KillAll ends every session that is running a command and returns their
// numbers in order.
func KillAll() []int {
	rows := runningSessions()
	if len(rows) == 0 {
		return nil
	}
	var closed []int
	var toClose []*Shell
	shellsMu.Lock()
	for _, r := range rows {
		if sh := shells[r.number]; sh != nil {
			delete(shells, r.number)
			toClose = append(toClose, sh)
			closed = append(closed, r.number)
		}
	}
	shellsMu.Unlock()
	for _, sh := range toClose {
		sh.close()
	}
	return closed
}

// CloseAll ends every shell, running or not, and removes their script files.
func CloseAll() {
	shellsMu.Lock()
	type entry struct {
		number int
		shell  *Shell
	}
	all := make([]entry, 0, len(shells))
	for n, sh := range shells {
		all = append(all, entry{n, sh})
	}
	shells = map[int]*Shell{}
	shellsMu.Unlock()
	sort.Slice(all, func(i, j int) bool { return all[i].number > all[j].number })
	for _, e := range all {
		e.shell.close()
	}
}

func runTerminalsCommand(args string) (int, error) {
	if args == "" {
		lines := Listing(false)
		text := strings.Join(lines, "\n")
		if text == "" {
			text = "No running terminals"
		}
		ui.Write(text, false, "\n", "")
		return 0, nil
	}
	verb, which, _ := strings.Cut(args, " ")
	which = strings.TrimSpace(which)
	var ended []int
	for _, r := range runningSessions() {
		if which == "all" || which == strconv.Itoa(r.number) {
			ended = append(ended, r.number)
		}
	}
	if verb == "kill" && which == "all" && len(ended) == 0 {
		ui.Write("No running terminals", false, "\n", "")
		return 0, nil
	}
	if verb != "kill" || len(ended) == 0 {
		return 1, fmt.Errorf("Give a session that runs a command: terminals kill <session>|all")
	}
	var killed []int
	shellsMu.Lock()
	var toClose []*Shell
	for _, n := range ended {
		if sh := shells[n]; sh != nil {
			delete(shells, n)
			toClose = append(toClose, sh)
			killed = append(killed, n)
		}
	}
	shellsMu.Unlock()
	for _, sh := range toClose {
		sh.close()
	}
	plural := ""
	if len(killed) > 1 {
		plural = "s"
	}
	nums := make([]string, len(killed))
	for i, n := range killed {
		nums[i] = strconv.Itoa(n)
	}
	ui.Write(fmt.Sprintf("Ended terminal session%s %s", plural, strings.Join(nums, ", ")), false, "\n", "")
	return 0, nil
}

// BackgroundMessage is one finished background session's message for the
// agent: Session is its number, Text is the full message
// "[system] Background session <n> has finished" followed by the output and
// notes a call would have returned.
type BackgroundMessage struct {
	Session int
	Text    string
}

// Ended returns a message for every background session that ended (its command
// finished or its shell exited), marking it told. A session is told once.
func Ended() []BackgroundMessage {
	shellsMu.Lock()
	type entry struct {
		number int
		shell  *Shell
	}
	entries := make([]entry, 0, len(shells))
	for n, sh := range shells {
		entries = append(entries, entry{n, sh})
	}
	shellsMu.Unlock()
	sort.Slice(entries, func(i, j int) bool { return entries[i].number < entries[j].number })
	var out []BackgroundMessage
	for _, e := range entries {
		sh := e.shell
		sh.absorb()
		sh.mu.Lock()
		bg, busy := sh.background, sh.busy
		sh.mu.Unlock()
		if !(bg && (!busy || sh.hasExited())) {
			continue
		}
		sh.turn.Lock()
		if sh.backgroundFlag() { // not handed over by a call meanwhile
			sh.setBackground(false)
			res, err := follow(context.Background(), sh, "run", nil)
			if err != nil {
				sh.setBackground(true)
			} else {
				out = append(out, BackgroundMessage{
					Session: e.number,
					Text:    fmt.Sprintf("[system] Background session %d has finished\n%s", e.number, res.Text),
				})
			}
		}
		sh.turn.Unlock()
	}
	return out
}

var createShell = newShell

// maxShells bounds the persistent shells one g0lite process keeps. Session 0
// is the default and stays; sessions above 0 are for parallel calls and are
// evicted oldest-idle first or closed when a turn ends while idle.
const maxShells = 4

// evictIdleShellLocked removes and returns the least recently used idle
// session above 0, other than exclude. shellsMu must be held.
func evictIdleShellLocked(exclude int) *Shell {
	var victimN int
	var victim *Shell
	var oldest time.Time
	for n, sh := range shells {
		if n == exclude || n == 0 {
			continue
		}
		if !sh.hasExited() && (sh.isBusy() || sh.backgroundFlag()) {
			continue
		}
		t := sh.lastUse()
		if victim == nil || t.Before(oldest) || (t.Equal(oldest) && n < victimN) {
			victimN, victim, oldest = n, sh, t
		}
	}
	if victim != nil {
		delete(shells, victimN)
	}
	return victim
}

// acquireShell returns the shell of a session, creating one when needed. When
// maxShells are open an idle session above 0 is closed to make room; if none
// is idle the call fails instead of spawning another shell.
func acquireShell(session int, reset bool) (*Shell, error) {
	shellsMu.Lock()
	sh := shells[session]
	var old *Shell
	if sh != nil && (reset || sh.hasExited()) {
		old = sh
		delete(shells, session)
		sh = nil
	}
	shellsMu.Unlock()
	if old != nil {
		old.close()
	}
	if sh != nil {
		sh.touch()
		return sh, nil
	}
	shellsMu.Lock()
	if existing := shells[session]; existing != nil {
		shellsMu.Unlock()
		existing.touch()
		return existing, nil
	}
	victim := (*Shell)(nil)
	if len(shells) >= maxShells {
		victim = evictIdleShellLocked(session)
		if victim == nil {
			n := len(shells)
			shellsMu.Unlock()
			return nil, fmt.Errorf("Too many terminal sessions are open (%d, max %d). Wait for one, reset it, or end one with /terminals kill <session>.", n, maxShells)
		}
	}
	shellsMu.Unlock()
	if victim != nil {
		victim.close()
	}
	ns, err := createShell()
	if err != nil {
		return nil, err
	}
	ns.touch()
	shellsMu.Lock()
	if existing := shells[session]; existing != nil {
		shellsMu.Unlock()
		ns.close()
		existing.touch()
		return existing, nil
	}
	extra := (*Shell)(nil)
	if len(shells) >= maxShells {
		extra = evictIdleShellLocked(session)
		if extra == nil {
			n := len(shells)
			shellsMu.Unlock()
			ns.close()
			return nil, fmt.Errorf("Too many terminal sessions are open (%d, max %d). Wait for one, reset it, or end one with /terminals kill <session>.", n, maxShells)
		}
	}
	shells[session] = ns
	shellsMu.Unlock()
	if extra != nil {
		extra.close()
	}
	return ns, nil
}

// closeIdleExtraSessions ends idle sessions above 0 so parallel-only shells do
// not hold memory after the turn that needed them.
func closeIdleExtraSessions() {
	shellsMu.Lock()
	var closing []*Shell
	for n, sh := range shells {
		if n == 0 {
			continue
		}
		if sh.hasExited() || (!sh.isBusy() && !sh.backgroundFlag()) {
			delete(shells, n)
			closing = append(closing, sh)
		}
	}
	shellsMu.Unlock()
	for _, sh := range closing {
		sh.close()
	}
}

func runTerminal(ctx context.Context, args map[string]any) (tool.Result, error) {
	session, err := parseSession(args["session"])
	if err != nil {
		return tool.Result{}, err
	}
	wait, err := parseWait(args)
	if err != nil {
		return tool.Result{}, err
	}
	commandText := stringArg(args["command"])
	input := stringArg(args["input"])
	reset := boolFlag(args["reset"])
	background := boolFlag(args["background"])

	sh, err := acquireShell(session, reset)
	if err != nil {
		return tool.Result{}, err
	}
	sh.turn.Lock()
	defer sh.turn.Unlock()
	return call(ctx, sh, commandText, input, reset, background, wait)
}

func call(ctx context.Context, shell *Shell, command, input string, reset, background bool, wait *int) (tool.Result, error) {
	defer shell.releaseEcho()
	if !shell.isStarted() {
		if _, err := follow(ctx, shell, "run", nil); err != nil { // until its first prompt
			return tool.Result{}, err
		}
		shell.markStarted()
	}
	shell.absorb()                     // a command left running may have ended since
	if shell.isBusy() && input != "" { // what runs is answered, whatever else the call names
		command = ""
	}
	if command != "" && shell.isBusy() {
		return tool.Result{
			Text: "[A command is still running in this session: call without arguments to wait, send keys with input (e.g. input \"\\u0003\" for Ctrl+C), or set reset=true to kill the session and start a new shell. Do not open another session for a sequential command.]",
			OK:   tool.BoolPtr(false),
		}, nil
	}
	if command != "" {
		if err := shell.run(command); err != nil {
			return tool.Result{}, err
		}
	} else if input != "" {
		if err := shell.send(keystrokes(input)); err != nil {
			return tool.Result{}, err
		}
	} else if !shell.isBusy() && shell.emptyOutput() { // output of a command that ended between calls is still handed over
		if reset {
			return tool.Result{Text: "[The session was reset.]", OK: tool.BoolPtr(true)}, nil
		}
		return tool.Result{Text: "[Nothing is running in this session.]", OK: tool.BoolPtr(true)}, nil
	}
	if !shell.isBusy() && (command != "" || input != "") { // it starts now
		cmd := command
		if cmd == "" {
			cmd = input
		}
		shell.markBusy(cmd)
	}
	shell.setBackground(shell.backgroundFlag() || (background && shell.isBusy()))
	defer func() { // what ended in a call was handed over there, and needs no message
		shell.setBackground(shell.backgroundFlag() && shell.isBusy() && !shell.hasExited())
	}()

	if background { // its output stays in the shell, for the message that comes when it ends
		graceCtx, cancel := context.WithTimeout(ctx, time.Duration(grace)*time.Second)
		res, err := follow(graceCtx, shell, "run", nil)
		cancel()
		if err == nil {
			return res, nil
		}
		if ctx.Err() != nil {
			if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
				return cancelCall(shell, ctx)
			}
			return tool.Result{}, err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return tool.Result{Text: "[Running in the background. A message comes when it ends.]", OK: nil}, nil
		}
		return tool.Result{}, err
	}
	mode := "wait"
	if command != "" || input != "" {
		mode = "run"
	}
	res, err := follow(ctx, shell, mode, wait)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return cancelCall(shell, ctx)
		}
		return tool.Result{}, err
	}
	return res, nil
}

// cancelCall handles an interrupted call: Ctrl+C for what runs, its output so
// far kept, and the context error so tool.Run adds INTERRUPTED.
func cancelCall(shell *Shell, ctx context.Context) (tool.Result, error) {
	_ = shell.send("\x03")
	shell.absorb()
	text, _, _ := shell.takeOutput()
	err := ctx.Err()
	if err == nil {
		err = context.Canceled
	}
	return tool.Result{Text: text, OK: tool.BoolPtr(false)}, err
}

func follow(ctx context.Context, shell *Shell, mode string, wait *int) (tool.Result, error) {
	limits := timesMap[mode]
	first, between, total, dialog := limits[0], limits[1], limits[2], limits[3]
	if wait != nil {
		first, between, total = *wait, *wait, *wait
	}
	start := time.Now()
	last := start
	got := false
	for {
		now := time.Now()
		came, busy, status, text, pending := shell.absorbAndView()
		if came {
			last, got = now, true
		}
		tail := clean(pending)
		probe := strings.TrimSpace(tail)
		if probe == "" {
			probe = lastLine(strings.TrimSpace(text))
		}
		asks := dialogRE.MatchString(probe)
		var note string
		decided := false
		if !busy {
			if status != "0" {
				note = "[exit code " + status + "]"
			}
			decided = true
		} else if code, exited := shell.exitedCode(); exited {
			note = fmt.Sprintf("[The shell exited with code %d. The next command starts a new one.]", code)
			decided = true
		} else if now.Sub(start) >= time.Duration(total)*time.Second {
			note = fmt.Sprintf("[Still running after %ds. %s]", total, timeoutHint)
			decided = true
		} else if !got && now.Sub(start) > time.Duration(first)*time.Second {
			note = fmt.Sprintf("[No output for %ds. %s]", first, timeoutHint)
			decided = true
		} else if got && now.Sub(last) > time.Duration(between)*time.Second {
			note = fmt.Sprintf("[No new output for %ds. %s]", between, timeoutHint)
			decided = true
		} else if got && now.Sub(last) > time.Duration(dialog)*time.Second && asks {
			note = dialogNote
			decided = true
		}
		if !decided {
			select {
			case <-ctx.Done():
				return tool.Result{}, ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
			continue
		}
		result, busyAfter, statusAfter := shell.takeOutput()
		combined := result
		if note != "" {
			combined = result + "\n" + note
		}
		combined = strings.TrimSpace(combined)
		if combined == "" {
			combined = "[no output]"
		}
		var ok *bool
		if !busyAfter {
			ok = tool.BoolPtr(statusAfter == "0")
		} else if _, exited := shell.exitedCode(); exited {
			ok = tool.BoolPtr(false)
		}
		return tool.Result{Text: combined, OK: ok}, nil
	}
}

func lastLine(text string) string {
	if i := strings.LastIndexByte(text, '\n'); i >= 0 {
		return text[i+1:]
	}
	return text
}

// parseSession reads the session argument the way Python's int(str(session))
// does, but also accepts floats by truncating them. Missing or nil is 0.
func parseSession(v any) (int, error) {
	switch x := v.(type) {
	case nil:
		return 0, nil
	case string:
		s := strings.TrimSpace(x)
		n, err := strconv.Atoi(s)
		if err != nil {
			return 0, fmt.Errorf("invalid literal for int() with base 10: '%s'", x)
		}
		return n, nil
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return int(i), nil
		}
		if f, err := x.Float64(); err == nil {
			return int(f), nil
		}
		return 0, fmt.Errorf("invalid literal for int() with base 10: '%s'", x.String())
	case int:
		return x, nil
	case int64:
		return int(x), nil
	case float64:
		return int(x), nil
	case float32:
		return int(x), nil
	default:
		return 0, fmt.Errorf("invalid literal for int() with base 10: '%s'", pyStr(v))
	}
}

// parseWait reads the optional wait argument: nil or 0 keeps adaptive
// timeouts, any other integer is at least 1.
func parseWait(args map[string]any) (*int, error) {
	v, ok := args["wait"]
	if !ok || v == nil {
		return nil, nil
	}
	n, err := parseSession(v)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, nil
	}
	if n < 1 {
		n = 1
	}
	return &n, nil
}

// boolFlag is true only for true or the string "true" (case-insensitive).
func boolFlag(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(x, "true")
	default:
		return false
	}
}

func stringArg(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func pyTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i != 0
		}
		if f, err := x.Float64(); err == nil {
			return f != 0
		}
		return true
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return x
	case json.Number:
		return x.String()
	default:
		return fmt.Sprint(x)
	}
}
