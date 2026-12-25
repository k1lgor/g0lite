package chat

import (
	"errors"
	"os"
	"strings"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/jsonv"
)

// LaunchOptions are the leading launch options of a process and the command
// arguments that follow them.
type LaunchOptions struct {
	// Session is the --session=<id> value; HasSession says whether the option
	// was given (an empty --session= means run here in spite of the env).
	Session    string
	HasSession bool
	// Isolated is --isolated.
	Isolated bool
	// Config holds the --config=<JSON object> overrides, merged when repeated.
	Config map[string]any
	// Args are the remaining arguments: the command and its arguments.
	Args []string
	// Target is the effective running session to send the command to: the
	// explicit --session= when given, otherwise $G0LITE_SESSION, unless launch
	// options bypass it.
	Target string
}

// ParseLaunch consumes leading launch options (--session=<id>, --isolated,
// --config=<JSON object>) and returns the remaining command arguments.
//
// Before plugin discovery it applies the chat launch selection, mirroring
// session.launch + chat.launch:
//   - `resume <id>` (or /resume, --resume) with an alphanumeric id selects that
//     chat's config.local layer when the chat is isolated or has config.json;
//   - --isolated without a resume id reserves a fresh chat id and selects its
//     folder as config.local (Open opens and saves it);
//   - --config overrides are merged into the in-memory config layer
//     (persist=false), and kept to be persisted by the isolated chat.
//
// An explicit non-empty --session= combined with --isolated or --config is an
// error, and so are a bare --config and --isolated=... .
func ParseLaunch(argv []string) ([]string, error) {
	opts := LaunchOptions{}
	var command []string
	for _, arg := range argv {
		switch {
		case strings.HasPrefix(arg, "--session="):
			opts.Session = strings.TrimPrefix(arg, "--session=")
			opts.HasSession = true
		case len(command) == 0 && arg == "--isolated":
			opts.Isolated = true
		case len(command) == 0 && strings.HasPrefix(arg, "--config="):
			text := strings.TrimPrefix(arg, "--config=")
			obj, err := config.Parse(text, "--config")
			if err != nil {
				return nil, err
			}
			if opts.Config == nil {
				opts.Config = map[string]any{}
			}
			config.Merge(opts.Config, obj)
		case len(command) == 0 && (arg == "--config" || strings.HasPrefix(arg, "--isolated=")):
			return nil, errors.New("Use --isolated or --config='{...}'")
		default:
			command = append(command, arg)
		}
	}
	if (opts.Isolated || opts.Config != nil) && opts.HasSession && opts.Session != "" {
		return nil, errors.New("Launch options cannot change a running session")
	}
	var target string
	if opts.Isolated || opts.Config != nil {
		target = "" // launch options bypass an inherited G0LITE_SESSION
	} else if opts.HasSession {
		target = opts.Session
	} else {
		target = os.Getenv("G0LITE_SESSION")
	}
	opts.Target = target
	opts.Args = append([]string(nil), command...)

	mu.Lock()
	launchIsolated = opts.Isolated
	overrides = nil
	pendingNewID = ""
	launchResumeID = ""
	launchResumeWord = false
	launchFirst = ""
	parsedLaunch = cloneLaunch(opts)
	mu.Unlock()

	if target == "" || len(command) == 0 {
		if err := applyLaunch(opts); err != nil {
			return nil, err
		}
	}
	return append([]string(nil), command...), nil
}

func applyLaunch(opts LaunchOptions) error {
	config.SetLocal("")
	cmdText := strings.TrimSpace(strings.Join(opts.Args, " "))
	word, rest, _ := strings.Cut(cmdText, " ")
	word = strings.TrimLeft(word, "/-")
	resumeWord := word == "resume"
	var local, pending, resumeID, first string
	if resumeWord {
		trimmed := strings.TrimSpace(rest)
		id, cmd, _ := strings.Cut(trimmed, " ")
		if isAlnum(id) {
			local = layerFor(id, opts.Isolated)
			resumeID = id
			first = cmd
		}
	} else if opts.Isolated {
		id := Identifier()
		local = layerFor(id, true)
		pending = id
	}
	mu.Lock()
	if local != "" {
		overrides = cloneMap(opts.Config)
		if overrides == nil {
			overrides = map[string]any{}
		}
	} else {
		overrides = nil
	}
	pendingNewID = pending
	launchResumeID = resumeID
	launchResumeWord = resumeWord
	launchFirst = first
	mu.Unlock()
	if local != "" {
		config.SetLocal(local)
	}
	if len(opts.Config) > 0 || local != "" {
		vals := opts.Config
		if vals == nil {
			vals = map[string]any{}
		}
		if err := config.Save(vals, false); err != nil {
			return err
		}
	}
	return nil
}

// ParsedLaunch returns a copy of the options parsed by ParseLaunch.
func ParsedLaunch() LaunchOptions {
	mu.Lock()
	defer mu.Unlock()
	return cloneLaunch(parsedLaunch)
}

// LaunchSession returns the --session=<id> given on the command line, if any.
func LaunchSession() (id string, named bool) {
	mu.Lock()
	defer mu.Unlock()
	return parsedLaunch.Session, parsedLaunch.HasSession
}

func cloneLaunch(o LaunchOptions) LaunchOptions {
	out := LaunchOptions{
		Session:    o.Session,
		HasSession: o.HasSession,
		Isolated:   o.Isolated,
		Target:     o.Target,
	}
	if o.Config != nil {
		out.Config = jsonv.DeepCopy(o.Config)
		if out.Config == nil {
			out.Config = map[string]any{}
		}
	}
	if o.Args != nil {
		out.Args = append([]string(nil), o.Args...)
	}
	return out
}

// RestartArgs applies the reload rule before replacing the process: when
// resume is true and the chat is on disk, it prepends `resume <id>` to args
// (and --isolated when this launch was isolated). The extensions.chat.restart
// hook surrounds the rule (Args: [args []string, resume bool], Result: []string).
func RestartArgs(args []string, resume bool) []string {
	base := append([]string(nil), args...)
	res, err := hook.Do("extensions.chat.restart", []any{base, resume}, func(c *hook.Call) error {
		c.SetResult(stay(base, resume))
		return nil
	})
	if err == nil {
		if out, ok := res.([]string); ok {
			return out
		}
	}
	return stay(base, resume)
}

func stay(args []string, resume bool) []string {
	mu.Lock()
	saved := current != nil && current.saved
	id := ""
	if current != nil {
		id = current.ID
	}
	isolated := launchIsolated
	mu.Unlock()
	if !saved || !resume {
		return append([]string(nil), args...)
	}
	out := make([]string, 0, len(args)+3)
	if isolated {
		out = append(out, "--isolated")
	}
	out = append(out, "resume", id)
	out = append(out, args...)
	return out
}
