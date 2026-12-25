//go:build windows

package sessionipc

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/k1lgor/g0lite/internal/jsonv"
)

// makeStale writes an endpoint file that points at a closed loopback port.
func makeStale(t *testing.T, id string) string {
	t.Helper()
	path, err := File(id)
	if err != nil {
		t.Fatalf("File: %v", err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	tokenBytes := make([]byte, 16)
	for i := range tokenBytes {
		tokenBytes[i] = byte(i + 1)
	}
	data, err := jsonv.Marshal(map[string]any{"port": port, "token": hex.EncodeToString(tokenBytes)})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return path
}

func TestWindowsFolderLocationAndACL(t *testing.T) {
	setupHome(t)
	folder, err := Folder()
	if err != nil {
		t.Fatalf("Folder: %v", err)
	}
	if !strings.HasPrefix(folder, os.TempDir()) {
		t.Fatalf("Folder = %q, want under %q", folder, os.TempDir())
	}
	base := filepath.Base(folder)
	if !strings.HasPrefix(base, "g0lite-") || !strings.HasSuffix(base, "-"+instanceHash()) {
		t.Fatalf("Folder base = %q", base)
	}

	// The directory ACL is protected and names only this user (plus SYSTEM
	// and Administrators), never Everyone or Authenticated Users.
	sd, err := windows.GetNamedSecurityInfo(folder, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo: %v", err)
	}
	sddl := sd.String()
	if sddl == "" {
		t.Fatal("empty folder SDDL")
	}
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatalf("GetTokenUser: %v", err)
	}
	sid := tu.User.Sid.String()
	// Windows SDDL abbreviates the built-in local Administrator account
	// (RID 500) as "LA" instead of writing the full SID.
	named := strings.Contains(sddl, sid) || (strings.HasSuffix(sid, "-500") && strings.Contains(sddl, ";LA)"))
	if !named {
		t.Fatalf("folder ACL does not name current user %s: %s", sid, sddl)
	}
	for _, bad := range []string{";;;WD)", ";;;AU)", ";;;BU)"} {
		if strings.Contains(sddl, bad) {
			t.Fatalf("folder ACL grants %s: %s", bad, sddl)
		}
	}
	control, _, err := sd.Control()
	if err != nil {
		t.Fatalf("Control: %v", err)
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("folder DACL is not protected: %s", sddl)
	}

	l, err := Bind("sock")
	if err != nil {
		t.Fatalf("Bind: %v", err)
	}
	path := l.Addr()
	if err := RejectSymlinkAndOwnership(path); err != nil {
		t.Fatalf("RejectSymlinkAndOwnership(endpoint): %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile endpoint: %v", err)
	}
	obj, err := jsonv.ParseObject(string(data), path)
	if err != nil {
		t.Fatalf("endpoint JSON: %v", err)
	}
	port, ok := jsonv.AsInt(obj["port"])
	if !ok || port <= 0 || port > 65535 {
		t.Fatalf("endpoint port = %v", obj["port"])
	}
	token, _ := obj["token"].(string)
	if len(token) < 32 {
		t.Fatalf("endpoint token = %q", token)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("endpoint still exists after Close: %v", err)
	}
}

func TestWindowsProbeAuthenticatesTokenAndRemovesStale(t *testing.T) {
	setupHome(t)
	l, err := Claim("auth")
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	defer l.Close()
	accepted := make(chan struct{}, 1)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			accepted <- struct{}{}
			br := bufio.NewReader(conn)
			if msg, err := ReadMessage(br); err == nil {
				_ = WriteMessage(conn, Message{"output": fmt.Sprint(msg["command"]), "code": 0})
			}
			_ = conn.Close()
		}
	}()
	if !Probe("auth") {
		t.Fatal("Probe(live) = false")
	}
	out, code, err := Send("auth", "hello")
	if err != nil || out != "hello" || code != 0 {
		t.Fatalf("Send = (%q, %d, %v)", out, code, err)
	}
	select {
	case <-accepted:
	default:
		t.Fatal("server did not accept")
	}

	// A tampered token must fail the probe and the endpoint is removed.
	path, _ := File("auth")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	obj, _ := jsonv.ParseObject(string(data), path)
	obj["token"] = strings.Repeat("0", 64)
	tampered, _ := jsonv.Marshal(obj)
	if err := os.WriteFile(path, tampered, 0o600); err != nil {
		t.Fatalf("WriteFile tampered: %v", err)
	}
	if Probe("auth") {
		t.Fatal("Probe accepted a wrong token")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("tampered endpoint not removed: %v", err)
	}
}

func TestWindowsRejectSymlinkAndConnectionRefused(t *testing.T) {
	setupHome(t)
	folder, err := Folder()
	if err != nil {
		t.Fatalf("Folder: %v", err)
	}
	link := filepath.Join(folder, "link")
	target := t.TempDir()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	defer os.Remove(link)
	if err := RejectSymlinkAndOwnership(link); err == nil {
		t.Fatal("RejectSymlinkAndOwnership accepted a symlink")
	}

	// A stale endpoint is removed by Probe.
	path := makeStale(t, "gone")
	if Probe("gone") {
		t.Fatal("Probe(stale) = true")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("stale endpoint not removed: %v", err)
	}
}
