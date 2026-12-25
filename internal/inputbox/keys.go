package inputbox

import (
	"sort"
	"strings"
	"unicode/utf8"
)

// KEYS maps what terminals send, as byte sequences, to key names. Extensions may
// add entries at setup, or call RegisterKey.
var KEYS = buildKeys()

func buildKeys() map[string]string {
	m := map[string]string{
		"\r":                 "enter",
		"\n":                 "newline", // Ctrl+J
		"\x1b\r":             "newline", // Alt+Enter
		"\x1b[27;2;13~":      "newline", // Shift+Enter, modifyOtherKeys
		"\x1b[13;2u":         "newline", // Shift+Enter, kitty
		"\t":                 "tab",
		"\x1b":               "escape",
		"\x03":               "cancel", // Ctrl+C
		"\x04":               "cancel", // Ctrl+D
		"\x1a":               "undo",   // Ctrl+Z
		"\x19":               "redo",   // Ctrl+Y
		"\x1b[27;6;90~":      "redo",   // Ctrl+Shift+Z, modifyOtherKeys
		"\x1b[27;6;122~":     "redo",
		"\x1b[122;6u":        "redo", // Ctrl+Shift+Z, kitty
		"\x1b[90;6u":         "redo",
		"\x1b[122;5u":        "undo",
		"\x16":               "paste", // Ctrl+V
		"\x1b[200~\x1b[201~": "paste", // an empty terminal paste

		"\x7f":           "backspace",
		"\x1b[3~":        "delete",
		"\x08":           "ctrl+backspace",
		"\x1b\x7f":       "ctrl+backspace", // Alt+Backspace
		"\x1b[27;5;127~": "ctrl+backspace",
		"\x1b[27;5;8~":   "ctrl+backspace",
		"\x1b[127;5u":    "ctrl+backspace",
		"\x1b[3;5~":      "ctrl+delete",
		"\x1b[1~":        "home",
		"\x1b[4~":        "end",
		"\x1bOH":         "home",
		"\x1bOF":         "end",
		"\x1b[5~":        "pageup",
		"\x1b[6~":        "pagedown",
		// xterm and kitty function keys
		"\x1bOP": "f1", "\x1bOQ": "f2", "\x1bOR": "f3", "\x1bOS": "f4",
		"\x1b[11~": "f1", "\x1b[12~": "f2", "\x1b[13~": "f3", "\x1b[14~": "f4",
		"\x1b[15~": "f5", "\x1b[17~": "f6", "\x1b[18~": "f7", "\x1b[19~": "f8",
		"\x1b[20~": "f9", "\x1b[21~": "f10", "\x1b[23~": "f11", "\x1b[24~": "f12",
		"\x1b[1P": "f1", "\x1b[1Q": "f2", "\x1b[1R": "f3", "\x1b[1S": "f4",
		"\x1b[[A": "f1", "\x1b[[B": "f2", "\x1b[[C": "f3", "\x1b[[D": "f4", "\x1b[[E": "f5",
	}
	for code, name := range map[string]string{"A": "up", "B": "down", "C": "right", "D": "left", "H": "home", "F": "end"} {
		for modifier, prefix := range map[string]string{"": "", "1;2": "shift+", "1;5": "ctrl+", "1;6": "shift+ctrl+"} {
			m["\x1b["+modifier+code] = prefix + name
		}
	}
	return m
}

// RegisterKey adds a raw code -> key name entry to KEYS.
func RegisterKey(code, name string) { KEYS[code] = name }

// Keys returns the distinct key names in KEYS, sorted.
func Keys() []string {
	seen := map[string]bool{}
	for _, name := range KEYS {
		seen[name] = true
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

type token struct {
	raw     string
	paste   bool
	content string
}

const (
	waitNone = iota
	waitTimed
	waitPaste
)

func isCSIParam(b byte) bool {
	return b >= '0' && b <= '9' || b == ';' || b == '?' || b == '>' || b == '<' || b == '=' || b == ':' || b == '!'
}

// scanTokens splits decoded input into complete tokens. Anything left over when
// an escape sequence or pasted block has not arrived whole is returned as rest,
// with wait telling whether it is a partial escape (worth a short timeout) or an
// unfinished bracketed paste.
func scanTokens(s string) (tokens []token, rest string, wait int) {
	for i := 0; i < len(s); {
		if s[i] != 0x1b {
			_, size := utf8.DecodeRuneInString(s[i:])
			if size <= 0 {
				size = 1
			}
			tokens = append(tokens, token{raw: s[i : i+size]})
			i += size
			continue
		}
		if i+1 >= len(s) {
			return tokens, s[i:], waitTimed
		}
		if s[i+1] == 0x1b {
			// Two Escape bytes in one read are two Escape keys, not a key code.
			tokens = append(tokens, token{raw: "\x1b"})
			i++
			continue
		}
		if s[i+1] == '[' {
			if strings.HasPrefix(s[i:], "\x1b[200~") {
				end := strings.Index(s[i+6:], "\x1b[201~")
				if end < 0 {
					return tokens, s[i:], waitPaste
				}
				contentEnd := i + 6 + end
				tokens = append(tokens, token{raw: s[i : contentEnd+6], paste: true, content: s[i+6 : contentEnd]})
				i = contentEnd + 6
				continue
			}
			if i+3 < len(s) && s[i+2] == '[' && s[i+3] >= 'A' && s[i+3] <= 'E' {
				tokens = append(tokens, token{raw: s[i : i+4]})
				i += 4
				continue
			}
			if i+2 >= len(s) {
				return tokens, s[i:], waitTimed
			}
			j := i + 2
			for j < len(s) && isCSIParam(s[j]) {
				j++
			}
			if j >= len(s) {
				return tokens, s[i:], waitTimed
			}
			if s[j] >= 0x40 && s[j] <= 0x7e {
				tokens = append(tokens, token{raw: s[i : j+1]})
				i = j + 1
			} else {
				tokens = append(tokens, token{raw: s[i : i+2]})
				i += 2
			}
			continue
		}
		if s[i+1] == 'O' {
			if i+2 >= len(s) {
				return tokens, s[i:], waitTimed
			}
			_, size := utf8.DecodeRuneInString(s[i+2:])
			if size <= 0 {
				size = 1
			}
			tokens = append(tokens, token{raw: s[i : i+2+size]})
			i += 2 + size
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i+1:])
		if size <= 0 {
			size = 1
		}
		tokens = append(tokens, token{raw: s[i : i+1+size]})
		i += 1 + size
	}
	return tokens, "", waitNone
}
