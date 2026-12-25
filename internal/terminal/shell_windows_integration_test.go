//go:build windows && integration

package terminal

import (
	"os/exec"
	"regexp"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func processAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == 259 // STILL_ACTIVE
}

// TestShellCloseKillsDetachedDescendant guards the kill-on-close job: a
// PowerShell child started from the shell (Start-Process) must not outlive
// CloseAll.
func TestShellCloseKillsDetachedDescendant(t *testing.T) {
	requireShell(t)
	if _, err := exec.LookPath("powershell.exe"); err != nil {
		t.Skipf("powershell.exe not found: %v", err)
	}
	CloseAll()
	t.Cleanup(CloseAll)

	res := mustTerm(t, map[string]any{
		"command": "Start-Process powershell.exe -ArgumentList '-NoProfile','-Command','Start-Sleep 60' -WindowStyle Hidden -PassThru | Select-Object -ExpandProperty Id",
	})
	m := regexp.MustCompile(`\d+`).FindString(res.Text)
	if m == "" {
		t.Fatalf("no child pid in result %q", res.Text)
	}
	pid, err := strconv.Atoi(m)
	if err != nil || pid <= 0 {
		t.Fatalf("bad child pid %q", m)
	}
	if !processAlive(pid) {
		t.Fatalf("child %d is not alive before CloseAll", pid)
	}

	CloseAll()
	deadline := time.Now().Add(5 * time.Second)
	for processAlive(pid) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if processAlive(pid) {
		_ = exec.Command("taskkill", "/F", "/PID", strconv.Itoa(pid)).Run()
		t.Fatalf("detached PowerShell %d survived CloseAll", pid)
	}
}
