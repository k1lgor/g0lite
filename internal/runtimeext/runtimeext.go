// Package runtimeext loads runtime extensions from config roots: folders under
// <root>/extensions/<name>/ with an extension.json manifest. Each extension is
// a child process speaking one JSON object per line on stdin/stdout, so an
// extension can be written in Go (including `go run`) or any other language.
//
// The extension registers commands and tools with g0lite; prompts, skills and
// tips stay ordinary config-root files.
package runtimeext

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/plugin"
	"github.com/k1lgor/g0lite/internal/tool"
	"github.com/k1lgor/g0lite/internal/ui"
	"github.com/k1lgor/g0lite/internal/version"
)

const (
	// Protocol is the runtime extension protocol version.
	Protocol = 1
	// ManifestName is the file that describes an extension folder.
	ManifestName = "extension.json"
	// DefaultTimeoutMS is how long a command or tool call may run by default.
	DefaultTimeoutMS = 120000
	// HandshakeTimeout bounds how long an extension may take to answer initialize.
	HandshakeTimeout = 60 * time.Second
	// stopGrace is how long a process gets to exit after its stdin closes.
	stopGrace = 250 * time.Millisecond
	// maxLine is the largest JSON line accepted from an extension.
	maxLine = 4 << 20
)

// CommandSpec is one command an extension provides.
type CommandSpec struct {
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Aliases     []string          `json:"aliases,omitempty"`
	Options     map[string]string `json:"options,omitempty"`
}

// ToolSpec is one tool an extension provides to the model.
type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

// Manifest is extension.json in an extension folder.
type Manifest struct {
	Name        string         `json:"name,omitempty"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description,omitempty"`
	Version     string         `json:"version,omitempty"`
	Enabled     *bool          `json:"enabled,omitempty"`
	Command     []string       `json:"command"`
	Protocol    int            `json:"protocol,omitempty"`
	TimeoutMS   int            `json:"timeout_ms,omitempty"`
	Commands    *[]CommandSpec `json:"commands,omitempty"`
	Tools       *[]ToolSpec    `json:"tools,omitempty"`
}

// Extension is one discovered runtime extension and its worker process.
type Extension struct {
	Name     string
	Dir      string
	Manifest Manifest
	timeout  time.Duration

	mu     sync.Mutex
	worker *worker
}

// reply is one JSON line from an extension.
type reply struct {
	ID       int           `json:"id"`
	Protocol int           `json:"protocol"`
	Commands []CommandSpec `json:"commands"`
	Tools    []ToolSpec    `json:"tools"`
	Output   string        `json:"output"`
	Code     *int          `json:"code"`
	Text     string        `json:"text"`
	OK       *bool         `json:"ok"`
	Error    string        `json:"error"`
}

var (
	mu          sync.Mutex
	extensions  = map[string]*Extension{}
	ownCommands = map[string]bool{}
	ownTools    = map[string]bool{}
)

// Load discovers and registers runtime extensions for this process. Problems
// are reported as warnings on stderr and never stop boot.
func Load() {
	cfg, _ := config.Load()
	if v, ok := cfg["runtime_extensions"]; ok && !truthy(v) {
		StopAll()
		return
	}
	registerShutdown()

	cwd, _ := os.Getwd()
	found := map[string]*Extension{}
	// Furthest root first: a closer root's extension overwrites a farther one.
	roots := config.Roots(cwd, false)
	for i := len(roots) - 1; i >= 0; i-- {
		for _, ext := range scanDir(filepath.Join(roots[i], "extensions"), cfg) {
			found[ext.Name] = ext
		}
	}
	// Plugin extensions are added after config roots; a root extension of the
	// same name wins.
	for _, p := range plugin.Loaded {
		for _, ext := range scanDir(filepath.Join(p.Path, "extensions"), cfg) {
			if _, exists := found[ext.Name]; !exists {
				found[ext.Name] = ext
			}
		}
	}
	names := make([]string, 0, len(found))
	for name := range found {
		names = append(names, name)
	}
	sort.Strings(names)

	// Replace previous set if Load is called again in one process.
	mu.Lock()
	old := extensions
	extensions = map[string]*Extension{}
	mu.Unlock()
	for _, e := range old {
		e.stop()
	}

	for _, name := range names {
		ext := found[name]
		mu.Lock()
		extensions[name] = ext
		mu.Unlock()
		registerExtension(ext)
	}
}

func registerShutdown() {
	hook.Before("extensions.commands.shutdown", -200, func(c *hook.Call) {
		StopAll()
	})
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "", "0", "false", "off", "no":
			return false
		}
		return true
	case float64:
		return x != 0
	case json.Number:
		f, err := x.Float64()
		return err != nil || f != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	default:
		return true
	}
}

