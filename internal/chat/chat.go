// Package chat owns the current conversation's identity, storage, scrollback,
// inputs and background tasks, mirroring g0lite's extensions/chat.py.
//
// A chat lives in ~/.g0lite/chats/<id>/ with meta.json, inputs.json (the last
// INPUTS inputs), scrollback.jsonl, optional messages.jsonl and, for isolated
// chats, its own config.json and .env. It is written with its first message,
// or at once when isolated.
//
// Hook targets and their argument layouts:
//
//	extensions.chat.new     Args: [id string]            Result: *Chat
//	extensions.chat.load    Args: [id string, check bool]
//	extensions.chat.save    Args: nil
//	extensions.chat.change  Args: [id string, command string]
//	extensions.chat.end     Args: nil
//	extensions.chat.old     Args: [days int]             Result: []string folders
//	extensions.chat.restart Args: [args []string, resume bool] Result: []string
package chat

import (
	crand "crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/ui"
)

// INPUTS is how many inputs inputs.json keeps.
const INPUTS = 10

// Event is one piece of scrollback: Kind is "out", "err" or "in".
type Event struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// Chat is one conversation. ID is its ten lowercase letter/digit identifier;
// metadata (id, created, cwd and anything extensions keep, such as title) is
// reached through Meta and Update.
type Chat struct {
	ID string

	meta     map[string]any
	events   []Event
	history  []string
	saved    bool
	isolated bool
}

var (
	mu sync.Mutex

	current          *Chat
	firstCommand     string
	parsedLaunch     LaunchOptions
	launchIsolated   bool
	overrides        map[string]any
	pendingNewID     string
	launchResumeID   string
	launchResumeWord bool
	launchFirst      string
)

// Restart replaces the process with fresh arguments; set by app/kernel, called
// by Change with resume=false (the arguments already carry "resume <id>").
var Restart func(args []string, resume bool) error

// InUse, when set by the session package, rejects loading a chat that is open
// in another running session (check=true only probes).
var InUse func(id string, check bool) error

var errRestartUnavailable = errors.New("restart unavailable")

const idAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

// Identifier returns a fresh chat id: ten lowercase letters or digits.
func Identifier() string {
	var b [10]byte
	raw := make([]byte, len(b))
	if _, err := io.ReadFull(crand.Reader, raw); err != nil {
		// crypto/rand should never fail; fall back to time-based mixing.
		now := time.Now().UnixNano()
		for i := range b {
			b[i] = idAlphabet[int(uint64(now>>uint(i*3))%uint64(len(idAlphabet)))]
		}
		return string(b[:])
	}
	for i := range b {
		b[i] = idAlphabet[int(raw[i])%len(idAlphabet)]
	}
	return string(b[:])
}

