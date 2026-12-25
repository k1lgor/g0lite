//go:build windows

package sessionipc

import (
	"bufio"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/k1lgor/g0lite/internal/jsonv"
)

const (
	probeTimeout     = 500 * time.Millisecond
	probeAckTimeout  = 200 * time.Millisecond
	connectTimeout   = 5 * time.Second
	handshakeTimeout = 2 * time.Second
	maxTokenLine     = 256
)

func folderPath() string {
	name := os.Getenv("USERNAME")
	if u, err := user.Current(); err == nil && u.Username != "" {
		name = u.Username
	}
	if i := strings.LastIndexAny(name, `\/`); i >= 0 {
		name = name[i+1:]
	}
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		b.WriteString("user")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("g0lite-%s-%s", b.String(), instanceHash()))
}

func ensureFolder() (string, error) {
	path := folderPath()
	err := os.Mkdir(path, 0o700)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if err := RejectSymlinkAndOwnership(path); err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("Unsafe session directory: %s", path)
	}
	// Keep the directory restricted to this user, SYSTEM and Administrators,
	// with inheritance to the endpoint files inside it.
	if err := applyPrivateACL(path, true); err != nil {
		return "", err
	}
	return path, nil
}

// RejectSymlinkAndOwnership rejects a symlink or reparse point and a path
// owned by another user. Privacy on Windows comes from the restrictive DACL
// applied to the directory and endpoint files.
func RejectSymlinkAndOwnership(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("Unsafe session path (symlink): %s", path)
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attrs, err := windows.GetFileAttributes(p)
	if err != nil {
		return err
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("Unsafe session path (symlink): %s", path)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	if sd == nil {
		return fmt.Errorf("Unsafe session path: %s", path)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	trusted := owner != nil && owner.Equals(tu.User.Sid)
	if !trusted && owner != nil {
		// Elevated tokens create files owned by BUILTIN\Administrators even
		// though the token user is the logged-in account.
		if admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid); err == nil {
			trusted = owner.Equals(admins)
		}
	}
	if !trusted {
		return fmt.Errorf("Unsafe session path: %s", path)
	}
	return nil
}

func applyPrivateACL(path string, dir bool) error {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sid := tu.User.Sid.String()
	var sddl string
	if dir {
		sddl = "D:P(A;OICI;GA;;;SY)(A;OICI;GA;;;BA)(A;OICI;GA;;;" + sid + ")"
	} else {
		sddl = "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;" + sid + ")"
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	abs, err := sd.ToAbsolute()
	if err != nil {
		return err
	}
	dacl, _, err := abs.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil)
}

type endpoint struct {
	port  int
	token string
}

func parseEndpoint(data []byte, path string) (endpoint, error) {
	obj, err := jsonv.ParseObject(string(data), path)
	if err != nil {
		return endpoint{}, err
	}
	port, ok := jsonv.AsInt(obj["port"])
	if !ok || port <= 0 || port > 65535 {
		return endpoint{}, fmt.Errorf("invalid endpoint port in %s", path)
	}
	token, _ := obj["token"].(string)
	if len(token) < 16 || len(token) > maxTokenLine {
		return endpoint{}, fmt.Errorf("invalid endpoint token in %s", path)
	}
	return endpoint{port: int(port), token: token}, nil
}

func readEndpoint(path string) (endpoint, error) {
	if err := RejectSymlinkAndOwnership(path); err != nil {
		return endpoint{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return endpoint{}, err
	}
	return parseEndpoint(data, path)
}

func removeStalePath(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := RejectSymlinkAndOwnership(path); err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("Unsafe session path: %s", path)
	}
	err = os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func readLineLimit(r *bufio.Reader, max int) (string, error) {
	var line []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(line)+len(frag) > max {
			return "", ErrTooLarge
		}
		line = append(line, frag...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			if err == io.EOF && len(line) > 0 {
				break
			}
			return "", err
		}
		break
	}
	return strings.TrimRight(string(line), "\r\n"), nil
}

type tcpConn struct {
	net.Conn
	br *bufio.Reader
}

func (c *tcpConn) Read(p []byte) (int, error) {
	return c.br.Read(p)
}

type tcpListener struct {
	ln     net.Listener
	path   string
	port   int
	token  string
	mu     sync.Mutex
	closed bool
	err    error
}

func bindPath(id, path string) (Listener, error) {
	if _, err := os.Lstat(path); err == nil {
		return nil, fmt.Errorf("session %s is already bound", id)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return nil, fmt.Errorf("unexpected listener address: %v", ln.Addr())
	}
	token, err := randomToken()
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	data, err := jsonv.Marshal(map[string]any{"port": addr.Port, "token": token})
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		_ = ln.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		_ = ln.Close()
		return nil, err
	}
	if err := applyPrivateACL(path, false); err != nil {
		_ = os.Remove(path)
		_ = ln.Close()
		return nil, err
	}
	return &tcpListener{ln: ln, path: path, port: addr.Port, token: token}, nil
}