func configDisabled(cfg map[string]any, name string) bool {
	section, ok := cfg["extensions"].(map[string]any)
	if !ok {
		return false
	}
	v, ok := section[name]
	return ok && !truthy(v)
}

func scanDir(base string, cfg map[string]any) []*Extension {
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil
	}
	var out []*Extension
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") || !entry.IsDir() {
			continue
		}
		dir := filepath.Join(base, entry.Name())
		ext, err := readExtension(dir, entry.Name(), cfg)
		if err != nil {
			warn(entry.Name(), "%v", err)
			continue
		}
		if ext == nil {
			continue
		}
		out = append(out, ext)
	}
	return out
}

func readExtension(dir, folder string, cfg map[string]any) (*Extension, error) {
	file := filepath.Join(dir, ManifestName)
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", ManifestName, err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", ManifestName, err)
	}
	if m.Enabled != nil && !*m.Enabled {
		return nil, nil
	}
	name := strings.TrimSpace(m.Name)
	if name == "" {
		name = folder
	}
	if configDisabled(cfg, name) {
		return nil, nil
	}
	if len(m.Command) == 0 || strings.TrimSpace(m.Command[0]) == "" {
		return nil, errors.New("manifest has no command")
	}
	if m.Protocol != 0 && m.Protocol != Protocol {
		return nil, fmt.Errorf("unsupported protocol %d", m.Protocol)
	}
	timeout := time.Duration(m.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = DefaultTimeoutMS * time.Millisecond
	}
	return &Extension{Name: name, Dir: dir, Manifest: m, timeout: timeout}, nil
}

func warn(name, format string, args ...any) {
	fmt.Fprintf(os.Stderr, "g0lite: extension %s: %s\n", name, fmt.Sprintf(format, args...))
}

func (e *Extension) registerCommand(spec CommandSpec) {
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		warn(e.Name, "command without a name skipped")
		return
	}
	if _, exists := command.Find(name); exists && !ownCommands[name] {
		warn(e.Name, "command %q already exists", name)
		return
	}
	for _, alias := range spec.Aliases {
		if alias == "" || alias == name {
			continue
		}
		if _, exists := command.Find(alias); exists && !ownCommands[alias] {
			warn(e.Name, "command alias %q already exists", alias)
			return
		}
	}
	opts := spec.Options
	if opts == nil {
		opts = map[string]string{}
	}
	cmdspec := CommandSpec{Name: name, Description: spec.Description, Aliases: append([]string(nil), spec.Aliases...), Options: opts}
	ownCommands[name] = true
	for _, alias := range cmdspec.Aliases {
		ownCommands[alias] = true
	}
	command.Register(command.Command{
		Name:        cmdspec.Name,
		Description: cmdspec.Description,
		Aliases:     cmdspec.Aliases,
		Options:     cmdspec.Options,
		Run: func(args string) (int, error) {
			return e.runCommand(cmdspec.Name, args)
		},
	})
}

func (e *Extension) registerTool(spec ToolSpec) {
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		warn(e.Name, "tool without a name skipped")
		return
	}
	if _, exists := tool.List()[name]; exists && !ownTools[name] {
		warn(e.Name, "tool %q already exists", name)
		return
	}
	params := spec.Parameters
	if params == nil {
		params = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	tspec := ToolSpec{Name: name, Description: spec.Description, Parameters: params}
	ownTools[name] = true
	tool.Register(tool.Tool{
		Name:        tspec.Name,
		Description: tspec.Description,
		Parameters:  tspec.Parameters,
		Run: func(ctx context.Context, args map[string]any) (tool.Result, error) {
			return e.runTool(ctx, tspec.Name, args)
		},
	})
}

func registerExtension(ext *Extension) {
	cmds := ext.Manifest.Commands
	tools := ext.Manifest.Tools
	if (cmds == nil || len(*cmds) == 0) && (tools == nil || len(*tools) == 0) {
		// No static declaration: the initialize reply provides what it brings.
		ctx, cancel := context.WithTimeout(context.Background(), HandshakeTimeout)
		_, rep, err := ext.ensure(ctx)
		cancel()
		if err != nil {
			warn(ext.Name, "%v", err)
			return
		}
		cmds = &rep.Commands
		tools = &rep.Tools
	}
	if cmds != nil {
		for _, spec := range *cmds {
			ext.registerCommand(spec)
		}
	}
	if tools != nil {
		for _, spec := range *tools {
			ext.registerTool(spec)
		}
	}
}

