package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k1lgor/g0lite/internal/jsonv"
)

var (
	mu       sync.Mutex
	layers   map[string]map[string]any
	order    []string
	settings map[string]any
	local    string
	started  map[string]string
)

// ErrNotObject is returned when a JSON file does not hold an object.
var ErrNotObject = errors.New("expected a JSON object")

func jsonIndent(v any) ([]byte, error) { return jsonv.Indent(v) }

// Merge puts new values into base, recursing into maps both have.
func Merge(base, new map[string]any) map[string]any {
	for k, v := range new {
		if nv, ok := v.(map[string]any); ok {
			if bv, ok := base[k].(map[string]any); ok {
				Merge(bv, nv)
				continue
			}
		}
		base[k] = v
	}
	return base
}

func deepCopyMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return jsonv.DeepCopy(m)
}

// SetLocal selects the local config/secrets layer (for --isolated / resumed chat).
func SetLocal(path string) {
	mu.Lock()
	defer mu.Unlock()
	if path != "" {
		path = clean(path)
	}
	local = path
}

// Local returns the selected local layer, if any.
func Local() string {
	mu.Lock()
	defer mu.Unlock()
	return local
}

// Closest returns the config root settings are saved to.
func Closest() string {
	mu.Lock()
	defer mu.Unlock()
	return closestLocked()
}

// closestLocked is Closest with mu already held.
func closestLocked() string {
	if local != "" {
		return local
	}
	roots := Roots("", false)
	if len(roots) == 0 || roots[0] == Root {
		return Personal("")
	}
	first := roots[0]
	prefix := filepath.Join(Home, "config")
	if first == prefix || strings.HasPrefix(first, prefix+string(filepath.Separator)) {
		return first
	}
	return Personal(filepath.Dir(first))
}

// Variable parses one .env line into name and value; empty name for any other.
func Variable(line string) (string, string) {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "export ")
	name, value, found := strings.Cut(s, "=")
	if !found || strings.HasPrefix(name, "#") {
		return "", ""
	}
	name = strings.TrimSpace(name)
	value = strings.TrimSpace(value)
	value = strings.Trim(value, "\"'")
	return name, value
}

func readFileIfExists(file string) (map[string]any, error) {
	if !isFile(file) {
		return map[string]any{}, nil
	}
	return Read(file)
}

func ensureLayers() {
	if layers != nil {
		return
	}
	layers = map[string]map[string]any{}
	roots := Roots("", false)
	// Furthest first, closest wins when merged.
	for i := len(roots) - 1; i >= 0; i-- {
		file := filepath.Join(roots[i], "config.json")
		layer, err := readFileIfExists(file)
		if err != nil {
			// Store parse errors for Load to surface: keep as empty here; original raises at update.
			// Remember the error by a sentinel layer.
			layers[file] = map[string]any{"__error__": err.Error()}
		} else {
			layers[file] = layer
		}
		order = append(order, file)
	}
	if local != "" {
		file := filepath.Join(local, "config.json")
		if _, ok := layers[file]; !ok {
			layer, err := readFileIfExists(file)
			if err != nil {
				layers[file] = map[string]any{"__error__": err.Error()}
			} else {
				layers[file] = layer
			}
			order = append(order, file)
		}
	}
}

func rebuild() error {
	merged := map[string]any{}
	for _, file := range order {
		layer := layers[file]
		for _, v := range layer {
			if s, ok := v.(string); ok && strings.HasPrefix(s, "file:") {
				_ = s
			}
		}
		// Propagate parse errors recorded during ensureLayers.
		if msg, bad := layer["__error__"].(string); bad && len(layer) == 1 {
			return fmt.Errorf("%s", msg)
		}
		Merge(merged, deepCopyMap(layer))
	}
	settings = merged
	return nil
}

