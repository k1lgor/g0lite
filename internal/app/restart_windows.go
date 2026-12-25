//go:build windows

package app

import (
	"os"

	"github.com/k1lgor/g0lite/internal/config"
)

func replaceProcess(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	argv := append([]string{exe}, args...)
	env := os.Environ()
	if started := config.Started(); len(started) > 0 {
		env = env[:0]
		for k, v := range started {
			env = append(env, k+"="+v)
		}
	}
	proc, err := os.StartProcess(exe, argv, &os.ProcAttr{
		Files: []*os.File{os.Stdin, os.Stdout, os.Stderr},
		Env:   env,
	})
	if err != nil {
		return err
	}
	// The old process must get out of the way at once: its input reader is
	// still blocked on the console and would steal keys from the new process.
	// Waiting here for the child used to leave two processes reading stdin.
	_ = proc.Release()
	os.Exit(0)
	return nil
}
