package llm

import (
	"strings"
	"unicode"
)

// globToken is one element of a shell pattern. kind is '*', '?', 'c' or 'b'
// (bracket class).
type globToken struct {
	kind    byte
	ch      rune
	neg     bool
	singles []rune
	ranges  [][2]rune
}

// fnmatchCase matches name against a shell pattern the way Python's
// fnmatch.fnmatchcase does: case-sensitively, '*' and '?' matching any
// character (including '/'), and '[...]' character classes with '!' negation.
func fnmatchCase(name, pattern string) bool {
	tokens := parseGlob(pattern)
	runes := []rune(name)
	memo := make([][]int8, len(tokens)+1)
	for i := range memo {
		memo[i] = make([]int8, len(runes)+1)
	}
	var match func(ti, ni int) bool
	match = func(ti, ni int) bool {
		if v := memo[ti][ni]; v != 0 {
			return v == 1
		}
		ok := false
		switch {
		case ti == len(tokens):
			ok = ni == len(runes)
		case tokens[ti].kind == '*':
			ok = match(ti+1, ni) || (ni < len(runes) && match(ti, ni+1))
		default:
			ok = ni < len(runes) && tokenMatches(tokens[ti], runes[ni]) && match(ti+1, ni+1)
		}
		if ok {
			memo[ti][ni] = 1
		} else {
			memo[ti][ni] = 2
		}
		return ok
	}
	return match(0, 0)
}

func tokenMatches(tok globToken, r rune) bool {
	switch tok.kind {
	case '?':
		return true
	case 'c':
		return tok.ch == r
	case 'b':
		in := false
		for _, s := range tok.singles {
			if s == r {
				in = true
				break
			}
		}
		if !in {
			for _, rg := range tok.ranges {
				if rg[0] <= r && r <= rg[1] {
					in = true
					break
				}
			}
		}
		if tok.neg {
			return !in
		}
		return in
	}
	return false
}

func parseGlob(pattern string) []globToken {
	runes := []rune(pattern)
	tokens := make([]globToken, 0, len(runes))
	for i := 0; i < len(runes); i++ {
		switch runes[i] {
		case '*':
			if len(tokens) > 0 && tokens[len(tokens)-1].kind == '*' {
				continue
			}
			tokens = append(tokens, globToken{kind: '*'})
		case '?':
			tokens = append(tokens, globToken{kind: '?'})
		case '[':
			neg := false
			start := i + 1
			if start < len(runes) && runes[start] == '!' {
				neg = true
				start++
			}
			end := start
			if end < len(runes) && runes[end] == ']' {
				end++
			}
			for end < len(runes) && runes[end] != ']' {
				end++
			}
			if end >= len(runes) {
				tokens = append(tokens, globToken{kind: 'c', ch: '['})
				continue
			}
			tok := globToken{kind: 'b', neg: neg}
			content := runes[start:end]
			for j := 0; j < len(content); j++ {
				if j+2 < len(content) && content[j+1] == '-' {
					tok.ranges = append(tok.ranges, [2]rune{content[j], content[j+2]})
					j += 2
				} else {
					tok.singles = append(tok.singles, content[j])
				}
			}
			tokens = append(tokens, tok)
			i = end
		default:
			tokens = append(tokens, globToken{kind: 'c', ch: runes[i]})
		}
	}
	return tokens
}

// hasWord reports whether field appears in text as a whole word, mirroring
// Python's \bfield\b.
func hasWord(text, field string) bool {
	if field == "" {
		return false
	}
	for at := 0; at <= len(text)-len(field); {
		pos := strings.Index(text[at:], field)
		if pos < 0 {
			return false
		}
		start := at + pos
		end := start + len(field)
		before := start > 0 && runeWord(lastRune(text[:start]))
		after := end < len(text) && runeWord(firstRune(text[end:]))
		if !before && !after {
			return true
		}
		at = start + 1
	}
	return false
}

func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return 0
}

func lastRune(s string) rune {
	var last rune
	for _, r := range s {
		last = r
	}
	return last
}

func runeWord(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}