func (e *Extension) runCommand(name, args string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), e.timeout)
	defer cancel()
	rep, err := e.call(ctx, map[string]any{
		"type":    "command",
		"name":    name,
		"args":    args,
		"cwd":     currentDir(),
		"session": os.Getenv("G0LITE_SESSION"),
	})
	if err != nil {
		return 1, err
	}
	if rep.Error != "" {
		return 1, errors.New(rep.Error)
	}
	if rep.Output != "" {
		end := ""
		if !strings.HasSuffix(rep.Output, "\n") {
			end = "\n"
		}
		ui.Write(rep.Output, false, end, "")
	}
	code := 0
	if rep.Code != nil {
		code = *rep.Code
	}
	return code, nil
}

func (e *Extension) runTool(ctx context.Context, name string, args map[string]any) (tool.Result, error) {
	callCtx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	rep, err := e.call(callCtx, map[string]any{
		"type":    "tool",
		"name":    name,
		"args":    args,
		"cwd":     currentDir(),
		"session": os.Getenv("G0LITE_SESSION"),
	})
	if err != nil {
		return tool.Result{}, err
	}
	if rep.Error != "" {
		return tool.Result{}, errors.New(rep.Error)
	}
	return tool.Result{Text: rep.Text, OK: rep.OK}, nil
}

func currentDir() string {
	cwd, _ := os.Getwd()
	return cwd
}

func (e *Extension) call(ctx context.Context, msg map[string]any) (reply, error) {
	w, _, err := e.ensure(ctx)
	if err != nil {
		return reply{}, err
	}
	rep, err := w.request(ctx, msg)
	if err != nil {
		e.mu.Lock()
		if e.worker == w {
			e.worker = nil
		}
		e.mu.Unlock()
		w.stop()
		return reply{}, err
	}
	return rep, nil
}

// ensure returns a running worker, starting the process and doing the
// initialize handshake when there is none.
func (e *Extension) ensure(ctx context.Context) (*worker, reply, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.worker != nil {
		select {
		case <-e.worker.done:
			e.worker = nil
		default:
			return e.worker, reply{}, nil
		}
	}
	w, rep, err := e.start(ctx)
	if err != nil {
		return nil, reply{}, err
	}
	e.worker = w
	return w, rep, nil
}

