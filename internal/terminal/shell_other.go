//go:build !windows && !linux && !darwin

package terminal

import (
	"fmt"
	"os"
	"strings"
)

const (
	scriptExt = ".sh"
	eol       = "\n"
)

func defaultSpawn(marker string) SpawnSpec {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	env["PS1"] = marker + "$?]"
	env["PS2"] = ""
	env["HISTFILE"] = "/dev/null"
	env["PAGER"] = "cat"
	env["GIT_PAGER"] = "cat"
	return SpawnSpec{
		Argv: []string{"bash", "--noprofile", "--norc", "--noediting"},
		Env:  env,
	}
}

func scriptBytes(command string) []byte {
	return []byte(command + "\n")
}

func dotSourceCommand(path string) string {
	return ". " + shlexQuote(path)
}

func echoExpectation(text string) string { return "" }

type platformShell struct{}

func startPlatformShell(spec SpawnSpec, marker string, isDefault bool, onData func([]byte)) (*platformShell, error) {
	return nil, fmt.Errorf("terminal: pseudo-terminal sessions are not supported on this platform")
}

func (p *platformShell) runScript(path string) error {
	return fmt.Errorf("write: bad file descriptor")
}

func (p *platformShell) write(data []byte) error {
	return fmt.Errorf("write: bad file descriptor")
}

func (p *platformShell) exited() (int, bool) { return 0, false }

func (p *platformShell) close() {}
