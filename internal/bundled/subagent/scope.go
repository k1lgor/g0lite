package subagent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// normalizeScope cleans a write path relative to the working folder. Paths
// are matched case-insensitively by overlaps/within, which is conservative.
func normalizeScope(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("empty write path")
	}
	s = strings.ReplaceAll(s, `\`, "/")
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~") || (len(s) >= 2 && s[1] == ':') {
		return "", fmt.Errorf("write path %q must be relative to the working folder", raw)
	}
	if strings.ContainsAny(s, "*?[]{}") {
		return "", fmt.Errorf("write path %q must be a file or folder path, not a glob", raw)
	}
	s = path.Clean(s)
	if s == "." || s == ".." || strings.HasPrefix(s, "../") {
		return "", fmt.Errorf("write path %q must name a file or folder inside the working folder", raw)
	}
	return s, nil
}

func foldPath(p string) string {
	return strings.ToLower(p)
}

// overlaps reports whether two normalized scopes cover a common file.
func overlaps(a, b string) bool {
	a, b = foldPath(a), foldPath(b)
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// within reports whether a normalized path lies in a normalized scope.
func within(file, scope string) bool {
	file, scope = foldPath(file), foldPath(scope)
	return file == scope || strings.HasPrefix(file, scope+"/")
}

func parseScopes(v any) ([]string, error) {
	if v == nil {
		return nil, nil
	}
	var raws []string
	switch x := v.(type) {
	case string:
		raws = []string{x}
	case []string:
		raws = x
	case []any:
		for i, item := range x {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("write[%d] must be a path string", i)
			}
			raws = append(raws, s)
		}
	default:
		return nil, errors.New("write must be a list of path strings")
	}
	out := make([]string, 0, len(raws))
	seen := map[string]bool{}
	for _, r := range raws {
		p, err := normalizeScope(r)
		if err != nil {
			return nil, err
		}
		if !seen[foldPath(p)] {
			seen[foldPath(p)] = true
			out = append(out, p)
		}
	}
	return out, nil
}

type fileStamp struct {
	exists bool
	size   int64
	mod    int64
}

type workSnapshot struct {
	ok     bool
	root   string
	prefix string // cwd relative to root, slash-separated, no trailing slash
	files  map[string]fileStamp
}

// takeSnapshot records the changed/untracked files of the git repository
// containing cwd and their stamps. Outside git it reports ok=false and the
// scope check is skipped.
func takeSnapshot(ctx context.Context, cwd string) workSnapshot {
	root, prefix, paths, ok := gitStatus(ctx, cwd)
	if !ok {
		return workSnapshot{}
	}
	snap := workSnapshot{ok: true, root: root, prefix: prefix, files: map[string]fileStamp{}}
	for _, p := range paths {
		abs := filepath.Join(root, filepath.FromSlash(p))
		if st, err := os.Stat(abs); err == nil && !st.IsDir() {
			snap.files[p] = fileStamp{exists: true, size: st.Size(), mod: st.ModTime().UnixNano()}
		} else {
			snap.files[p] = fileStamp{}
		}
	}
	return snap
}

func gitStatus(ctx context.Context, cwd string) (string, string, []string, bool) {
	top := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel")
	top.Dir = cwd
	out, err := top.Output()
	if err != nil {
		return "", "", nil, false
	}
	root := strings.TrimSpace(string(out))
	if root == "" {
		return "", "", nil, false
	}
	// --show-prefix is relative to the repository root as git resolved it, so
	// it works even when cwd uses a Windows 8.3 short name.
	prefixOut, _ := exec.CommandContext(ctx, "git", "rev-parse", "--show-prefix").Output()
	prefix := strings.TrimSpace(string(prefixOut))
	prefix = filepath.ToSlash(strings.Trim(prefix, `/\`))
	cmd := exec.CommandContext(ctx, "git", "status", "--porcelain", "-z", "--untracked-files=all")
	cmd.Dir = cwd
	raw, err := cmd.Output()
	if err != nil {
		return "", "", nil, false
	}
	return root, prefix, parsePorcelainZ(raw), true
}

func parsePorcelainZ(data []byte) []string {
	parts := strings.Split(string(data), "\x00")
	var out []string
	for i := 0; i < len(parts); i++ {
		e := parts[i]
		if len(e) < 4 {
			continue
		}
		out = append(out, e[3:])
		if e[0] == 'R' || e[0] == 'C' || e[1] == 'R' || e[1] == 'C' {
			i++
			if i < len(parts) && parts[i] != "" {
				out = append(out, parts[i])
			}
		}
	}
	return out
}

// changedOutside lists files under the repository root that appeared or
// changed between the two snapshots outside every task's write scope.
func changedOutside(before, after workSnapshot, tasks []taskSpec, cwd string) []string {
	if !before.ok || !after.ok {
		return nil
	}
	scopes := repoScopes(before.prefix, tasks)
	var changed []string
	for p, st := range after.files {
		if old, had := before.files[p]; had && old == st {
			continue
		}
		if inScopes(p, scopes) {
			continue
		}
		changed = append(changed, cwdRelative(after.prefix, p))
	}
	sort.Strings(changed)
	return changed
}

func repoScopes(prefix string, tasks []taskSpec) []string {
	var out []string
	for _, t := range tasks {
		for _, s := range t.Scopes {
			p := s
			if prefix != "" {
				p = path.Join(prefix, s)
			}
			out = append(out, p)
		}
	}
	return out
}

// cwdRelative turns a repository-root path into a cwd-relative display path.
func cwdRelative(prefix, p string) string {
	if prefix == "" {
		return p
	}
	if p == prefix {
		return "."
	}
	if strings.HasPrefix(p, prefix+"/") {
		return strings.TrimPrefix(p, prefix+"/")
	}
	return p
}

func inScopes(p string, scopes []string) bool {
	for _, s := range scopes {
		if within(p, s) {
			return true
		}
	}
	return false
}
