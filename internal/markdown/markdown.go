// Package markdown renders a reply of the model as rows for the terminal, in
// the colors of ui.COLORS. Blocks cover headings, lists, tables, code, quotes,
// rules and paragraphs; inline styles cover code, bold, italic and links.
package markdown

import (
	"regexp"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/termtext"
	"github.com/k1lgor/g0lite/internal/ui"
)

const narrow = 12 // columns of a table's column at least, unless it needs fewer

var (
	// codeRe matches a color or style code, which takes no room.
	codeRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	// divider matches the row under a table's head.
	divider = regexp.MustCompile(`^\s*\|?\s*:?-+[\s:|-]*$`)

	registerOnce sync.Once
)

// Register installs the hooks that lay output written with the mark "md" out
// as markdown. Calling it more than once registers nothing more.
func Register() {
	registerOnce.Do(func() {
		hook.Before("extensions.input.layout", 0, laid)
	})
}

// laid lays output written with the mark "md" out as markdown.
func laid(call *hook.Call) {
	if len(call.Args) != 3 {
		return
	}
	text, ok := call.Args[0].(string)
	if !ok {
		return
	}
	width, ok := call.Args[1].(int)
	if !ok {
		return
	}
	if mark, ok := call.Args[2].(string); !ok || mark != "md" {
		return
	}
	call.SetResult(Laid(text, width))
}

// Laid returns the rows of output written with the mark "md".
func Laid(text string, width int) []string { return Render(text, width) }

// each paints every word by itself, so a style survives the text being broken
// into rows at its spaces.
func each(text, color string, bold bool) string {
	words := strings.Split(text, " ")
	for i, word := range words {
		if word != "" {
			words[i] = ui.Paint(word, color, bold)
		}
	}
	return strings.Join(words, " ")
}

// Each paints every word of text by itself in color, so the style survives
// being broken into rows at spaces.
func Each(text, color string, bold bool) string { return each(text, color, bold) }

// Inline styles within a line: code in highlight, bold, italic, and a link as
// its text with the address muted. Styles inside one another are not followed.
func Inline(text string) string {
	var out strings.Builder
	for i := 0; i < len(text); {
		if styled, end, ok := inlineAt(text, i); ok {
			out.WriteString(styled)
			i = end
			continue
		}
		r, size := utf8.DecodeRuneInString(text[i:])
		out.WriteRune(r)
		i += size
	}
	return out.String()
}

// inlineAt matches one inline style at byte offset i, trying the patterns in
// the order the Python regex alternation lists them.
func inlineAt(text string, i int) (string, int, bool) {
	switch text[i] {
	case '`':
		// `([^`]+)`
		if j := strings.IndexByte(text[i+1:], '`'); j >= 1 {
			return each(text[i+1:i+1+j], "highlight", false), i + 1 + j + 1, true
		}
	case '*', '_':
		// \*\*(.+?)\*\* or __(.+?)__ before the italic alternative.
		if i+1 < len(text) && text[i+1] == text[i] {
			if content, end, ok := boldAt(text, i, text[i]); ok {
				return each(content, "primary", true), end, true
			}
		}
		if content, end, ok := italicAt(text, i); ok {
			return each(content, "3", false), end, true
		}
	case '[':
		if label, address, end, ok := linkAt(text, i); ok {
			return label + " " + each("("+address+")", "muted", false), end, true
		}
	}
	return "", 0, false
}

// boldAt matches `**...**` or `__...__` at i with at least one character of
// content, which may hold no line break.
func boldAt(text string, i int, marker byte) (string, int, bool) {
	for k := i + 3; k+1 < len(text); k++ {
		if text[k-1] == '\n' {
			break
		}
		if text[k] == marker && text[k+1] == marker {
			return text[i+2 : k], k + 2, true
		}
	}
	return "", 0, false
}

func isWord(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r)
}

