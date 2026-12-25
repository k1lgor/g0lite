//go:build !windows

package app

import (
	"os"
	"strings"
	"syscall"

	"github.com/k1lgor/g0lite/internal/config"
)

func replaceProcess(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	argv := append([]string{exe}, args...)
	var env []string
	if started := config.Started(); len(started) > 0 {
		for k, v := range started {
			env = append(env, k+"="+v)
		}
	} else {
		env = os.Environ()
	}
	return syscall.Exec(exe, argv, env)
}

var _ = strings.Join
