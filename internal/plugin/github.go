package plugin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/k1lgor/g0lite/internal/jsonv"
)

// Default GitHub bases; Manager.RAW and Manager.API default to these.
var (
	// RAW serves repository files (plugin.json).
	RAW = "https://raw.githubusercontent.com"
	// API serves repository tarballs.
	API = "https://api.github.com"
)

func isGitHub(src Source) bool {
	return src.Kind == "" || src.Kind == "github"
}

// Manifest reads the plugin.json of a plugin at its source without installing it.
func (m *Manager) Manifest(ctx context.Context, src Source) (map[string]any, error) {
	if !isGitHub(src) {
		return nil, fmt.Errorf("Unknown plugin source: %s", src.String())
	}
	repo := src.Author + "/" + src.Repo
	ref := src.Ref
	if ref == "" {
		ref = "HEAD"
	}
	url := strings.TrimRight(m.rawURL(), "/") + "/" + repo + "/" + ref + "/plugin.json"
	data, err := m.fetch(ctx, url, repo)
	if err != nil {
		return nil, err
	}
	return jsonv.ParseObject(string(data), repo+"/plugin.json")
}

// Download puts the files of a plugin from its source into folder and returns
// their revision there. For GitHub it fetches the repository tarball, strips
// the single top-level folder GitHub wraps it in, and takes the revision from
// that folder's name (the commit hash).
func (m *Manager) Download(ctx context.Context, src Source, folder string) (string, error) {
	if !isGitHub(src) {
		return "", fmt.Errorf("Unknown plugin source: %s", src.String())
	}
	repo := src.Author + "/" + src.Repo
	url := strings.TrimRight(m.apiURL(), "/") + "/repos/" + repo + "/tarball/" + src.Ref
	data, err := m.fetch(ctx, url, repo)
	if err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp("", "g0lite-github-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if err := extractTarGz(data, tmp); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		return "", err
	}
	if len(entries) != 1 {
		return "", fmt.Errorf("GitHub archive of %s does not hold one folder", repo)
	}
	topName := entries[0].Name()
	top := filepath.Join(tmp, topName)
	st, err := os.Stat(top)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", fmt.Errorf("GitHub archive of %s does not hold one folder", repo)
	}
	if err := copyTree(top, folder); err != nil {
		return "", err
	}
	revision := topName
	if i := strings.LastIndex(topName, "-"); i >= 0 {
		revision = topName[i+1:]
	}
	return revision, nil
}

// fetch gets a URL from GitHub, asking for a token when it finds nothing and no
// token is set. The token is tried once and kept for the rest of the command.
func (m *Manager) fetch(ctx context.Context, url, repo string) ([]byte, error) {
	key := m.currentToken()
	if key == "" {
		key = os.Getenv("GITHUB_TOKEN")
	}
	body, status, err := m.get(ctx, url, key)
	if err != nil {
		return nil, err
	}
	if (status == 401 || status == 404) && key == "" && m.Token != nil {
		token, err := m.Token(ctx)
		if err != nil {
			return nil, err
		}
		token = strings.TrimSpace(token)
		if token != "" {
			m.setToken(token)
			body, status, err = m.get(ctx, url, token)
			if err != nil {
				return nil, err
			}
		}
	}
	if status >= 200 && status < 300 {
		return body, nil
	}
	hint := http.StatusText(status)
	if status == 401 || status == 404 {
		hint = "no such repository or plugin.json, or it needs a token: GITHUB_TOKEN"
	}
	return nil, fmt.Errorf("GitHub answered %d for %s: %s", status, repo, hint)
}

func (m *Manager) get(ctx context.Context, url, key string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", "g0lite")
	if key != "" {
		req.Header.Set("Authorization", "token "+key)
	}
	resp, err := m.client().Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return data, resp.StatusCode, nil
}

// extractTarGz unpacks a gzip tar into dest, refusing absolute paths and paths
// that escape dest, and skipping symlinks, hardlinks and special files.
func extractTarGz(data []byte, dest string) error {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	rootAbs, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		clean, err := safeArchivePath(hdr.Name)
		if err != nil {
			return err
		}
		if clean == "." {
			continue
		}
		target := filepath.Join(rootAbs, filepath.FromSlash(clean))
		rel, err := filepath.Rel(rootAbs, target)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return fmt.Errorf("unsafe path in archive: %s", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode).Perm() & 0o755
			if mode == 0 {
				mode = 0o644
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				_ = out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
		default:
			// Symlinks, hardlinks and special files are never created.
			continue
		}
	}
}

func safeArchivePath(name string) (string, error) {
	n := strings.ReplaceAll(name, "\\", "/")
	if n == "" || strings.HasPrefix(n, "/") {
		return "", fmt.Errorf("unsafe path in archive: %s", name)
	}
	if filepath.VolumeName(filepath.FromSlash(n)) != "" {
		return "", fmt.Errorf("unsafe path in archive: %s", name)
	}
	for _, segment := range strings.Split(n, "/") {
		if segment == ".." {
			return "", fmt.Errorf("unsafe path in archive: %s", name)
		}
	}
	clean := path.Clean(n)
	if clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", fmt.Errorf("unsafe path in archive: %s", name)
	}
	return clean, nil
}

func copyTree(src, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		from := filepath.Join(src, entry.Name())
		to := filepath.Join(dst, entry.Name())
		info, err := os.Lstat(from)
		if err != nil {
			return err
		}
		if info.IsDir() {
			if err := copyTree(from, to); err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if err := copyFile(from, to, info.Mode().Perm()); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if mode == 0 {
		mode = 0o644
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