func (e *Extension) start(ctx context.Context) (*worker, reply, error) {
	argv := append([]string(nil), e.Manifest.Command...)
	arg0 := argv[0]
	if !filepath.IsAbs(arg0) && strings.ContainsAny(arg0, `/\`) {
		arg0 = filepath.Join(e.Dir, arg0)
	}
	argv[0] = arg0
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = e.Dir
	cmd.Env = append(os.Environ(), "G0LITE_EXT_NAME="+e.Name, "G0LITE_EXT_DIR="+e.Dir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, reply{}, fmt.Errorf("start: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, reply{}, fmt.Errorf("start: %w", err)
	}
	stderr := &tailBuffer{limit: 8192}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, reply{}, fmt.Errorf("start %s: %w", e.Manifest.Command[0], err)
	}
	w := &worker{
		ext:     e,
		cmd:     cmd,
		stdin:   stdin,
		pending: map[int]chan reply{},
		done:    make(chan struct{}),
		stderr:  stderr,
	}
	go w.readLoop(stdout)
	go w.wait()
	initCtx, cancel := context.WithTimeout(ctx, HandshakeTimeout)
	defer cancel()
	rep, err := w.request(initCtx, map[string]any{
		"type":      "initialize",
		"protocol":  Protocol,
		"g0lite":    version.Version,
		"extension": e.Name,
		"dir":       e.Dir,
		"cwd":       currentDir(),
		"home":      config.Home,
		"session":   os.Getenv("G0LITE_SESSION"),
	})
	if err != nil {
		w.stop()
		return nil, reply{}, fmt.Errorf("initialize: %v%s", err, stderr.suffix())
	}
	if rep.Error != "" {
		w.stop()
		return nil, reply{}, fmt.Errorf("initialize: %s%s", rep.Error, stderr.suffix())
	}
	if rep.Protocol != 0 && rep.Protocol != Protocol {
		w.stop()
		return nil, reply{}, fmt.Errorf("initialize: unsupported protocol %d", rep.Protocol)
	}
	return w, rep, nil
}

// stop kills this extension's worker, if running.
func (e *Extension) stop() {
	e.mu.Lock()
	w := e.worker
	e.worker = nil
	e.mu.Unlock()
	if w != nil {
		w.stop()
	}
}

// StopAll stops every running runtime extension. It is called on shutdown.
func StopAll() {
	mu.Lock()
	list := make([]*Extension, 0, len(extensions))
	for _, e := range extensions {
		list = append(list, e)
	}
	extensions = map[string]*Extension{}
	mu.Unlock()
	for _, e := range list {
		e.stop()
	}
}

// ResetForTest stops workers and resets registries for tests.
func ResetForTest() {
	StopAll()
	mu.Lock()
	ownCommands = map[string]bool{}
	ownTools = map[string]bool{}
	mu.Unlock()
}

// Loaded returns the names of extensions loaded by the last Load, sorted.
func Loaded() []string {
	mu.Lock()
	defer mu.Unlock()
	out := make([]string, 0, len(extensions))
	for name := range extensions {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// worker is one running extension process.
type worker struct {
	ext    *Extension
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stderr *tailBuffer

	writeMu sync.Mutex

	mu      sync.Mutex
	nextID  int
	pending map[int]chan reply
	exited  error

	done       chan struct{}
	finishOnce sync.Once
}

func (w *worker) readLoop(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 4096), maxLine)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rep reply
		if err := json.Unmarshal(line, &rep); err != nil {
			// Not protocol output (a stray print); ignore.
			continue
		}
		w.deliver(rep)
	}
	w.finish(fmt.Errorf("extension %s closed its output%s", w.ext.Name, w.stderr.suffix()))
}

func (w *worker) wait() {
	err := w.cmd.Wait()
	if err != nil {
		w.finish(fmt.Errorf("extension %s exited: %v%s", w.ext.Name, err, w.stderr.suffix()))
	} else {
		w.finish(fmt.Errorf("extension %s exited%s", w.ext.Name, w.stderr.suffix()))
	}
}

func (w *worker) finish(err error) {
	w.finishOnce.Do(func() {
		w.mu.Lock()
		w.exited = err
		close(w.done)
		for id, ch := range w.pending {
			delete(w.pending, id)
			select {
			case ch <- reply{ID: id, Error: err.Error()}:
			default:
			}
		}
		w.mu.Unlock()
	})
}

func (w *worker) deliver(rep reply) {
	w.mu.Lock()
	ch := w.pending[rep.ID]
	delete(w.pending, rep.ID)
	w.mu.Unlock()
	if ch != nil {
		ch <- rep
	}
}

func (w *worker) request(ctx context.Context, msg map[string]any) (reply, error) {
	select {
	case <-w.done:
		w.mu.Lock()
		err := w.exited
		w.mu.Unlock()
		if err == nil {
			err = fmt.Errorf("extension %s exited", w.ext.Name)
		}
		return reply{}, err
	default:
	}
	w.mu.Lock()
	w.nextID++
	id := w.nextID
	ch := make(chan reply, 1)
	w.pending[id] = ch
	w.mu.Unlock()
	msg["id"] = id
	line, err := json.Marshal(msg)
	if err != nil {
		w.mu.Lock()
		delete(w.pending, id)
		w.mu.Unlock()
		return reply{}, err
	}
	line = append(line, '\n')
	w.writeMu.Lock()
	_, werr := w.stdin.Write(line)
	w.writeMu.Unlock()
	if werr != nil {
		w.mu.Lock()
		delete(w.pending, id)
		w.mu.Unlock()
		w.finish(fmt.Errorf("extension %s: write: %v%s", w.ext.Name, werr, w.stderr.suffix()))
		return reply{}, werr
	}
	select {
	case rep := <-ch:
		if rep.Error != "" {
			return rep, errors.New(rep.Error)
		}
		return rep, nil
	case <-ctx.Done():
		w.mu.Lock()
		delete(w.pending, id)
		w.mu.Unlock()
		w.stop()
		return reply{}, ctx.Err()
	}
}

func (w *worker) stop() {
	_ = w.stdin.Close()
	select {
	case <-w.done:
		return
	case <-time.After(stopGrace):
	}
	if w.cmd.Process != nil {
		_ = w.cmd.Process.Kill()
	}
	select {
	case <-w.done:
	case <-time.After(2 * time.Second):
	}
}

// tailBuffer keeps the last limit bytes written to it.
type tailBuffer struct {
	mu    sync.Mutex
	buf   []byte
	limit int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.limit {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-b.limit:]...)
	}
	b.mu.Unlock()
	return len(p), nil
}

func (b *tailBuffer) suffix() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	text := strings.TrimSpace(string(b.buf))
	if text == "" {
		return ""
	}
	return ": " + text
}