// italicAt matches (?<![\w*])[*_](?=\S)(.+?)(?<=\S)[*_](?!\w) at i.
func italicAt(text string, i int) (string, int, bool) {
	if i > 0 {
		prev, _ := utf8.DecodeLastRuneInString(text[:i])
		if prev == '*' || isWord(prev) {
			return "", 0, false
		}
	}
	if i+1 >= len(text) {
		return "", 0, false
	}
	if next, _ := utf8.DecodeRuneInString(text[i+1:]); unicode.IsSpace(next) {
		return "", 0, false
	}
	for j := i + 2; j < len(text); j++ {
		if text[j-1] == '\n' {
			break
		}
		if text[j] != '*' && text[j] != '_' {
			continue
		}
		if last, _ := utf8.DecodeLastRuneInString(text[i+1 : j]); unicode.IsSpace(last) {
			continue
		}
		if j+1 < len(text) {
			if after, _ := utf8.DecodeRuneInString(text[j+1:]); isWord(after) {
				continue
			}
		}
		return text[i+1 : j], j + 1, true
	}
	return "", 0, false
}

// linkAt matches \[([^\]]+)\]\(([^)\s]+)\) at i.
func linkAt(text string, i int) (label, address string, end int, ok bool) {
	rel := strings.IndexByte(text[i+1:], ']')
	if rel < 1 {
		return "", "", 0, false
	}
	j := i + 1 + rel
	if j+1 >= len(text) || text[j+1] != '(' {
		return "", "", 0, false
	}
	k := j + 2
	for k < len(text) {
		r, size := utf8.DecodeRuneInString(text[k:])
		if r == ')' || unicode.IsSpace(r) {
			break
		}
		k += size
	}
	if k == j+2 || k >= len(text) || text[k] != ')' {
		return "", "", 0, false
	}
	return text[i+1 : j], text[j+2 : k], k + 1, true
}

// plain is inline text without its styles, for text that is painted whole.
func plain(text string) string { return codeRe.ReplaceAllString(Inline(text), "") }

type span struct{ a, b int }

func repeat(s string, n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat(s, n)
}

// wrapStarts returns the byte offsets where the rendered rows of one line
// start: after a space, or inside a word too long to fit.
func wrapStarts(line string, width int) []int {
	starts := []int{0}
	used, word := 0, 0
	for i := 0; i < len(line); {
		start, end, size, space := i, 0, 0, false
		if line[i] == 0x1b {
			if loc := codeRe.FindStringIndex(line[i:]); loc != nil && loc[0] == 0 {
				end = i + loc[1]
			}
		}
		if end == 0 {
			r, sz := utf8.DecodeRuneInString(line[i:])
			end = i + sz
			size = termtext.RuneWidth(r)
			space = r == ' '
		}
		i = end
		if used+size > width {
			next := start
			if word > starts[len(starts)-1] {
				next = word
			}
			starts = append(starts, next)
			used = termtext.Cells(line[next:start])
		}
		used += size
		if space {
			word = end
		}
	}
	if used == width {
		starts = append(starts, len(line))
	}
	return starts
}

// lineSpans returns the byte spans of the rendered rows of one line.
func lineSpans(line string, width int) []span {
	starts := wrapStarts(line, width)
	spans := make([]span, len(starts))
	for i, a := range starts {
		b := len(line)
		if i+1 < len(starts) {
			b = starts[i+1]
		}
		spans[i] = span{a, b}
	}
	return spans
}

// wrapped lays one line out as rows no wider than width, behind first on the
// first row and rest on the others.
func wrapped(text string, width int, first, rest string) []string {
	inner := width - termtext.Cells(first)
	if inner < 1 {
		inner = 1
	}
	var spans []span
	for _, s := range lineSpans(text, inner) {
		if s.a < s.b {
			spans = append(spans, s)
		}
	}
	if len(spans) == 0 {
		spans = []span{{0, 0}}
	}
	out := make([]string, len(spans))
	for i, s := range spans {
		prefix := rest
		if i == 0 {
			prefix = first
		}
		out[i] = prefix + strings.TrimRightFunc(text[s.a:s.b], unicode.IsSpace)
	}
	return out
}

