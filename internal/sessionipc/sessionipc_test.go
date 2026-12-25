package sessionipc

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/jsonv"
)

func setupHome(t *testing.T) string {
	t.Helper()
	oldHome, oldRoot := config.Home, config.Root
	home := t.TempDir()
	config.SetDirs(home, "")
	t.Cleanup(func() {
		if folder, err := Folder(); err == nil {
			_ = os.RemoveAll(folder)
		}
		config.Home, config.Root = oldHome, oldRoot
	})
	return home
}

func startServer(t *testing.T, l Listener, handle Handler) {
	t.Helper()
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func(c Conn) {
				defer c.Close()
				_ = ServeConn(c, handle)
			}(conn)
		}
	}()
}

func TestLimitConstant(t *testing.T) {
	if Limit != 16<<20 {
		t.Fatalf("Limit = %d, want %d", Limit, 16<<20)
	}
}

func TestFolderAndFileValidation(t *testing.T) {
	setupHome(t)
	folder, err := Folder()
	if err != nil {
		t.Fatalf("Folder: %v", err)
	}
	if st, err := os.Stat(folder); err != nil || !st.IsDir() {
		t.Fatalf("Folder is not a directory: %v", err)
	}
	if again, err := Folder(); err != nil || again != folder {
		t.Fatalf("Folder not stable: %q, %v", again, err)
	}
	path, err := File("shared")
	if err != nil {
		t.Fatalf("File: %v", err)
	}
	if path != folder+string(os.PathSeparator)+"shared.sock" {
		t.Fatalf("File path = %q", path)
	}
	for _, id := range []string{"", "../other", "a/b", `a\b`, "..", ".", "a b", "a.b", "bad\n", strings.Repeat("a", maxIDLen+1)} {
		if _, err := File(id); !errors.Is(err, ErrInvalidID) {
			t.Errorf("File(%q) error = %v, want ErrInvalidID", id, err)
		}
	}
	for _, id := range []string{"abc", "A0_-9", strings.Repeat("a", maxIDLen)} {
		if _, err := File(id); err != nil {
			t.Errorf("File(%q): %v", id, err)
		}
	}
	if _, err := Bind("../bad"); !errors.Is(err, ErrInvalidID) {
		t.Errorf("Bind invalid id error = %v", err)
	}
	if _, err := Claim("../bad"); !errors.Is(err, ErrInvalidID) {
		t.Errorf("Claim invalid id error = %v", err)
	}
}

func TestClaimProbeRunningConnectSend(t *testing.T) {
	setupHome(t)
	l, err := Claim("sess")
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	defer l.Close()
	path, _ := File("sess")
	if l.Addr() != path {
		t.Fatalf("Addr = %q, want %q", l.Addr(), path)
	}
	startServer(t, l, func(msg Message, reply func(Message) error) {
		switch msg["command"] {
		case "echo hi":
			_ = reply(Message{"output": "hi <&> \u00e9\n", "code": 7})
		default:
			_ = reply(Message{"output": "", "code": 2})
		}
	})
	if !Probe("sess") {
		t.Fatal("Probe(live) = false")
	}
	if got := Running(); len(got) != 1 || got[0] != "sess" {
		t.Fatalf("Running = %v", got)
	}
	if _, err := Claim("sess"); err == nil || !strings.Contains(err.Error(), "open in another session") {
		t.Fatalf("second Claim error = %v", err)
	}
	if _, err := Bind("sess"); err == nil {
		t.Fatal("Bind over a live endpoint succeeded")
	}

	conn, err := Connect("sess")
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if err := WriteMessage(conn, Message{"command": "echo hi"}); err != nil {
		t.Fatalf("WriteMessage: %v", err)
	}
	reply, err := ReadMessage(bufio.NewReader(conn))
	if err != nil {
		t.Fatalf("ReadMessage: %v", err)
	}
	if reply["output"] != "hi <&> \u00e9\n" {
		t.Fatalf("reply output = %q", reply["output"])
	}
	if code, _ := jsonv.AsInt(reply["code"]); code != 7 {
		t.Fatalf("reply code = %v", reply["code"])
	}
	_ = conn.Close()

	out, code, err := Send("sess", "echo hi")
	if err != nil || out != "hi <&> \u00e9\n" || code != 7 {
		t.Fatalf("Send = (%q, %d, %v)", out, code, err)
	}
	out, code, err = Send("sess", "other")
	if err != nil || out != "" || code != 2 {
		t.Fatalf("Send(other) = (%q, %d, %v)", out, code, err)
	}

	l2, err := Claim("alpha")
	if err != nil {
		t.Fatalf("Claim alpha: %v", err)
	}
	defer l2.Close()
	startServer(t, l2, func(msg Message, reply func(Message) error) {
		_ = reply(Message{"output": "a", "code": 0})
	})
	if got := Running(); len(got) != 2 || got[0] != "alpha" || got[1] != "sess" {
		t.Fatalf("Running = %v", got)
	}
	if got := Sessions(); len(got) != 2 || got[0] != "alpha" || got[1] != "sess" {
		t.Fatalf("Sessions = %v", got)
	}

	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if Probe("sess") {
		t.Fatal("Probe(closed) = true")
	}
	if _, err := Connect("sess"); err == nil {
		t.Fatal("Connect(closed) succeeded")
	}
	out, code, err = Send("sess", "x")
	if err == nil {
		t.Fatalf("Send(closed) = (%q, %d, %v), want error", out, code, err)
	}
}