func isAlnum(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		// Python str.isalnum accepts unicode letters and digits.
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// Folder returns the folder of chat id, or of the current chat when id is "".
func Folder(id string) string {
	if id == "" {
		c := Current()
		if c == nil {
			return ""
		}
		id = c.ID
	}
	return filepath.Join(config.Home, "chats", id)
}

// layer returns the chat's own writable config layer when it is isolated
// (explicitly, or because it has a saved config.json).
func layerFor(id string, isolated bool) string {
	root := Folder(id)
	if isolated || isFile(filepath.Join(root, "config.json")) {
		return root
	}
	return ""
}

func layer(id string) string {
	mu.Lock()
	isolated := launchIsolated
	mu.Unlock()
	return layerFor(id, isolated)
}

func isFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// Current returns the open chat, or nil when there is none.
func Current() *Chat {
	mu.Lock()
	defer mu.Unlock()
	return current
}

// ID returns the current chat's id, or "".
func ID() string {
	mu.Lock()
	defer mu.Unlock()
	if current == nil {
		return ""
	}
	return current.ID
}

// Dir returns the current chat's folder, or "".
func Dir() string {
	return dirOf(Current())
}

func dirOf(c *Chat) string {
	if c == nil {
		return ""
	}
	mu.Lock()
	id := c.ID
	mu.Unlock()
	if id == "" {
		return ""
	}
	return filepath.Join(config.Home, "chats", id)
}

// Meta returns a copy of the current chat's metadata (empty when no chat).
func Meta() map[string]any { return Current().Meta() }

// Meta returns a copy of the chat's metadata.
func (c *Chat) Meta() map[string]any {
	mu.Lock()
	defer mu.Unlock()
	if c == nil || c.meta == nil {
		return map[string]any{}
	}
	out := jsonv.DeepCopy(c.meta)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

// Events returns a copy of the current chat's scrollback.
func Events() []Event { return Current().Events() }

// Events returns a copy of the chat's scrollback.
func (c *Chat) Events() []Event {
	mu.Lock()
	defer mu.Unlock()
	if c == nil {
		return []Event{}
	}
	return append([]Event{}, c.events...)
}

// Record appends a piece of scrollback to the current chat and, once saved, to
// its scrollback.jsonl file.
func Record(kind, text string) { Current().Record(kind, text) }

// Record appends a piece of scrollback to the chat and, once saved, to its
// scrollback.jsonl file.
func (c *Chat) Record(kind, text string) {
	if c == nil {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	ev := Event{Kind: kind, Text: text}
	c.events = append(c.events, ev)
	if c.saved && c.ID != "" {
		dir := filepath.Join(config.Home, "chats", c.ID)
		_ = os.MkdirAll(dir, 0o700)
		if f, err := os.OpenFile(filepath.Join(dir, "scrollback.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.WriteString(Line(ev))
			_ = f.Close()
		}
	}
}

// History returns a copy of the current chat's inputs in memory.
func History() []string { return Current().History() }

// History returns a copy of all inputs kept in memory.
func (c *Chat) History() []string {
	mu.Lock()
	defer mu.Unlock()
	if c == nil {
		return []string{}
	}
	return append([]string{}, c.history...)
}

// Inputs returns the last INPUTS inputs of the current chat.
func Inputs() []string { return Current().Inputs() }

// Inputs returns the last INPUTS inputs of the chat.
func (c *Chat) Inputs() []string {
	mu.Lock()
	defer mu.Unlock()
	if c == nil {
		return []string{}
	}
	n := len(c.history)
	if n > INPUTS {
		n = INPUTS
	}
	out := make([]string, n)
	copy(out, c.history[len(c.history)-n:])
	return out
}

// AddInput appends an input to the current chat's history.
func AddInput(text string) { Current().AddInput(text) }

// AddInput appends an input to the chat's history.
func (c *Chat) AddInput(text string) {
	if c == nil {
		return
	}
	mu.Lock()
	c.history = append(c.history, text)
	mu.Unlock()
}

// Update sets a metadata field, or removes it when value is nil. A chat
// already on disk is saved at once.
func Update(key string, value any) { Current().Update(key, value) }

// Update sets a metadata field, or removes it with nil. A saved current chat
// is written at once.
func (c *Chat) Update(key string, value any) {
	if c == nil {
		return
	}
	mu.Lock()
	if value == nil {
		delete(c.meta, key)
	} else {
		if c.meta == nil {
			c.meta = map[string]any{}
		}
		c.meta[key] = value
	}
	saveNow := c.saved && c == current
	mu.Unlock()
	if saveNow {
		_ = Save()
	}
}

// Saved reports whether the current chat has been written to disk.
func Saved() bool { return Current().Saved() }

// Saved reports whether the chat has been written to disk.
func (c *Chat) Saved() bool {
	mu.Lock()
	defer mu.Unlock()
	return c != nil && c.saved
}

// Isolated reports whether this process was launched with --isolated.
func Isolated() bool {
	mu.Lock()
	defer mu.Unlock()
	return launchIsolated
}

// Isolated reports whether the chat belongs to an explicitly isolated launch.
func (c *Chat) Isolated() bool {
	mu.Lock()
	defer mu.Unlock()
	return c != nil && c.isolated
}

// Save writes the current chat to disk: the last INPUTS inputs, the initial
// scrollback if the chat is new, then meta.json.
func Save() error {
	_, err := hook.Do("extensions.chat.save", nil, func(c *hook.Call) error {
		return saveImpl()
	})
	return err
}

func saveImpl() error {
	mu.Lock()
	defer mu.Unlock()
	if current == nil {
		return errors.New("No chat is open")
	}
	c := current
	dir := filepath.Join(config.Home, "chats", c.ID)
	inputs := lastInputs(c.history)
	if err := writeFiles(dir, c.meta, inputs, c.events, !c.saved); err != nil {
		return err
	}
	c.saved = true
	return nil
}

func lastInputs(history []string) []string {
	n := len(history)
	if n > INPUTS {
		n = INPUTS
	}
	out := make([]string, n)
	copy(out, history[len(history)-n:])
	return out
}

func writeFiles(dir string, meta map[string]any, inputs []string, scrollback []Event, writeScrollback bool) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if inputs == nil {
		inputs = []string{}
	}
	if meta == nil {
		meta = map[string]any{}
	}
	b, err := jsonv.Indent(inputs)
	if err != nil {
		return err
	}
	if err := config.Write(filepath.Join(dir, "inputs.json"), string(b)); err != nil {
		return err
	}
	if writeScrollback {
		var sb strings.Builder
		for _, ev := range scrollback {
			sb.WriteString(Line(ev))
		}
		if err := config.Write(filepath.Join(dir, "scrollback.jsonl"), sb.String()); err != nil {
			return err
		}
	}
	b, err = jsonv.Indent(meta)
	if err != nil {
		return err
	}
	return config.Write(filepath.Join(dir, "meta.json"), string(b))
}

func freshMeta(id, cwd string) map[string]any {
	if cwd == "" {
		wd, err := os.Getwd()
		if err == nil {
			cwd = wd
		}
	} else if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}
	return map[string]any{
		"id":      id,
		"created": time.Now().Format("2006-01-02 15:04:05"),
		"cwd":     cwd,
	}
}

// New opens a new empty chat in cwd (the process working directory when empty).
// An isolated launch saves its overrides and opens the chat at once.
func New(cwd string) (*Chat, error) { return newWithID("", cwd) }

// NewWithID opens a new empty chat with a given id (used by an isolated launch
// that reserved its id before trust).
func NewWithID(id, cwd string) (*Chat, error) {
	if id != "" && !isAlnum(id) {
		return nil, fmt.Errorf("Invalid chat %s", id)
	}
	return newWithID(id, cwd)
}

func newWithID(id, cwd string) (*Chat, error) {
	var created *Chat
	res, err := hook.Do("extensions.chat.new", []any{id}, func(c *hook.Call) error {
		useID, _ := c.Args[0].(string)
		if useID == "" {
			useID = Identifier()
		}
		ch := &Chat{
			ID:      useID,
			meta:    freshMeta(useID, cwd),
			events:  []Event{},
			history: []string{},
		}
		mu.Lock()
		ch.isolated = launchIsolated
		current = ch
		mu.Unlock()
		created = ch
		if config.Local() != "" {
			dir := filepath.Join(config.Home, "chats", useID)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return err
			}
			mu.Lock()
			ov := cloneMap(overrides)
			mu.Unlock()
			if ov == nil {
				ov = map[string]any{}
			}
			if err := config.Save(ov, true); err != nil {
				return err
			}
			if err := Save(); err != nil {
				return err
			}
		}
		c.SetResult(ch)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if ch, ok := res.(*Chat); ok {
		if ch != nil && ch != created {
			mu.Lock()
			current = ch
			mu.Unlock()
		}
		return ch, nil
	}
	if created != nil {
		return created, nil
	}
	return nil, nil
}

// Load reads a saved chat. With check=true it only validates, leaving the
// current chat (and its config layer) unchanged; extensions validate their
// files on the same hook when check is set.
func Load(id string, check bool) error {
	_, err := hook.Do("extensions.chat.load", []any{id, check}, func(c *hook.Call) error {
		return loadImpl(id, check)
	})
	return err
}

func loadImpl(id string, check bool) error {
	mu.Lock()
	curID := ""
	if current != nil {
		curID = current.ID
	}
	mu.Unlock()
	if isAlnum(id) && id != curID && InUse != nil {
		if err := InUse(id, check); err != nil {
			return err
		}
	}
	if !isAlnum(id) {
		return fmt.Errorf("No chat with the id '%s'", id)
	}
	dir := filepath.Join(config.Home, "chats", id)
	metaFile := filepath.Join(dir, "meta.json")
	if st, err := os.Stat(metaFile); err != nil || st.IsDir() {
		return fmt.Errorf("No chat with the id '%s'", id)
	}
	info, err := readJSONFile(metaFile)
	if err != nil {
		return err
	}
	meta, ok := info.(map[string]any)
	if !ok {
		return fmt.Errorf("Invalid chat %s", id)
	}
	if v, ok := meta["id"].(string); !ok || v != id {
		return fmt.Errorf("Invalid chat %s", id)
	}
	rows, err := readJSONLFile(filepath.Join(dir, "scrollback.jsonl"))
	if err != nil {
		return err
	}
	events := make([]Event, 0, len(rows))
	for _, row := range rows {
		obj, ok := row.(map[string]any)
		if !ok {
			return fmt.Errorf("Invalid scrollback for chat %s", id)
		}
		kind, ok := obj["kind"].(string)
		if !ok || (kind != "in" && kind != "out" && kind != "err") {
			return fmt.Errorf("Invalid scrollback for chat %s", id)
		}
		text, ok := obj["text"].(string)
		if !ok {
			return fmt.Errorf("Invalid scrollback for chat %s", id)
		}
		events = append(events, Event{Kind: kind, Text: text})
	}
	inputs, err := readHistory(dir, id)
	if err != nil {
		return err
	}
	if check {
		if root := layer(id); root != "" {
			if _, err := config.Read(filepath.Join(root, "config.json")); err != nil {
				return err
			}
			if _, err := config.Variables(root); err != nil {
				return err
			}
		}
		return nil
	}
	mu.Lock()
	if current == nil {
		current = &Chat{ID: id}
	}
	c := current
	c.ID = id
	c.meta = meta
	c.events = events
	c.history = inputs
	c.saved = true
	c.isolated = launchIsolated
	mu.Unlock()
	if root := layer(id); root != "" {
		config.SetLocal(root)
	}
	return nil
}

func readJSONFile(file string) (any, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var v any
	if err := jsonv.Decode(data, &v); err != nil {
		return nil, fmt.Errorf("%s: %v", file, err)
	}
	return v, nil
}

// readJSONLFile reads JSON records split at line feeds only, whatever the
// decoded text holds.
func readJSONLFile(file string) ([]any, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	out := make([]any, 0)
	for _, text := range strings.Split(string(data), "\n") {
		if text == "" {
			continue
		}
		var v any
		if err := jsonv.Decode([]byte(text), &v); err != nil {
			return nil, fmt.Errorf("%s: %v", file, err)
		}
		out = append(out, v)
	}
	return out, nil
}

func readHistory(dir, id string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "inputs.json"))
	if err != nil {
		return nil, err
	}
	var v any
	if err := jsonv.Decode(data, &v); err != nil {
		return nil, fmt.Errorf("%s: %v", filepath.Join(dir, "inputs.json"), err)
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("Invalid history for chat %s", id)
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("Invalid history for chat %s", id)
		}
		out = append(out, s)
	}
	return out, nil
}

