package terminal

import (
	"crypto/rand"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/tool"
)

// SpawnSpec is what a terminal session runs and its environment, as returned
// by the hook extensions.terminal.spawn (whose argument is the marker,
// "[a0:<hex>:") or by the platform default. Env is the full environment of the
// shell process; when nil the platform default is used (on Windows the parent's
// environment is inherited).
//
// The Unix default is bash --noprofile --norc --noediting with PS1 set to the
// marker, $? and "]". The Windows default is a PowerShell dispatcher whose
// command line is derived from the marker; if a hook keeps that command the
// dispatcher protocol stays in use, while a custom command has dot-source lines
// typed into its console and must print the marker prompt itself.
type SpawnSpec struct {
	Argv []string
	Env  map[string]string
}

// Shell is a persistent shell in a pseudo-terminal. It is busy from a command
// until its prompt comes back.
type Shell struct {
	marker string
	prompt *regexp.Regexp
	script string
	plat   *platformShell

	mu          sync.Mutex
	raw         string
	carry       []byte // incomplete UTF-8 sequence from the last read
	pending     string // unfinished last line
	text        string // complete output for the model
	busy        bool
	status      string
	echoWant    string // Windows: console echo still expected for sent input
	echoMatched []byte // echo bytes matched so far, released on mismatch

	started    bool
	background bool
	command    string
	since      time.Time
	lastUsed   time.Time

	closed    atomic.Bool
	closeOnce sync.Once
	turn      sync.Mutex // calls to one shell take turns, in the order they came
}

// spawnSpec asks extensions.terminal.spawn what a session runs with the given
// marker, defaulting to the platform shell (bash on Unix, PowerShell on Windows).
// The second result is true when the command is still the platform default
// (its environment may have been changed by a hook).
func spawnSpec(marker string) (SpawnSpec, bool) {
	def := defaultSpawn(marker)
	defArgv := append([]string(nil), def.Argv...)
	res, err := hook.Do("extensions.terminal.spawn", []any{marker}, func(c *hook.Call) error {
		c.SetResult(def)
		return nil
	})
	spec := def
	if err == nil {
		switch s := res.(type) {
		case SpawnSpec:
			spec = s
		case *SpawnSpec:
			if s != nil {
				spec = *s
			}
		}
	}
	return spec, sameArgv(spec.Argv, defArgv)
}

func sameArgv(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// newShell opens a persistent shell for a new terminal session.
func newShell() (*Shell, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	marker := fmt.Sprintf("[a0:%x:", b)
	prompt := regexp.MustCompile(regexp.QuoteMeta(marker) + `([0-9]+)\]$`)
	spec, isDefault := spawnSpec(marker)
	f, err := os.CreateTemp("", "g0lite-*"+scriptExt)
	if err != nil {
		return nil, err
	}
	script := f.Name()
	_ = f.Close()
	s := &Shell{marker: marker, prompt: prompt, script: script, busy: true, status: "0"}
	p, err := startPlatformShell(spec, marker, isDefault, s.appendRaw)
	if err != nil {
		_ = os.Remove(script)
		return nil, err
	}
	s.plat = p
	return s, nil
}

// appendRaw feeds bytes from the pseudo-terminal into the raw buffer. It is
// the incremental UTF-8 decoder ("replace"): a sequence split across reads is
// held until the rest arrives, and invalid bytes become U+FFFD.
func (s *Shell) appendRaw(data []byte) {
	if len(data) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	buf := make([]byte, 0, len(s.carry)+len(data))
	buf = append(buf, s.carry...)
	buf = append(buf, data...)
	var out []byte
	i := 0
	for i < len(buf) {
		if buf[i] < utf8.RuneSelf {
			out = append(out, buf[i])
			i++
			continue
		}
		r, size := utf8.DecodeRune(buf[i:])
		if r == utf8.RuneError && size == 1 {
			if !utf8.FullRune(buf[i:]) {
				break
			}
			out = utf8.AppendRune(out, utf8.RuneError)
			i++
			continue
		}
		out = append(out, buf[i:i+size]...)
		i += size
	}
	if i < len(buf) {
		s.carry = append([]byte(nil), buf[i:]...)
	} else {
		s.carry = nil
	}
	s.raw += s.filterEchoLocked(string(out))
}

// filterEchoLocked drops the console echo of input the Windows backend sent
// to a cooked console read (which echoes typed text back). If the next bytes
// do not match the expected echo, the matched bytes are released as output.
func (s *Shell) filterEchoLocked(data string) string {
	for len(data) > 0 && s.echoWant != "" {
		i := 0
		for i < len(data) && i < len(s.echoWant) && data[i] == s.echoWant[i] {
			s.echoMatched = append(s.echoMatched, data[i])
			i++
		}
		if i == len(s.echoWant) {
			s.echoWant = ""
			s.echoMatched = nil
			return data[i:]
		}
		if i > 0 {
			s.echoWant = s.echoWant[i:]
			data = data[i:]
			if len(data) == 0 {
				return ""
			}
			continue
		}
		released := string(s.echoMatched) + data
		s.echoWant = ""
		s.echoMatched = nil
		return released
	}
	return data
}

// releaseEcho gives back any partial echo held and forgets an unmatched echo.
func (s *Shell) releaseEcho() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.echoMatched) > 0 {
		s.raw += string(s.echoMatched)
		s.echoMatched = nil
	}
	s.echoWant = ""
}