// Update reloads layers once, applies edit to the closest layer and re-merges.
// edit returns true when it changed something. With persist, the edit is also
// applied to the latest file on disk under the instance lock.
func update(edit func(layer map[string]any) bool, persist bool) error {
	mu.Lock()
	defer mu.Unlock()
	ensureLayers()
	file := filepath.Join(closestLocked(), "config.json")
	changed := false
	if edit != nil {
		layer, ok := layers[file]
		if !ok {
			l, err := readFileIfExists(file)
			if err != nil {
				return err
			}
			layer = l
			layers[file] = layer
			order = append(order, file)
		}
		changed = edit(layer)
	}
	if err := rebuild(); err != nil {
		return err
	}
	if edit == nil || !persist || !changed {
		return nil
	}
	return WithLock(func() error {
		current, err := readFileIfExists(file)
		if err != nil {
			return err
		}
		if !edit(current) {
			return nil
		}
		data, err := jsonIndent(current)
		if err != nil {
			return err
		}
		return Write(file, string(data))
	})
}

// Load returns this process's merged config as a deep copy.
func Load() (map[string]any, error) {
	mu.Lock()
	defer mu.Unlock()
	ensureLayers()
	if err := rebuild(); err != nil {
		return nil, err
	}
	return deepCopyMap(settings), nil
}

// Save merges values into this process and, by default, its writable config.json.
func Save(values map[string]any, persist bool) error {
	cp := jsonv.DeepCopy(values)
	return update(func(layer map[string]any) bool {
		Merge(layer, jsonv.DeepCopy(cp))
		return true
	}, persist)
}

// Forget removes keys from this process and saved config, revealing further roots.
func Forget(keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	remove := func(layer map[string]any) bool {
		cur := layer
		for _, k := range keys[:len(keys)-1] {
			next, ok := cur[k].(map[string]any)
			if !ok {
				return false
			}
			cur = next
		}
		last := keys[len(keys)-1]
		if _, ok := cur[last]; !ok {
			return false
		}
		delete(cur, last)
		return true
	}
	return update(remove, true)
}