func TestSendMissingSessionIsError(t *testing.T) {
	setupHome(t)
	if _, err := Connect("missing"); err == nil {
		t.Fatal("Connect(missing) succeeded")
	}
	if _, _, err := Send("missing", "echo hi"); err == nil {
		t.Fatal("Send(missing) succeeded")
	}
}

func TestSendWithoutReplyIsSuccess(t *testing.T) {
	setupHome(t)
	l, err := Claim("quiet")
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	defer l.Close()
	done := make(chan error, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			done <- err
			return
		}
		br := bufio.NewReader(conn)
		msg, err := ReadMessage(br)
		if err != nil {
			_ = conn.Close()
			done <- err
			return
		}
		if msg["command"] != "do it" {
			_ = conn.Close()
			done <- errors.New("wrong command")
			return
		}
		_ = conn.Close()
		done <- nil
	}()
	out, code, err := Send("quiet", "do it")
	if err != nil || out != "" || code != 0 {
		t.Fatalf("Send = (%q, %d, %v)", out, code, err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("server: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not finish")
	}
}

func TestClaimStaleAndReclaim(t *testing.T) {
	setupHome(t)
	path := makeStale(t, "stale")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stale endpoint missing: %v", err)
	}
	if Probe("stale") {
		t.Fatal("Probe(stale) = true")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale endpoint not removed: %v", err)
	}
	l, err := Claim("stale")
	if err != nil {
		t.Fatalf("Claim after stale: %v", err)
	}
	if !Probe("stale") {
		t.Fatal("Probe(claimed) = false")
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if Probe("stale") {
		t.Fatal("Probe(after close) = true")
	}
	l2, err := Claim("stale")
	if err != nil {
		t.Fatalf("reclaim: %v", err)
	}
	_ = l2.Close()
}

func TestProtocolReadWrite(t *testing.T) {
	var buf bytes.Buffer
	msg := Message{"command": "echo <&> \u00e9", "n": 42, "nested": map[string]any{"ok": true}}
	if err := WriteMessage(&buf, msg); err != nil {
		t.Fatalf("WriteMessage: %v", err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("<&>")) {
		t.Fatalf("HTML escaped: %q", buf.String())
	}
	if !bytes.HasSuffix(buf.Bytes(), []byte("\n")) {
		t.Fatal("missing newline")
	}
	got, err := ReadMessage(bufio.NewReader(&buf))
	if err != nil {
		t.Fatalf("ReadMessage: %v", err)
	}
	if got["command"] != "echo <&> \u00e9" {
		t.Fatalf("command = %q", got["command"])
	}
	if n, ok := jsonv.AsInt(got["n"]); !ok || n != 42 {
		t.Fatalf("n = %v", got["n"])
	}
	nested, _ := got["nested"].(map[string]any)
	if nested["ok"] != true {
		t.Fatalf("nested = %v", got["nested"])
	}

	buf.Reset()
	if err := WriteMessage(&buf, nil); err != nil {
		t.Fatalf("WriteMessage(nil): %v", err)
	}
	if buf.String() != "{}\n" {
		t.Fatalf("nil message = %q", buf.String())
	}

	for _, bad := range []string{"\n", "{bad}\n", "[1,2]\n", "true\n", "{}{}\n", "{\"a\":1} trailing\n"} {
		if _, err := ReadMessage(bufio.NewReader(strings.NewReader(bad))); !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("ReadMessage(%q) error = %v, want ErrInvalidMessage", bad, err)
		}
	}
	if _, err := ReadMessage(bufio.NewReader(strings.NewReader(""))); !errors.Is(err, io.EOF) {
		t.Fatalf("empty ReadMessage error = %v, want EOF", err)
	}

	// A final line without a newline is still a message.
	r := bufio.NewReader(strings.NewReader(`{"a":1}`))
	if got, err := ReadMessage(r); err != nil || got["a"] == nil {
		t.Fatalf("unterminated line: %v, %v", got, err)
	}
	if _, err := ReadMessage(r); !errors.Is(err, io.EOF) {
		t.Fatalf("second ReadMessage error = %v, want EOF", err)
	}

	// Over Limit on read.
	big := strings.NewReader(strings.Repeat("a", Limit+1) + "\n")
	if _, err := ReadMessage(bufio.NewReaderSize(big, 64*1024)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized line error = %v, want ErrTooLarge", err)
	}
	// Over Limit on write.
	if err := WriteMessage(io.Discard, Message{"x": strings.Repeat("x", Limit)}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized WriteMessage error = %v, want ErrTooLarge", err)
	}
	// Exactly at the limit is accepted: valid JSON object of Limit bytes.
	prefix := `{"x":"`
	suffix := `"}`
	exact := prefix + strings.Repeat("x", Limit-len(prefix)-len(suffix)) + suffix
	if len(exact) != Limit {
		t.Fatalf("exact length = %d", len(exact))
	}
	if _, err := ReadMessage(bufio.NewReaderSize(strings.NewReader(exact+"\n"), 64*1024)); err != nil {
		t.Fatalf("Limit-sized line rejected: %v", err)
	}
}