// absorbLocked takes in what arrived: whole lines are kept for the model.
// It returns true when anything came. s.mu must be held.
func (s *Shell) absorbLocked() bool {
	came := s.raw
	s.raw = ""
	combined := s.pending + came
	parts := splitOnNewline(combined)
	s.pending = parts[len(parts)-1]
	lines := parts[:len(parts)-1]
	var b []byte
	for _, line := range lines {
		b = append(b, clean(line)...)
		b = append(b, '\n')
	}
	s.text = tool.Shorten(s.text + string(b))
	tail := clean(s.pending)
	if idx := s.prompt.FindStringSubmatchIndex(tail); idx != nil {
		s.busy = false
		s.status = tail[idx[2]:idx[3]]
		s.pending = tail[:idx[0]]
	}
	if utf8.RuneCountInString(s.pending) > tool.LIMIT {
		s.pending = tool.Shorten(s.pending) // keep the tail, where a prompt may have begun
	}
	return came != ""
}

// splitOnNewline mirrors Python's str.split("\n"): it always yields at least one part.
func splitOnNewline(text string) []string {
	parts := make([]string, 0, 8)
	start := 0
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			parts = append(parts, text[start:i])
			start = i + 1
		}
	}
	parts = append(parts, text[start:])
	return parts
}

func (s *Shell) absorb() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.absorbLocked()
}

func (s *Shell) absorbAndView() (came, busy bool, status, text, pending string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	came = s.absorbLocked()
	return came, s.busy, s.status, s.text, s.pending
}

// takeOutput returns all output not yet handed over, trimmed of newlines at
// its ends, and clears it. It also reports the busy state and exit status.
func (s *Shell) takeOutput() (string, bool, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tail := clean(s.pending)
	result := trimNewlines(s.text + tail)
	s.text, s.pending = "", ""
	return result, s.busy, s.status
}

func trimNewlines(text string) string {
	start, end := 0, len(text)
	for start < end && text[start] == '\n' {
		start++
	}
	for end > start && text[end-1] == '\n' {
		end--
	}
	return text[start:end]
}

func (s *Shell) emptyOutput() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.TrimSpace(s.text+s.pending) == ""
}

func (s *Shell) isStarted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started
}

func (s *Shell) markStarted() {
	s.mu.Lock()
	s.started = true
	s.mu.Unlock()
}

func (s *Shell) isBusy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.busy
}

func (s *Shell) markBusy(command string) {
	s.mu.Lock()
	s.busy = true
	s.command = command
	s.since = time.Now()
	s.mu.Unlock()
}

func (s *Shell) touch() {
	s.mu.Lock()
	s.lastUsed = time.Now()
	s.mu.Unlock()
}

func (s *Shell) lastUse() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastUsed
}

func (s *Shell) backgroundFlag() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.background
}

func (s *Shell) setBackground(v bool) {
	s.mu.Lock()
	s.background = v
	s.mu.Unlock()
}

func (s *Shell) hasExited() bool {
	if s.plat == nil {
		return false
	}
	_, ok := s.plat.exited()
	return ok
}

func (s *Shell) exitedCode() (int, bool) {
	if s.plat == nil {
		return 0, false
	}
	return s.plat.exited()
}

// run writes command to the session's script file and runs it with dot-source
// (`. file`), typed as one short line: any length, quoting and line breaks work
// and what the command changes in the shell stays.
func (s *Shell) run(command string) error {
	if s.closed.Load() {
		return fmt.Errorf("write: bad file descriptor")
	}
	if err := os.WriteFile(s.script, scriptBytes(command), 0o600); err != nil {
		return err
	}
	return s.plat.runScript(s.script)
}

func (s *Shell) send(text string) error {
	if s.closed.Load() {
		return fmt.Errorf("write: bad file descriptor")
	}
	want := echoExpectation(text)
	if want != "" {
		s.mu.Lock()
		if len(s.echoMatched) > 0 {
			s.raw += string(s.echoMatched)
		}
		s.echoMatched = nil
		s.echoWant = want
		s.mu.Unlock()
	}
	err := s.plat.write([]byte(text))
	if err != nil && want != "" {
		s.mu.Lock()
		if len(s.echoMatched) > 0 {
			s.raw += string(s.echoMatched)
		}
		s.echoMatched = nil
		s.echoWant = ""
		s.mu.Unlock()
	}
	return err
}

// close ends the shell: it is asked to hang up, which it passes on to what it
// started, then killed. The script file is removed.
func (s *Shell) close() {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		if s.plat != nil {
			s.plat.close()
		}
		if s.script != "" {
			_ = os.Remove(s.script)
		}
	})
}

// shlexQuote mirrors Python shlex.quote for Unix shell words.
func shlexQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '_' || r == '@' || r == '%' || r == '+' || r == '=' || r == ':' || r == ',' || r == '.' || r == '/' || r == '-') {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	out := "'"
	for _, r := range s {
		if r == '\'' {
			out += `'"'"'`
		} else {
			out += string(r)
		}
	}
	return out + "'"
}
