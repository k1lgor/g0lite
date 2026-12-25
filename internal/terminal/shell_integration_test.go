//go:build integration

package terminal

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/k1lgor/g0lite/internal/tool"
)

func requireShell(t *testing.T) {
	t.Helper()
	name := "bash"
	if runtime.GOOS == "windows" {
		name = "powershell.exe"
	}
	if _, err := exec.LookPath(name); err != nil {
		t.Skipf("%s not found: %v", name, err)
	}
}

func termRun(t *testing.T, args map[string]any) (tool.Result, error) {
	t.Helper()
	def, ok := tool.List()["terminal"]
	if !ok || def.Run == nil {
		t.Fatal("terminal tool not registered")
	}
	return def.Run(context.Background(), args)
}

func mustTerm(t *testing.T, args map[string]any) tool.Result {
	t.Helper()
	res, err := termRun(t, args)
	if err != nil {
		t.Fatalf("terminal(%v) error: %v", args, err)
	}
	return res
}

func TestShellIntegration(t *testing.T) {
	requireShell(t)
	t.Cleanup(CloseAll)
	CloseAll()
	t.Cleanup(func() {
		if t.Failed() {
			for _, line := range Listing(false) {
				t.Logf("listing: %s", line)
			}
		}
	})

	res := mustTerm(t, map[string]any{"command": "echo hello"})
	t.Logf("echo result: %q ok=%v", res.Text, res.OK)
	if strings.TrimSpace(res.Text) != "hello" {
		t.Fatalf("echo = %q, want hello", res.Text)
	}
	if res.OK == nil || !*res.OK {
		t.Fatalf("echo ok = %v, want true", res.OK)
	}

	if runtime.GOOS == "windows" {
		res = mustTerm(t, map[string]any{"command": "$x = 41; Write-Output $x"})
		if strings.TrimSpace(res.Text) != "41" {
			t.Fatalf("set x = %q", res.Text)
		}
		res = mustTerm(t, map[string]any{"command": "Write-Output ($x + 1)"})
		if strings.TrimSpace(res.Text) != "42" {
			t.Fatalf("state = %q", res.Text)
		}
		res = mustTerm(t, map[string]any{"command": "cmd /c exit 1"})
	} else {
		res = mustTerm(t, map[string]any{"command": "x=41; echo $x"})
		if strings.TrimSpace(res.Text) != "41" {
			t.Fatalf("set x = %q", res.Text)
		}
		res = mustTerm(t, map[string]any{"command": "echo $((x+1))"})
		if strings.TrimSpace(res.Text) != "42" {
			t.Fatalf("state = %q", res.Text)
		}
		res = mustTerm(t, map[string]any{"command": "false"})
	}
	t.Logf("failure result: %q ok=%v", res.Text, res.OK)
	if res.OK == nil || *res.OK {
		t.Fatalf("failure ok = %v, want false", res.OK)
	}
	if !strings.Contains(res.Text, "[exit code ") {
		t.Fatalf("failure text = %q, want exit code note", res.Text)
	}

	// Listing shows a running background command.
	sleepCmd := "sleep 5"
	if runtime.GOOS == "windows" {
		sleepCmd = "Start-Sleep -Seconds 5"
	}
	res = mustTerm(t, map[string]any{"command": sleepCmd, "background": true})
	t.Logf("background result: %q ok=%v", res.Text, res.OK)
	if res.Text != "[Running in the background. A message comes when it ends.]" || res.OK != nil {
		t.Fatalf("background = %q ok=%v", res.Text, res.OK)
	}
	lines := Listing(false)
	t.Logf("listing: %v", lines)
	if len(lines) < 2 || !strings.Contains(lines[1], "Y") {
		t.Fatalf("listing = %v, want background row", lines)
	}
	if !HasBackground() {
		t.Fatal("HasBackground false with running background command")
	}
	// A command while busy is refused.
	res = mustTerm(t, map[string]any{"command": "echo nope"})
	t.Logf("refused: %q ok=%v", res.Text, res.OK)
	if res.OK == nil || *res.OK || !strings.Contains(res.Text, "A command is still running") {
		t.Fatalf("refused = %q ok=%v", res.Text, res.OK)
	}
	// Reset ends it and starts a clean shell.
	res = mustTerm(t, map[string]any{"reset": true})
	t.Logf("reset: %q ok=%v", res.Text, res.OK)
	if res.Text != "[The session was reset.]" || res.OK == nil || !*res.OK {
		t.Fatalf("reset = %q ok=%v", res.Text, res.OK)
	}
	if len(Listing(false)) != 0 {
		t.Fatalf("listing after reset = %v", Listing(false))
	}
	if HasBackground() {
		t.Fatal("HasBackground true after reset")
	}

	// Nothing running.
	res = mustTerm(t, map[string]any{})
	if res.Text != "[Nothing is running in this session.]" || res.OK == nil || !*res.OK {
		t.Fatalf("empty call = %q ok=%v", res.Text, res.OK)
	}
}

