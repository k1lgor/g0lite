// Package termtext measures and cuts terminal text: ANSI SGR codes and g0lite
// marks take no columns, wide characters take two, combining marks none.
package termtext

import (
	"regexp"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/width"
)

var ansi = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|_[^\x1b]*\x1b\\|.)`)

// RuneWidth returns the number of terminal columns a rune takes.
func RuneWidth(r rune) int {
	if r == '\b' {
		return -1
	}
	if r == '\t' {
		return 0
	}
	if r < 32 || r == 127 {
		return 0
	}
	if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
		return 0
	}
	switch width.LookupRune(r).Kind() {
	case width.EastAsianWide, width.EastAsianFullwidth:
		return 2
	default:
		return 1
	}
}

// Cells returns the number of terminal columns text takes.
func Cells(s string) int {
	cells := 0
	i := 0
	for i < len(s) {
		if s[i] == 0x1b {
			if loc := ansi.FindStringIndex(s[i:]); loc != nil && loc[0] == 0 {
				i += loc[1]
				continue
			}
		}
		r, size := decodeRune(s[i:])
		w := RuneWidth(r)
		if w < 0 {
			if cells > 0 {
				cells--
			}
		} else {
			cells += w
		}
		i += size
	}
	return cells
}

func decodeRune(s string) (rune, int) {
	return utf8.DecodeRuneInString(s)
}

// Cut shortens line to width columns, ending in an ellipsis, color codes left whole.
func Cut(line string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if Cells(line) <= limit {
		return line
	}
	target := limit - 1 // room for the ellipsis
	var out []byte
	used := 0
	i := 0
	for i < len(line) {
		if line[i] == 0x1b {
			if loc := ansi.FindStringIndex(line[i:]); loc != nil && loc[0] == 0 {
				out = append(out, line[i:i+loc[1]]...)
				i += loc[1]
				continue
			}
		}
		r, size := decodeRune(line[i:])
		w := RuneWidth(r)
		if w < 0 {
			if used > 0 {
				used--
			}
			out = append(out, line[i:i+size]...)
			i += size
			continue
		}
		if used+w > target {
			break
		}
		used += w
		out = append(out, line[i:i+size]...)
		i += size
	}
	return string(out) + "…"
}

// Strip removes ANSI SGR codes and g0lite marks.
func Strip(s string) string {
	return ansi.ReplaceAllString(s, "")
}
