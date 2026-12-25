// Package command owns the one command set shared by /name in a session and
// `g0lite name args` in a shell.
package command

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/k1lgor/g0lite/internal/hook"
)

// Command is one command. Run receives the argument string and returns an exit code.
type Command struct {
	Name        string
	Description string
	Run         func(args string) (int, error)
	Aliases     []string
	Options     map[string]string
	Extras      map[string]any
}

var (
	mu   sync.RWMutex
	cmds = map[string]Command{}
)

// Register adds or replaces a command by name.
func Register(c Command) {
	mu.Lock()
	defer mu.Unlock()
	if c.Options == nil {
		c.Options = map[string]string{}
	}
	if c.Extras == nil {
		c.Extras = map[string]any{}
	}
	cmds[c.Name] = c
}

// Reset removes all registered commands (for tests).
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	cmds = map[string]Command{}
}

func baseCommands() map[string]Command {
	mu.RLock()
	defer mu.RUnlock()
	out := make(map[string]Command, len(cmds))
	for k, v := range cmds {
		out[k] = v
	}
	return out
}

// List returns all commands by name, extended through core.commands.list_commands.
func List() (map[string]Command, error) {
	res, err := hook.Do("core.commands.list_commands", nil, func(c *hook.Call) error {
		c.SetResult(baseCommands())
		return nil
	})
	if err != nil {
		return nil, err
	}
	if m, ok := res.(map[string]Command); ok {
		out := make(map[string]Command, len(m))
		for k, v := range m {
			out[k] = v
		}
		return out, nil
	}
	return baseCommands(), nil
}

// Names returns command names sorted alphabetically.
func Names() []string {
	m, _ := List()
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// Find returns the command with this name or alias.
func Find(name string) (*Command, bool) {
	m, _ := List()
	if c, ok := m[name]; ok {
		return &c, true
	}
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		c := m[k]
		for _, a := range c.Aliases {
			if a == name {
				return &c, true
			}
		}
	}
	return nil, false
}

// Run executes a command line such as "help" or "/init".
func Run(line string) (int, error) {
	res, err := hook.Do("core.commands.run", []any{line}, func(c *hook.Call) error {
		s := strings.TrimSpace(line)
		name, args, _ := strings.Cut(s, " ")
		key := strings.TrimLeft(name, "/-")
		cmd, ok := Find(key)
		if !ok {
			return fmt.Errorf("Unknown command: %s", name)
		}
		code, err := cmd.Run(strings.TrimSpace(args))
		if err != nil {
			return err
		}
		c.SetResult(code)
		return nil
	})
	if err != nil {
		return 1, err
	}
	if code, ok := res.(int); ok {
		return code, nil
	}
	return 0, nil
}

// Register adds a command by extending the registry (convenience for extension code).
func Extend(name, description string, aliases []string, options map[string]string, fn func(args string) (int, error)) {
	Register(Command{Name: name, Description: description, Aliases: aliases, Options: options, Run: fn})
}
