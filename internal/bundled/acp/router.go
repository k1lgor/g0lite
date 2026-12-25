package acp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"

	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/jsonv"
	"github.com/k1lgor/g0lite/internal/sessionipc"
	"github.com/k1lgor/g0lite/internal/ui"
	"github.com/k1lgor/g0lite/internal/version"
)

// initialize says what this agent can do.
func initialize(params map[string]any) map[string]any {
	return map[string]any{
		"protocolVersion": VERSION,
		"agentCapabilities": map[string]any{
			"loadSession":         false,
			"sessionCapabilities": map[string]any{"resume": map[string]any{}},
		},
		"agentInfo": map[string]any{
			"name":    "g0lite",
			"title":   "g0lite",
			"version": version.Version,
		},
		"authMethods": []any{},
	}
}

// emitter serializes protocol lines written to the router's real stdout.
type emitter func([]byte)

func newEmitter(w io.Writer) emitter {
	var mu sync.Mutex
	return func(line []byte) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = w.Write(line)
	}
}

type worker struct {
	id        string
	cmd       *exec.Cmd
	conn      sessionipc.Conn
	stdin     io.WriteCloser
	relayDone chan struct{}
	writeMu   sync.Mutex
}

func (w *worker) send(message sessionipc.Message) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	return sessionipc.WriteMessage(w.conn, message)
}

var (
	workersMu  sync.Mutex
	workersMap = map[string]*worker{}
)

func hasWorker(id string) bool {
	workersMu.Lock()
	defer workersMu.Unlock()
	return workersMap[id] != nil
}

// workerEnv is the environment before .env files joined, without the
// G0LITE_SESSION of the router.
func workerEnv() []string {
	started := config.Started()
	if len(started) > 0 {
		env := make([]string, 0, len(started))
		for name, value := range started {
			if name == "G0LITE_SESSION" {
				continue
			}
			env = append(env, name+"="+value)
		}
		return env
	}
	env := make([]string, 0, len(os.Environ()))
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name == "G0LITE_SESSION" {
			continue
		}
		env = append(env, entry)
	}
	return env
}

// getWorker returns the connection to the worker of a session, starting it
// when the session is new or resumed.
func getWorker(id, cwd string, out emitter) (*worker, error) {
	workersMu.Lock()
	if existing := workersMap[id]; existing != nil {
		workersMu.Unlock()
		return existing, nil
	}
	workersMu.Unlock()

	if id != "" && !isAlnum(id) {
		return nil, errors.New("Invalid session id")
	}
	exe, err := os.Executable()
	if err != nil || exe == "" {
		exe = os.Args[0]
	}
	args := []string{"--isolated"}
	if id != "" {
		args = append(args, "resume", id)
	}
	args = append(args, "acp", "worker")
	cmd := exec.Command(exe, args...)
	if cwd != "" {
		cmd.Dir = cwd
	}
	cmd.Env = workerEnv()
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, err
	}

	reader := bufio.NewReader(stdout)
	line, _ := reader.ReadString('\n')
	sessionID := strings.TrimSpace(line)
	if sessionID == "" {
		_ = stdin.Close()
		_ = cmd.Wait()
		return nil, errors.New("The session could not be started")
	}
	conn, err := sessionipc.Connect(sessionID)
	if err != nil {
		_ = stdin.Close()
		_ = cmd.Wait()
		return nil, err
	}
	w := &worker{
		id:        sessionID,
		cmd:       cmd,
		conn:      conn,
		stdin:     stdin,
		relayDone: make(chan struct{}),
	}
	workersMu.Lock()
	if existing := workersMap[sessionID]; existing != nil {
		workersMu.Unlock()
		_ = conn.Close()
		_ = stdin.Close()
		_ = cmd.Wait()
		return existing, nil
	}
	workersMap[sessionID] = w
	workersMu.Unlock()
	go w.relay(out)
	return w, nil
}

// relay passes what the worker sends back on its session connection to the
// client, then closes and forgets the worker.
func (w *worker) relay(out emitter) {
	defer close(w.relayDone)
	reader := bufio.NewReader(w.conn)
	for {
		message, err := sessionipc.ReadMessage(reader)
		if err != nil {
			break
		}
		data, err := jsonv.Marshal(message)
		if err != nil {
			continue
		}
		data = append(data, '\n')
		out(data)
	}
	_ = w.conn.Close()
	_ = w.stdin.Close()
	_ = w.cmd.Wait()
	workersMu.Lock()
	if workersMap[w.id] == w {
		delete(workersMap, w.id)
	}
	workersMu.Unlock()
}

// route answers one message of the client here, or passes it on to the worker
// of its session.
func route(ctx context.Context, message sessionipc.Message, out emitter) {
	method, _ := message["method"].(string)
	params, _ := message["params"].(map[string]any)
	if params == nil {
		params = map[string]any{}
	}
	sendError := func(err error) {
		if _, has := message["id"]; !has {
			return
		}
		out([]byte(chat.Line(map[string]any{
			"jsonrpc": "2.0",
			"id":      message["id"],
			"error": map[string]any{
				"code":    -32603,
				"message": err.Error(),
			},
		})))
	}
	if method == "initialize" {
		if _, has := message["id"]; !has {
			return
		}
		out([]byte(chat.Line(map[string]any{
			"jsonrpc": "2.0",
			"id":      message["id"],
			"result":  initialize(params),
		})))
		return
	}
	if method != "session/new" && method != "session/resume" {
		sid, ok := params["sessionId"].(string)
		if !ok || !hasWorker(sid) {
			sendError(fmt.Errorf("No session for %s", method))
			return
		}
	}
	sid, _ := params["sessionId"].(string)
	cwd, _ := params["cwd"].(string)
	w, err := getWorker(sid, cwd, out)
	if err != nil {
		sendError(err)
		return
	}
	if err := w.send(sessionipc.Message{"type": "acp", "message": message}); err != nil {
		sendError(err)
	}
}

// serve is the router: reads the client's lines from stdin, routes them, and on
// EOF closes the workers' input and waits for them.
func serve(ctx context.Context) error {
	proto := os.Stdout
	os.Stdout = os.Stderr
	ui.Terminal = os.Stderr
	defer func() { os.Stdout = proto }()

	out := newEmitter(proto)
	reader := bufio.NewReaderSize(os.Stdin, 64*1024)
	var wg sync.WaitGroup
	var readErr error
	for {
		message, err := sessionipc.ReadMessage(reader)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				readErr = err
			}
			break
		}
		wg.Add(1)
		go func(m sessionipc.Message) {
			defer wg.Done()
			route(ctx, m, out)
		}(message)
	}
	wg.Wait()

	workersMu.Lock()
	running := make([]*worker, 0, len(workersMap))
	for _, w := range workersMap {
		running = append(running, w)
	}
	workersMu.Unlock()
	for _, w := range running {
		_ = w.stdin.Close()
	}
	for _, w := range running {
		<-w.relayDone
	}
	return readErr
}