func (l *tcpListener) Addr() string {
	return l.path
}

func (l *tcpListener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return l.err
	}
	l.closed = true
	l.err = l.ln.Close()
	if data, err := os.ReadFile(l.path); err == nil && strings.Contains(string(data), l.token) {
		_ = os.Remove(l.path)
	}
	return l.err
}

func (l *tcpListener) Accept() (Conn, error) {
	for {
		conn, err := l.ln.Accept()
		if err != nil {
			return nil, err
		}
		br := bufio.NewReader(conn)
		probe, err := l.authenticate(conn, br)
		if err != nil || probe {
			_ = conn.Close()
			continue
		}
		return &tcpConn{Conn: conn, br: br}, nil
	}
}

// authenticate reads the token line. A line ending in " probe" is a liveness
// probe and is acknowledged, then closed without becoming a connection.
func (l *tcpListener) authenticate(conn net.Conn, br *bufio.Reader) (probe bool, err error) {
	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
	defer func() { _ = conn.SetDeadline(time.Time{}) }()
	line, err := readLineLimit(br, maxTokenLine+16)
	if err != nil {
		return false, err
	}
	if strings.HasSuffix(line, " probe") {
		probe = true
		line = strings.TrimSuffix(line, " probe")
	}
	if subtle.ConstantTimeCompare([]byte(line), []byte(l.token)) != 1 {
		return probe, errors.New("invalid session token")
	}
	if probe {
		if _, err := io.WriteString(conn, "ok\n"); err != nil {
			return true, err
		}
	}
	return probe, nil
}

func probePath(path string) bool {
	ep, err := readEndpoint(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false
		}
		// An endpoint file that exists but cannot be read or parsed is stale.
		if info, statErr := os.Lstat(path); statErr == nil && !info.IsDir() {
			if RejectSymlinkAndOwnership(path) == nil {
				_ = os.Remove(path)
			}
		}
		return false
	}
	conn, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", ep.port), probeTimeout)
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, windows.WSAECONNREFUSED) {
			_ = os.Remove(path)
			return false
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			// A full accept queue is still a live session.
			return true
		}
		return false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(probeAckTimeout))
	if _, err := io.WriteString(conn, ep.token+" probe\n"); err != nil {
		if isTimeout(err) {
			return true
		}
		_ = os.Remove(path)
		return false
	}
	br := bufio.NewReader(conn)
	line, err := readLineLimit(br, 16)
	if err != nil {
		if isTimeout(err) {
			// The listener accepted the connection but has not accepted yet.
			return true
		}
		// The port no longer belongs to this session; the endpoint is stale.
		_ = os.Remove(path)
		return false
	}
	if line != "ok" {
		_ = os.Remove(path)
		return false
	}
	return true
}

func connectPath(path string) (Conn, error) {
	ep, err := readEndpoint(path)
	if err != nil {
		return nil, err
	}
	conn, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", ep.port), connectTimeout)
	if err != nil {
		return nil, err
	}
	_ = conn.SetWriteDeadline(time.Now().Add(connectTimeout))
	if _, err := io.WriteString(conn, ep.token+"\n"); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetWriteDeadline(time.Time{})
	return &tcpConn{Conn: conn, br: bufio.NewReader(conn)}, nil
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