func TestShellIntegrationInput(t *testing.T) {
	requireShell(t)
	t.Cleanup(CloseAll)
	CloseAll()
	cmd := `read -p "Name: " x; echo got:$x`
	if runtime.GOOS == "windows" {
		cmd = `$x = Read-Host 'Name'; Write-Output "got:$x"`
	}
	res, err := termRun(t, map[string]any{"command": cmd, "wait": 1})
	if err != nil {
		t.Fatalf("start input cmd: %v", err)
	}
	t.Logf("waiting result: %q ok=%v", res.Text, res.OK)
	if res.OK != nil {
		t.Fatalf("waiting ok = %v, want nil (still running)", *res.OK)
	}
	if !strings.Contains(res.Text, "Name") {
		t.Fatalf("waiting text = %q, want prompt output", res.Text)
	}
	res, err = termRun(t, map[string]any{"input": "bob", "wait": 5})
	if err != nil {
		t.Fatalf("input err: %v", err)
	}
	t.Logf("after input result: %q ok=%v", res.Text, res.OK)
	if strings.TrimSpace(res.Text) != "got:bob" {
		t.Fatalf("after input = %q, want got:bob", res.Text)
	}
	if res.OK == nil || !*res.OK {
		t.Fatalf("after input ok = %v, want true", res.OK)
	}
}

func TestShellIntegrationCancel(t *testing.T) {
	requireShell(t)
	t.Cleanup(CloseAll)
	CloseAll()
	// Establish the session and some state first.
	cmd := "X=7; echo $X"
	if runtime.GOOS == "windows" {
		cmd = `$X = 7; Write-Output $X`
	}
	res := mustTerm(t, map[string]any{"command": cmd})
	if strings.TrimSpace(res.Text) != "7" {
		t.Fatalf("setup = %q", res.Text)
	}
	long := "sleep 20"
	if runtime.GOOS == "windows" {
		long = "Start-Sleep -Seconds 20"
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(500 * time.Millisecond)
		cancel()
	}()
	def, _ := tool.List()["terminal"]
	var err error
	res, err = def.Run(ctx, map[string]any{"command": long})
	t.Logf("cancel result: %q err=%v", res.Text, err)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel err = %v, want context.Canceled", err)
	}
	if res.Text != "" {
		t.Fatalf("cancel text = %q, want empty", res.Text)
	}
	time.Sleep(700 * time.Millisecond)
	t.Logf("after cancel listing: %v", Listing(false))
	if runtime.GOOS == "windows" {
		// Under ConPTY, 0x03 is not always translated into CTRL_C_EVENT when
		// the host process has no console of its own (as in headless test
		// runs); reset recovers the session.
		res = mustTerm(t, map[string]any{"reset": true, "wait": 5})
		t.Logf("after cancel reset: %q ok=%v", res.Text, res.OK)
		if res.OK == nil || !*res.OK {
			t.Fatalf("reset after cancel ok = %v", res.OK)
		}
		return
	}
	// The session should still take commands with its state kept.
	res = mustTerm(t, map[string]any{"command": "echo $X", "wait": 5})
	t.Logf("after cancel: %q ok=%v", res.Text, res.OK)
	if strings.TrimSpace(res.Text) != "7" {
		t.Fatalf("after cancel = %q, want state kept (7)", res.Text)
	}
}

func TestShellIntegrationWaitAndMultiline(t *testing.T) {
	requireShell(t)
	t.Cleanup(CloseAll)
	CloseAll()
	res := mustTerm(t, map[string]any{"command": "echo \"one two\"\necho line2"})
	t.Logf("multiline: %q", res.Text)
	if strings.TrimSpace(res.Text) != "one two\nline2" {
		t.Fatalf("multiline = %q", res.Text)
	}
	cmd := "sleep 2; echo waited"
	if runtime.GOOS == "windows" {
		cmd = "Start-Sleep -Seconds 2; Write-Output waited"
	}
	res = mustTerm(t, map[string]any{"command": cmd, "background": true})
	if res.Text != "[Running in the background. A message comes when it ends.]" || res.OK != nil {
		t.Fatalf("background = %q ok=%v", res.Text, res.OK)
	}
	res = mustTerm(t, map[string]any{"wait": 6})
	t.Logf("wait result: %q ok=%v", res.Text, res.OK)
	if strings.TrimSpace(res.Text) != "waited" {
		t.Fatalf("wait = %q, want waited", res.Text)
	}
	if res.OK == nil || !*res.OK {
		t.Fatalf("wait ok = %v, want true", res.OK)
	}
	if HasBackground() {
		t.Fatal("background flag still set after wait handed over output")
	}
}

func TestShellIntegrationBackgroundEnded(t *testing.T) {
	requireShell(t)
	t.Cleanup(CloseAll)
	CloseAll()
	cmd := "sleep 2; echo bgdone"
	if runtime.GOOS == "windows" {
		cmd = "Start-Sleep -Seconds 2; Write-Output bgdone"
	}
	res := mustTerm(t, map[string]any{"command": cmd, "background": true})
	if res.Text != "[Running in the background. A message comes when it ends.]" || res.OK != nil {
		t.Fatalf("background = %q ok=%v", res.Text, res.OK)
	}
	deadline := time.Now().Add(10 * time.Second)
	var msgs []BackgroundMessage
	for time.Now().Before(deadline) {
		msgs = Ended()
		if len(msgs) > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(msgs) != 1 {
		t.Fatalf("Ended = %#v, want one message", msgs)
	}
	t.Logf("message: %q", msgs[0].Text)
	if msgs[0].Session != 0 || !strings.HasPrefix(msgs[0].Text, "[system] Background session 0 has finished\n") {
		t.Fatalf("message = %#v", msgs[0])
	}
	if !strings.Contains(msgs[0].Text, "bgdone") {
		t.Fatalf("message missing output: %q", msgs[0].Text)
	}
	if again := Ended(); len(again) != 0 {
		t.Fatalf("Ended twice = %#v", again)
	}
	if HasBackground() {
		t.Fatal("HasBackground still true after Ended")
	}
}
