// Package sessionipc is the local transport and JSON-lines protocol for session
// control: `g0lite --session=<id> <command>` talking to a running session of
// the same user.
//
// Unix uses a Unix domain socket under /tmp/g0lite-<euid>-<home hash>. Windows
// uses a loopback TCP listener on 127.0.0.1 guarded by a random token, with
// its endpoint file in a private per-user directory under os.TempDir().
package sessionipc

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/jsonv"
)

// Limit is the maximum size in bytes of one JSON message line (16 MiB).
const Limit = 16 << 20

// maxIDLen keeps a Unix socket path under the sun_path limit (107 bytes).
const maxIDLen = 56

var (
	// ErrTooLarge means a message line exceeds Limit.
	ErrTooLarge = errors.New("session message exceeds limit")
	// ErrInvalidMessage means a line is not one JSON object.
	ErrInvalidMessage = errors.New("invalid session message")
	// ErrInvalidID means a session id is empty, too long, or has unsafe characters.
	ErrInvalidID = errors.New("Invalid session id")
)

// Listener accepts connections to one session endpoint. Addr returns the
// endpoint path (the same path File(id) gives).
type Listener interface {
	Accept() (Conn, error)
	Close() error
	Addr() string
}

// Conn is one connection to a session endpoint.
type Conn interface {
	io.Reader
	io.Writer
	io.Closer
}

// Message is one JSON object of the protocol.
type Message = map[string]any

// Folder returns the private directory that holds session endpoints, creating
// it if needed. It rejects symlinks, wrong ownership and non-private modes.
func Folder() (string, error) {
	return ensureFolder()
}

// File returns the endpoint path of session id, validating the id.
func File(id string) (string, error) {
	if !validID(id) {
		return "", ErrInvalidID
	}
	folder, err := Folder()
	if err != nil {
		return "", err
	}
	return filepath.Join(folder, id+".sock"), nil
}

func validID(id string) bool {
	if id == "" || len(id) > maxIDLen {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '_' || r == '-':
		default:
			return false
		}
	}
	return true
}

// resolveHome resolves config.Home like Python's paths.HOME.resolve(): symlinks
// of the existing prefix are resolved even when the home folder does not exist.
func resolveHome() string {
	home := config.Home
	if home == "" {
		home = config.DefaultHome()
	}
	if abs, err := filepath.Abs(home); err == nil {
		home = abs
	}
	home = filepath.Clean(home)
	p := home
	var rest []string
	for {
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			for i := len(rest) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, rest[i])
			}
			return resolved
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		rest = append(rest, filepath.Base(p))
		p = parent
	}
	return home
}

// instanceHash matches session.INSTANCE in g0lite: first 16 hex digits of
// sha256 of the resolved instance home path.
func instanceHash() string {
	sum := sha256.Sum256([]byte(resolveHome()))
	return hex.EncodeToString(sum[:])[:16]
}

// Probe reports whether session id answers. A stale endpoint is removed.
func Probe(id string) bool {
	path, err := File(id)
	if err != nil {
		return false
	}
	return probePath(path)
}

// Bind binds the endpoint of id. It does not check whether a live session
// already owns the id; use Claim for an atomic check-and-bind.
func Bind(id string) (Listener, error) {
	if !validID(id) {
		return nil, ErrInvalidID
	}
	var l Listener
	err := config.WithLock(func() error {
		path, err := File(id)
		if err != nil {
			return err
		}
		bound, err := bindPath(id, path)
		if err != nil {
			return err
		}
		l = bound
		return nil
	})
	if err != nil {
		return nil, err
	}
	return l, nil
}

// Claim checks and binds the endpoint of id under the instance lock. It
// removes a stale endpoint and fails if a live session already owns the id.
func Claim(id string) (Listener, error) {
	if !validID(id) {
		return nil, ErrInvalidID
	}
	var l Listener
	err := config.WithLock(func() error {
		if Probe(id) {
			return fmt.Errorf("The chat %s is open in another session", id)
		}
		path, err := File(id)
		if err != nil {
			return err
		}
		if err := removeStalePath(path); err != nil {
			return err
		}
		bound, err := bindPath(id, path)
		if err != nil {
			return err
		}
		l = bound
		return nil
	})
	if err != nil {
		return nil, err
	}
	return l, nil
}

// Connect connects to session id. It fails when the session is missing or
// unreachable.
func Connect(id string) (Conn, error) {
	path, err := File(id)
	if err != nil {
		return nil, err
	}
	return connectPath(path)
}

// Send sends {"command": line} to session id and reads one {"output", "code"}
// reply. A reply that never arrives (the connection ends first) counts as
// success with empty output and code 0, as in g0lite. An error means the
// session is missing or unreachable (or the message was invalid).
func Send(id, command string) (output string, code int, err error) {
	conn, err := Connect(id)
	if err != nil {
		return "", 0, err
	}
	defer conn.Close()
	if err := WriteMessage(conn, Message{"command": command}); err != nil {
		return "", 0, err
	}
	msg, err := ReadMessage(bufio.NewReader(conn))
	if err != nil {
		if errors.Is(err, ErrTooLarge) || errors.Is(err, ErrInvalidMessage) {
			return "", 0, err
		}
		// EOF or a connection dropped before the reply counts as success.
		return "", 0, nil
	}
	out, _ := msg["output"].(string)
	code = 0
	if n, ok := jsonv.AsInt(msg["code"]); ok {
		code = int(n)
	}
	return out, code, nil
}

// Running probes all endpoints and returns the ids that answer, sorted. Stale
// endpoints are removed.
func Running() []string {
	ids := []string{}
	folder, err := Folder()
	if err != nil {
		return ids
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return ids
	}
	var found []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".sock") {
			continue
		}
		id := strings.TrimSuffix(name, ".sock")
		if validID(id) {
			found = append(found, id)
		}
	}
	err = config.WithLock(func() error {
		for _, id := range found {
			if Probe(id) {
				ids = append(ids, id)
			}
		}
		return nil
	})
	if err != nil {
		ids = ids[:0]
		for _, id := range found {
			if Probe(id) {
				ids = append(ids, id)
			}
		}
	}
	sort.Strings(ids)
	return ids
}

// Sessions is an alias of Running, mirroring the sessions command in g0lite.
func Sessions() []string {
	return Running()
}

// Handler handles one incoming protocol message. reply may be called any
// number of times, also later and from other goroutines.
type Handler func(msg Message, reply func(Message) error)

// ServeConn reads messages from conn, one per line, and runs handle for each
// in its own goroutine so one can be answered while another arrives. Replies
// are serialized by NewReply. On EOF it waits for running handlers and returns
// nil; it waits after a normal EOF only, unlike a read error. ServeConn does
// not close conn.
func ServeConn(conn Conn, handle Handler) error {
	reader := bufio.NewReader(conn)
	reply := NewReply(conn)
	var wg sync.WaitGroup
	for {
		msg, err := ReadMessage(reader)
		if err != nil {
			if errors.Is(err, io.EOF) {
				wg.Wait()
				return nil
			}
			return err
		}
		wg.Add(1)
		go func(m Message) {
			defer wg.Done()
			defer func() { _ = recover() }()
			handle(m, reply)
		}(msg)
	}
}
