package subagent

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"sync"

	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/config"
)

// runTask runs one subagent task; tests replace it.
var runTask = runChild

const fallbackChildPrompt = `You are a subagent running in parallel with other tasks in the same folder. Do not delegate further.

Your exclusive write scope: {scope}
You MUST NOT create, edit, delete or move any file outside your scope, and you MUST NOT touch files owned by other subagents. If a fix requires a file outside your scope, stop and report that instead.
Read anything you need. Work from the shared folder. Do not ask the user questions: finish the task and report your answer, findings, and any files you changed.`

func childMessage(t taskSpec) string {
	tmpl, err := config.Prompt("subagent-child")
	if err != nil || strings.TrimSpace(tmpl) == "" {
		tmpl = fallbackChildPrompt
	}
	tmpl = strings.ReplaceAll(tmpl, "{scope}", scopeText(t.Scopes))
	var b strings.Builder
	b.WriteString(tmpl)
	b.WriteString("\n\nTask title: ")
	b.WriteString(t.Title)
	b.WriteString("\n\nTask:\n")
	b.WriteString(t.Prompt)
	return b.String()
}

func scopeText(scopes []string) string {
	if len(scopes) == 0 {
		return "none - READ-ONLY: do NOT create, edit, delete or move any file"
	}
	return strings.Join(scopes, ", ") + " (each path is a file or a folder; a folder covers everything under it)"
}

// childEnv is the parent environment without G0LITE_SESSION, with the child
// marker set so the child cannot register the subagent tool again.
func childEnv() []string {
	env := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name == "G0LITE_SESSION" || name == childEnvVar {
			continue
		}
		env = append(env, entry)
	}
	return append(env, childEnvVar+"=1")
}

// runChild runs one task in a fresh `g0lite --isolated pipe` child process and
// returns the last complete assistant reply.
func runChild(ctx context.Context, cwd string, t taskSpec, update updateFn) childResult {
	res := childResult{Title: t.Title}
	if update != nil {
		update(stateRunning, "")
	}
	exe, err := os.Executable()
	if err != nil || exe == "" {
		exe = os.Args[0]
	}
	args := []string{"--isolated"}
	if opts := chat.ParsedLaunch(); len(opts.Config) > 0 {
		if raw, err := json.Marshal(opts.Config); err == nil {
			args = append(args, "--config="+string(raw))
		}
	}
	args = append(args, "pipe")
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = cwd
	cmd.Env = childEnv()
	var errTail tailBuffer
	cmd.Stderr = &errTail
	stdin, err := cmd.StdinPipe()
	if err != nil {
		res.Err = err.Error()
		return res
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		res.Err = err.Error()
		return res
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		res.Err = err.Error()
		return res
	}
	job := attachChildJob(cmd.Process.Pid)
	if job != nil {
		defer job.close()
		if stop := context.AfterFunc(ctx, job.terminate); stop != nil {
			defer stop()
		}
	}
	go func() {
		defer stdin.Close()
		_ = json.NewEncoder(stdin).Encode(map[string]any{"message": childMessage(t)})
	}()
	reader := bufio.NewReaderSize(stdout, 64*1024)
	var answer, turnErr string
	for {
		line, rerr := reader.ReadString('\n')
		if line != "" {
			parseChildLine(line, &res, &answer, &turnErr, update)
		}
		if rerr != nil {
			break
		}
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		res.Err = "interrupted"
		return res
	}
	if turnErr != "" {
		res.Err = turnErr
		return res
	}
	if waitErr != nil {
		msg := waitErr.Error()
		if tail := lastLine(errTail.String()); tail != "" {
			msg += " (" + tail + ")"
		}
		res.Err = msg
		return res
	}
	res.Answer = strings.TrimSpace(answer)
	res.OK = true
	return res
}

func parseChildLine(line string, res *childResult, answer, turnErr *string, update updateFn) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	var ev map[string]any
	if json.Unmarshal([]byte(line), &ev) != nil {
		return
	}
	if s, ok := ev["session"].(string); ok && s != "" {
		res.Session = s
	}
	if s, ok := ev["assistant"].(string); ok && strings.TrimSpace(s) != "" {
		*answer = s
	}
	if s, ok := ev["error"].(string); ok && s != "" {
		*turnErr = s
	}
	if s, ok := ev["tool"].(string); ok && s != "" && update != nil {
		update(stateRunning, s)
	}
}

func lastLine(text string) string {
	text = strings.TrimSpace(text)
	if i := strings.LastIndexByte(text, '\n'); i >= 0 {
		text = text[i+1:]
	}
	if len(text) > 300 {
		text = text[len(text)-300:]
	}
	return strings.TrimSpace(text)
}

const errTailLimit = 4096

type tailBuffer struct {
	mu   sync.Mutex
	data []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = append(b.data, p...)
	if len(b.data) > errTailLimit {
		b.data = b.data[len(b.data)-errTailLimit:]
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.data)
}