// table lays a table out with its columns aligned, breaking cells into rows
// where it is wider than width. Columns give way down to narrow; a table that
// still does not fit is written record by record, every cell beside the head
// of its column.
func table(lines []string, width int) []string {
	grid := make([][]string, len(lines))
	for i, line := range lines {
		raw := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		row := make([]string, len(raw))
		for j, cell := range raw {
			row[j] = strings.TrimSpace(cell)
		}
		grid[i] = row
	}
	count := len(grid[0])
	head := make([]string, count)
	for i, cell := range grid[0] {
		head[i] = each(plain(cell), "highlight", true)
	}
	var body [][]string
	for _, row := range grid[2:] {
		cells := make([]string, count)
		for i := 0; i < count; i++ {
			if i < len(row) {
				cells[i] = Inline(row[i])
			}
		}
		body = append(body, cells)
	}
	widths := make([]int, count)
	for c := 0; c < count; c++ {
		w := 1
		if v := termtext.Cells(head[c]); v > w {
			w = v
		}
		for _, row := range body {
			if v := termtext.Cells(row[c]); v > w {
				w = v
			}
		}
		widths[c] = w
	}
	total := func() int {
		sum := 0
		for _, w := range widths {
			sum += w
		}
		return sum + 2*(count-1)
	}
	for total() > width { // the widest column gives way first
		widest := 0
		for i, w := range widths {
			if w > widths[widest] {
				widest = i
			}
		}
		if widths[widest] <= narrow {
			break
		}
		widths[widest]--
	}
	var out []string
	if total() > width {
		labels := 0
		for _, h := range head {
			if c := termtext.Cells(h); c > labels {
				labels = c
			}
		}
		for _, row := range body {
			for i := 0; i < count; i++ {
				label := head[i] + repeat(" ", labels-termtext.Cells(head[i])+2)
				out = append(out, wrapped(row[i], width, label, repeat(" ", labels+2))...)
			}
			out = append(out, ui.Paint(repeat("─", min(width, 40)), "rule", false))
		}
		if len(out) > 0 {
			return out[:len(out)-1]
		}
		return out
	}
	strongParts := make([]string, count)
	thinParts := make([]string, count)
	for i, w := range widths {
		strongParts[i] = repeat("━", w)
		thinParts[i] = repeat("─", w)
	}
	strong := ui.Paint(strings.Join(strongParts, "  "), "rule", false)
	thin := ui.Paint(strings.Join(thinParts, "  "), "rule", false)

	rows := [][]string{head}
	rows = append(rows, body...)
	var out2 []string
	var thinRow []bool
	tall := false
	for r, row := range rows {
		columns := make([][]string, count)
		tallness := 0
		for i := 0; i < count; i++ {
			columns[i] = wrapped(row[i], widths[i], "", "")
			if len(columns[i]) > tallness {
				tallness = len(columns[i])
			}
		}
		if tallness > 1 {
			tall = true
		}
		for index := 0; index < tallness; index++ {
			parts := make([]string, count)
			for i := 0; i < count; i++ {
				text := ""
				if index < len(columns[i]) {
					text = columns[i][index]
				}
				parts[i] = text + repeat(" ", widths[i]-termtext.Cells(text))
			}
			out2 = append(out2, strings.TrimRightFunc(strings.Join(parts, "  "), unicode.IsSpace))
			thinRow = append(thinRow, false)
		}
		if r == 0 {
			out2 = append(out2, strong)
			thinRow = append(thinRow, false)
		} else {
			out2 = append(out2, thin)
			thinRow = append(thinRow, true)
		}
	}
	out2, thinRow = out2[:len(out2)-1], thinRow[:len(thinRow)-1]
	var final []string
	for i, row := range out2 { // thin lines only between rows of several lines
		if tall || !thinRow[i] {
			final = append(final, row)
		}
	}
	return final
}

// heading matches #{1,6}\s+(.*) at the start of a line and returns the text.
func heading(line string) (string, bool) {
	i := 0
	for i < len(line) && line[i] == '#' {
		i++
	}
	if i < 1 || i > 6 {
		return "", false
	}
	j := i
	for j < len(line) {
		r, size := utf8.DecodeRuneInString(line[j:])
		if !unicode.IsSpace(r) {
			break
		}
		j += size
	}
	if j == i {
		return "", false
	}
	return line[j:], true
}