func TestNewReplyConcurrent(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	reply := NewReply(c1)
	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- reply(Message{"i": i, "output": strings.Repeat("x", 500)})
		}(i)
	}
	seen := map[int]bool{}
	br := bufio.NewReader(c2)
	for i := 0; i < n; i++ {
		msg, err := ReadMessage(br)
		if err != nil {
			t.Fatalf("ReadMessage %d: %v", i, err)
		}
		idx, _ := jsonv.AsInt(msg["i"])
		if seen[int(idx)] {
			t.Fatalf("duplicate reply %d", idx)
		}
		seen[int(idx)] = true
		if msg["output"] != strings.Repeat("x", 500) {
			t.Fatalf("short/corrupt reply %d", idx)
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("reply: %v", err)
		}
	}
	if len(seen) != n {
		t.Fatalf("got %d replies", len(seen))
	}
}

func TestServeConnConcurrentAndEOFWait(t *testing.T) {
	c1, c2 := net.Pipe()
	release := make(chan struct{})
	started := make(chan struct{}, 5)
	served := make(chan error, 1)
	go func() {
		err := ServeConn(c1, func(msg Message, reply func(Message) error) {
			started <- struct{}{}
			<-release
			_ = reply(Message{"output": msg["command"], "code": 0})
		})
		_ = c1.Close()
		served <- err
	}()

	const n = 5
	commands := []string{"one", "two", "three", "four", "five"}
	for _, cmd := range commands {
		if err := WriteMessage(c2, Message{"command": cmd}); err != nil {
			t.Fatalf("WriteMessage: %v", err)
		}
	}
	deadline := time.After(5 * time.Second)
	for i := 0; i < n; i++ {
		select {
		case <-started:
		case <-deadline:
			t.Fatal("handlers did not start concurrently")
		}
	}
	close(release)
	br := bufio.NewReader(c2)
	got := map[string]bool{}
	for i := 0; i < n; i++ {
		msg, err := ReadMessage(br)
		if err != nil {
			t.Fatalf("ReadMessage: %v", err)
		}
		out, _ := msg["output"].(string)
		got[out] = true
	}
	for _, cmd := range commands {
		if !got[cmd] {
			t.Fatalf("missing reply for %q", cmd)
		}
	}
	_ = c2.Close()
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("ServeConn: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ServeConn did not finish")
	}
}

func TestRejectSymlinkAndOwnershipFolder(t *testing.T) {
	setupHome(t)
	folder, err := Folder()
	if err != nil {
		t.Fatalf("Folder: %v", err)
	}
	if err := RejectSymlinkAndOwnership(folder); err != nil {
		t.Fatalf("RejectSymlinkAndOwnership(folder): %v", err)
	}
	if err := RejectSymlinkAndOwnership(folder + ".missing"); err == nil {
		t.Fatal("RejectSymlinkAndOwnership accepted a missing path")
	}
}

func TestSecondClaimRace(t *testing.T) {
	setupHome(t)
	const n = 8
	var wg sync.WaitGroup
	results := make(chan Listener, n)
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, err := Claim("same")
			if err != nil {
				errs <- err
				return
			}
			results <- l
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	var won []Listener
	for l := range results {
		won = append(won, l)
	}
	if len(won) != 1 {
		t.Fatalf("%d claims succeeded, want 1", len(won))
	}
	for err := range errs {
		if !strings.Contains(err.Error(), "open in another session") {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	_ = won[0].Close()
}
