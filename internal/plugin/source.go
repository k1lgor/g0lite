package plugin

import (
	"fmt"
	"regexp"
	"strings"
)

// Source is a plugin source `kind:author/repo[@ref]`; the kind defaults to github.
type Source struct {
	Kind   string
	Author string
	Repo   string
	Ref    string
}

// String renders the source in full, `kind:author/repo[@ref]`.
func (s Source) String() string {
	kind := s.Kind
	if kind == "" {
		kind = "github"
	}
	out := kind + ":" + s.Author + "/" + s.Repo
	if s.Ref != "" {
		out += "@" + s.Ref
	}
	return out
}

var (
	// A GitHub coordinate `author/repo`, as github.repository checks it.
	repoCoordinateRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	// A plugin name `author/repo`: lowercase Python names, since a plugin is imported under it.
	nameRe = regexp.MustCompile(`^[a-z_][a-z0-9_]*/[a-z_][a-z0-9_]*$`)
)

// fullSource adds the default github kind when the source names none.
func fullSource(s string) string {
	if strings.Contains(s, ":") {
		return s
	}
	return "github:" + s
}

// ParseSource parses `kind:author/repo[@ref]`; without a kind it is on GitHub.
// author/repo must be a repository coordinate (letters, digits, `_`, `.`, `-`),
// with a plugin's lowercase name validated separately (see Slug, nameRe).
func ParseSource(s string) (Source, error) {
	kind := "github"
	rest := s
	if i := strings.Index(s, ":"); i >= 0 {
		kind = s[:i]
		if kind == "" {
			kind = "github"
		}
		rest = s[i+1:]
	}
	repoPart, ref, _ := strings.Cut(rest, "@")
	if !repoCoordinateRe.MatchString(repoPart) {
		return Source{}, fmt.Errorf("Not a plugin: %s. It is named author/repo", rest)
	}
	author, repo, _ := strings.Cut(repoPart, "/")
	return Source{Kind: kind, Author: author, Repo: repo, Ref: ref}, nil
}

// Slug returns the name a plugin from this source has unless its plugin.json
// gives one: lowercase, `_` for every other character a name cannot hold.
func Slug(src string) string {
	s := fullSource(src)
	if i := strings.Index(s, ":"); i >= 0 {
		s = s[i+1:]
	}
	if i := strings.Index(s, "@"); i >= 0 {
		s = s[:i]
	}
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '/' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}