// Variables returns the variables in one root's .env file.
func Variables(root string) (map[string]string, error) {
	file := filepath.Join(root, ".env")
	if !isFile(file) {
		return map[string]string{}, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	text := string(data)
	if strings.ContainsRune(text, 0) {
		return nil, fmt.Errorf("Invalid environment in %s", file)
	}
	out := map[string]string{}
	for _, line := range splitLines(text) {
		k, v := Variable(line)
		if k != "" {
			out[k] = v
		}
	}
	return out, nil
}

// splitLines mirrors Python str.splitlines for ordinary text.
func splitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// Env returns the variables in .env files of all config roots, closest winning.
func Env() (map[string]string, error) {
	found := map[string]string{}
	roots := Roots("", false)
	for i := len(roots) - 1; i >= 0; i-- {
		vars, err := Variables(roots[i])
		if err != nil {
			return nil, err
		}
		for k, v := range vars {
			found[k] = v
		}
	}
	mu.Lock()
	l := local
	mu.Unlock()
	if l != "" {
		vars, err := Variables(l)
		if err != nil {
			return nil, err
		}
		for k, v := range vars {
			found[k] = v
		}
	}
	return found, nil
}

// SetEnv sets a variable in this process and writes it to the local/global .env.
func SetEnv(name, value string) error {
	if err := os.Setenv(name, value); err != nil {
		return err
	}
	mu.Lock()
	base := local
	mu.Unlock()
	if base == "" {
		base = Personal("")
	}
	file := filepath.Join(base, ".env")
	return WithLock(func() error {
		var kept []string
		if isFile(file) {
			_ = os.Chmod(file, 0o600)
			if data, err := os.ReadFile(file); err == nil {
				for _, line := range splitLines(string(data)) {
					if k, _ := Variable(line); k != name {
						kept = append(kept, line)
					}
				}
			}
		}
		kept = append(kept, name+"="+value)
		return Write(file, strings.Join(kept, "\n")+"\n")
	})
}

var promptFoldersFn func() []string
var pluginFoldersFn func(name string) []string

// SetPromptFolders registers the function that returns loaded plugin prompt folders.
func SetPromptFolders(fn func() []string) { promptFoldersFn = fn }

// SetPluginFolders registers the function that returns loaded plugin folders of a kind.
func SetPluginFolders(fn func(name string) []string) { pluginFoldersFn = fn }

// PluginFolders returns loaded plugin folders of the given kind (skills, prompts, ...).
func PluginFolders(name string) []string {
	if pluginFoldersFn == nil {
		return nil
	}
	return pluginFoldersFn(name)
}

// Prompt returns the text of prompts/<name>.md from the closest config root or plugin.
func Prompt(name string) (string, error) {
	var folders []string
	for _, root := range Roots("", false) {
		folders = append(folders, filepath.Join(root, "prompts"))
	}
	if promptFoldersFn != nil {
		folders = append(folders, promptFoldersFn()...)
	}
	for _, folder := range folders {
		file := filepath.Join(folder, name+".md")
		if isFile(file) {
			data, err := os.ReadFile(file)
			if err != nil {
				return "", err
			}
			return strings.TrimSpace(string(data)), nil
		}
	}
	return "", fmt.Errorf("prompt not found: %s", name)
}

// Resolve turns a $NAME config value into its environment value.
func Resolve(value string) string {
	if strings.HasPrefix(value, "$") {
		return os.Getenv(value[1:])
	}
	return value
}

// Read reads a settings file, empty if absent.
func Read(file string) (map[string]any, error) {
	if !isFile(file) {
		return map[string]any{}, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return jsonv.ParseObject(string(data), file)
}

// Parse reads one JSON object, naming source on failure.
func Parse(text, source string) (map[string]any, error) {
	return jsonv.ParseObject(text, source)
}

// Write replaces a file in one step, keeping an existing mode (new files private).
func Write(file, text string) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o600)
	if st, err := os.Stat(file); err == nil {
		mode = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(name)
		}
	}()
	if _, err := tmp.WriteString(text); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	_ = os.Chmod(name, mode)
	if err := replaceFile(name, file); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// replaceFile atomically puts src at dst. On Windows os.Rename over an existing
// file can fail with "Access is denied" while the destination is watched or held
// without delete sharing; moving the destination aside first works there.
func replaceFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// If the destination does not exist, the first attempt already tells us.
	if _, statErr := os.Stat(dst); statErr != nil {
		return os.Rename(src, dst)
	}
	backup := fmt.Sprintf("%s.old-%d", dst, time.Now().UnixNano())
	if err := os.Rename(dst, backup); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		_ = os.Rename(backup, dst)
		return err
	}
	_ = os.Remove(backup)
	return nil
}

// LoadEnv records the starting environment and applies .env variables at boot.
func LoadEnv() error {
	started = map[string]string{}
	for _, entry := range os.Environ() {
		if k, v, ok := strings.Cut(entry, "="); ok {
			started[k] = v
		}
	}
	vars, err := Env()
	if err != nil {
		return err
	}
	names := make([]string, 0, len(vars))
	for k := range vars {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if _, exists := os.LookupEnv(k); !exists {
			_ = os.Setenv(k, vars[k])
		}
	}
	return nil
}

// Started returns the environment as it was before .env files joined.
func Started() map[string]string {
	out := map[string]string{}
	mu.Lock()
	defer mu.Unlock()
	for k, v := range started {
		out[k] = v
	}
	return out
}

// ResetState drops cached layers/settings (for tests).
func ResetState() {
	mu.Lock()
	defer mu.Unlock()
	layers, order, settings, local, started = nil, nil, nil, "", nil
}

// Lookup reads a nested value by path keys.
func Lookup(m map[string]any, keys ...string) (any, bool) {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = mm[k]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

// String converts a JSON value to string the way Python would for config use.
func String(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	default:
		return fmt.Sprint(x)
	}
}