// isRule matches \s*([-*_])\s*(\1\s*){2,}$: at least three of the same rule
// character, with nothing else but white space.
func isRule(line string) bool {
	var mark rune
	count := 0
	for _, r := range line {
		if unicode.IsSpace(r) {
			continue
		}
		if r != '-' && r != '*' && r != '_' {
			return false
		}
		if count == 0 {
			mark = r
		} else if r != mark {
			return false
		}
		count++
	}
	return count >= 3
}

// listItem matches (\s*)([-*+]|\d+[.)])\s+(.*) at the start of a line.
func listItem(line string) (indent, mark, rest string, ok bool) {
	i := 0
	for i < len(line) {
		r, size := utf8.DecodeRuneInString(line[i:])
		if !unicode.IsSpace(r) {
			break
		}
		i += size
	}
	indent = line[:i]
	if i >= len(line) {
		return "", "", "", false
	}
	start := i
	switch line[i] {
	case '-', '*', '+':
		i++
	default:
		for i < len(line) {
			r, size := utf8.DecodeRuneInString(line[i:])
			if !unicode.IsDigit(r) {
				break
			}
			i += size
		}
		if i == start || i >= len(line) || (line[i] != '.' && line[i] != ')') {
			return "", "", "", false
		}
		i++
	}
	mark = line[start:i]
	j := i
	for j < len(line) {
		r, size := utf8.DecodeRuneInString(line[j:])
		if !unicode.IsSpace(r) {
			break
		}
		j += size
	}
	if j == i {
		return "", "", "", false
	}
	return indent, mark, line[j:], true
}

func startsWithTrimmed(line, prefix string) bool {
	return strings.HasPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), prefix)
}

// Render returns Markdown as rows no wider than width, styled with ui.COLORS.
func Render(text string, width int) []string {
	lines := strings.Split(text, "\n")
	var out []string
	at, block := 0, false
	gutter := ui.Paint("│ ", "muted", false)
	bar := ui.Paint(" ", "bar", false) + " " // a filled cell in place of a character: what is copied is the code alone
	for at < len(lines) {
		line := lines[at]
		at++
		code := startsWithTrimmed(line, "```")
		grid := startsWithTrimmed(line, "|") && at < len(lines) && divider.MatchString(lines[at])
		if (block && strings.TrimSpace(line) != "") || ((code || grid) && len(out) > 0 && out[len(out)-1] != "") {
			out = append(out, "") // a block is set apart, by one empty row
		}
		block = code || grid
		switch {
		case code: // code stays as written, beside a bar
			for at < len(lines) && !startsWithTrimmed(lines[at], "```") {
				out = append(out, wrapped(lines[at], width, bar, bar)...)
				at++
			}
			at++
		case grid:
			end := len(lines)
			for n := at; n < len(lines); n++ {
				if !startsWithTrimmed(lines[n], "|") {
					end = n
					break
				}
			}
			out = append(out, table(lines[at-1:end], width)...)
			at = end
		default:
			if title, ok := heading(line); ok {
				out = append(out, wrapped(each(plain(title), "highlight", true), width, "", "")...)
			} else if isRule(line) {
				out = append(out, ui.Paint(repeat("─", min(width, 40)), "muted", false))
			} else if strings.HasPrefix(line, ">") {
				out = append(out, wrapped(Inline(strings.TrimSpace(line[1:])), width, gutter, gutter)...)
			} else if indent, mark, rest, ok := listItem(line); ok {
				if mark == "-" || mark == "*" || mark == "+" {
					mark = "•"
				}
				first := indent + ui.Paint(mark, "highlight", false) + " "
				out = append(out, wrapped(Inline(rest), width, first, repeat(" ", termtext.Cells(first)))...)
			} else {
				out = append(out, wrapped(Inline(line), width, "", "")...)
			}
		}
	}
	return out
}