// Line encodes one value as a JSONL record: compact JSON without HTML escaping,
// ending in one line feed.
func Line(v any) string {
	b, err := jsonv.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b) + "\n"
}

// Lines reads a .jsonl file: one decoded value per line, split only at line
// feeds.
func Lines(file string) ([]any, error) {
	return readJSONLFile(file)
}

// MessagesFile returns the current chat's messages.jsonl path, or "".
func MessagesFile() string {
	return Current().MessagesFile()
}

// MessagesFile returns the chat's messages.jsonl path, or "".
func (c *Chat) MessagesFile() string {
	dir := dirOf(c)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "messages.jsonl")
}

// AppendMessage appends one message to the current chat's messages.jsonl when
// the chat is on disk. The agent owns the conversation; this is the file part.
func AppendMessage(message any) error {
	c := Current()
	if c == nil {
		return nil
	}
	mu.Lock()
	defer mu.Unlock()
	if !c.saved || c.ID == "" {
		return nil
	}
	b, err := jsonv.Marshal(message)
	if err != nil {
		return err
	}
	dir := filepath.Join(config.Home, "chats", c.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "messages.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(string(b) + "\n")
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

// Clone creates a new chat holding copies of the current isolated layer's
// config.json and .env, with fresh meta, empty inputs and empty scrollback,
// and makes it the current chat (saved on disk). Its id is Current().ID.
func Clone() error {
	source := config.Local()
	id, meta, err := cloneSource(source)
	if err != nil {
		return err
	}
	mu.Lock()
	current = &Chat{
		ID:       id,
		meta:     meta,
		events:   []Event{},
		history:  []string{},
		saved:    true,
		isolated: launchIsolated,
	}
	mu.Unlock()
	return nil
}

func cloneSource(source string) (string, map[string]any, error) {
	if source == "" {
		return "", nil, errors.New("No isolated config to clone")
	}
	id := Identifier()
	root := filepath.Join(config.Home, "chats", id)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", nil, err
	}
	fail := func(err error) (string, map[string]any, error) {
		_ = os.RemoveAll(root)
		return "", nil, err
	}
	cfgData, err := os.ReadFile(filepath.Join(source, "config.json"))
	if err != nil {
		return fail(err)
	}
	if err := config.Write(filepath.Join(root, "config.json"), string(cfgData)); err != nil {
		return fail(err)
	}
	envFile := filepath.Join(source, ".env")
	if isFile(envFile) {
		envData, err := os.ReadFile(envFile)
		if err != nil {
			return fail(err)
		}
		if err := config.Write(filepath.Join(root, ".env"), string(envData)); err != nil {
			return fail(err)
		}
		_ = os.Chmod(filepath.Join(root, ".env"), 0o600)
	}
	meta := freshMeta(id, "")
	if err := writeFiles(root, meta, []string{}, nil, true); err != nil {
		return fail(err)
	}
	return id, meta, nil
}

// Change validates the destination then restarts into it: another chat by id,
// or a fresh empty chat at once when id is "" (cloning the isolated layer when
// one is selected).
func Change(id string) error { return ChangeCommand(id, "") }

// ChangeCommand is Change with an optional command to run in the resumed chat.
func ChangeCommand(id, command string) error {
	_, err := hook.Do("extensions.chat.change", []any{id, command}, func(c *hook.Call) error {
		useID, _ := c.Args[0].(string)
		cmd, _ := c.Args[1].(string)
		if useID != "" {
			if err := Load(useID, true); err != nil {
				return err
			}
		} else {
			if Restart == nil {
				return errRestartUnavailable
			}
			if local := config.Local(); local != "" {
				newID, _, err := cloneSource(local)
				if err != nil {
					return err
				}
				useID = newID
			}
			ui.Clear()
		}
		mu.Lock()
		isolated := launchIsolated
		mu.Unlock()
		argv := make([]string, 0, 4)
		if isolated {
			argv = append(argv, "--isolated")
		}
		if useID != "" {
			argv = append(argv, "resume", useID)
			if cmd != "" {
				argv = append(argv, cmd)
			}
		}
		if Restart == nil {
			return errRestartUnavailable
		}
		return Restart(argv, false)
	})
	return err
}

// Resume loads a chat the way the resume command does: loads it, applies
// launch overrides to the isolated layer when needed, and records the optional
// command to run once the session is up.
func Resume(id, command string) error {
	if err := Load(id, false); err != nil {
		return err
	}
	if err := applyResumeOverrides(); err != nil {
		return err
	}
	SetFirst(command)
	return nil
}

func applyResumeOverrides() error {
	mu.Lock()
	ov := cloneMap(overrides)
	mu.Unlock()
	local := config.Local()
	if local == "" {
		return nil
	}
	if len(ov) > 0 || !isFile(filepath.Join(local, "config.json")) {
		if ov == nil {
			ov = map[string]any{}
		}
		return config.Save(ov, true)
	}
	return nil
}

// First returns the command a resumed session runs once it is up.
func First() string {
	mu.Lock()
	defer mu.Unlock()
	return firstCommand
}

// SetFirst records the command a resumed session runs once it is up.
func SetFirst(command string) {
	mu.Lock()
	firstCommand = command
	mu.Unlock()
}

// TakeFirst returns and clears the pending first command.
func TakeFirst() string {
	mu.Lock()
	defer mu.Unlock()
	cmd := firstCommand
	firstCommand = ""
	return cmd
}

// Open applies the boot open after plugin discovery and trust: an --isolated
// launch that reserved a new id opens and saves that chat; a launched
// `resume <id>` loads it (with any launch overrides); otherwise an interactive
// terminal session with no chat opens a new one in cwd. Piped or one-shot runs
// without --isolated stay in memory.
func Open(cwd string) error {
	mu.Lock()
	pending := pendingNewID
	pendingNewID = ""
	resumeID := launchResumeID
	resumeWord := launchResumeWord
	first := launchFirst
	var cur *Chat
	if current != nil {
		cur = current
	}
	mu.Unlock()
	if pending != "" {
		if cur != nil && cur.ID == pending {
			return nil
		}
		_, err := NewWithID(pending, cwd)
		return err
	}
	if cur != nil {
		return nil
	}
	if resumeID != "" {
		if err := Load(resumeID, false); err != nil {
			return err
		}
		if err := applyResumeOverrides(); err != nil {
			return err
		}
		SetFirst(first)
		return nil
	}
	if resumeWord {
		return nil
	}
	opts := ParsedLaunch()
	if opts.Target != "" && len(opts.Args) > 0 {
		return nil
	}
	if ui.StdinIsTTY() && ui.StdoutIsTTY() {
		_, err := New(cwd)
		return err
	}
	return nil
}

// Recorder passes text on to a stream and records it line by line as
// scrollback of the given kind, like chat.py's Recorder.
type Recorder struct {
	Stream  io.Writer
	Kind    string
	pending string
	mu      sync.Mutex
}

// NewRecorder wraps stream, recording complete lines under kind ("out"/"err").
func NewRecorder(stream io.Writer, kind string) *Recorder {
	return &Recorder{Stream: stream, Kind: kind}
}

// Write passes p on first, then records every line completed by it.
func (r *Recorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n, err := r.Stream.Write(p)
	if err != nil {
		return n, err
	}
	parts := strings.Split(r.pending+string(p), "\n")
	r.pending = parts[len(parts)-1]
	if len(parts) > 1 {
		Record(r.Kind, strings.Join(parts[:len(parts)-1], "\n")+"\n")
	}
	return n, nil
}

// Reset clears the current chat, launch selection, tasks and config layer.
// Intended for tests and a fresh boot.
func Reset() {
	mu.Lock()
	current = nil
	firstCommand = ""
	parsedLaunch = LaunchOptions{}
	launchIsolated = false
	overrides = nil
	pendingNewID = ""
	launchResumeID = ""
	launchResumeWord = false
	launchFirst = ""
	mu.Unlock()
	taskMu.Lock()
	for _, t := range tasks {
		t.cancel()
	}
	tasks = map[uint64]taskEntry{}
	taskMu.Unlock()
	config.SetLocal("")
}

func cloneMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := jsonv.DeepCopy(m)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

// sortRows is shared by listing helpers.
func sortRows(rows []Row) {
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].When.After(rows[j].When) })
}
