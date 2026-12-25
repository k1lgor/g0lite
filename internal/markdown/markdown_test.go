package markdown

import (
	"reflect"
	"strings"
	"testing"

	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/termtext"
	"github.com/k1lgor/g0lite/internal/ui"
)

// forceTTY makes ui.Paint emit SGR codes as on a terminal.
func forceTTY(t *testing.T) {
	t.Helper()
	hook.Reset()
	hook.Before("core.ui.paint", 0, func(c *hook.Call) {
		text, _ := c.Args[0].(string)
		color, _ := c.Args[1].(string)
		bold, _ := c.Args[2].(bool)
		code, ok := ui.COLORS[color]
		if !ok {
			code = color
		}
		prefix := ""
		if bold {
			prefix = "1;"
		}
		c.SetResult("\x1b[" + prefix + code + "m" + text + "\x1b[0m")
	})
	t.Cleanup(hook.Reset)
}

// forcePlain makes ui.Paint return text plain, whatever stdout is.
func forcePlain(t *testing.T) {
	t.Helper()
	hook.Reset()
	hook.Before("core.ui.paint", 0, func(c *hook.Call) {
		c.SetResult(c.Args[0])
	})
	t.Cleanup(hook.Reset)
}

func style(text, color string, bold bool) string {
	code, ok := ui.COLORS[color]
	if !ok {
		code = color
	}
	prefix := ""
	if bold {
		prefix = "1;"
	}
	return "\x1b[" + prefix + code + "m" + text + "\x1b[0m"
}

func check(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestRenderBlocks(t *testing.T) {
	forcePlain(t)
	text := "# Title\n**bold** and `code`, a_b stays\n- one two three\n```\nx = 1\n```\n| A | B |\n|---|---|\n| 1 | long words here |"
	check(t, Render(text, 40), []string{
		"Title", "bold and code, a_b stays", "• one two three", "", "  x = 1", "", "A  B", "━  ━━━━━━━━━━━━━━━", "1  long words here",
	})

	apart := []string{"a", "", "  x", "", "b", "", "A", "━", "1", "", "c"} // one empty row around a block, added or as written
	for _, text := range []string{
		"a\n```\nx\n```\nb\n| A |\n|---|\n| 1 |\nc",
		"a\n\n```\nx\n```\n\nb\n\n| A |\n|---|\n| 1 |\n\nc",
	} {
		check(t, Render(text, 40), apart)
	}

	check(t, Render("- one two three", 10), []string{"• one two", "  three"})
	narrow := Render("| Name | Words |\n|---|---|\n| first | "+strings.Repeat("word ", 6)+"|", 15)
	if len(narrow) != 7 {
		t.Fatalf("narrow table has %d rows: %q", len(narrow), narrow)
	}
	check(t, narrow[:3], []string{"Name   first", "Words  word", "       word"})
	for _, row := range narrow {
		if termtext.Cells(row) > 15 {
			t.Fatalf("row %q is wider than 15", row)
		}
	}
	check(t, narrow[3:], []string{
		"       word", "       word", "       word", "       word",
	})

	check(t, Render("", 40), []string{""})
	check(t, Render("a\n", 40), []string{"a", ""})
}

func TestRenderCodeBlock(t *testing.T) {
	forcePlain(t)
	check(t, Render("```\nx = 1\n```", 40), []string{"  x = 1"})
	check(t, Render("a\n```\nx = 1\n```\nb", 40), []string{"a", "", "  x = 1", "", "b"})
	check(t, Render("  ```\n  x\n  ```", 40), []string{"    x"}) // fence found after white space, code kept as written
	check(t, Render("```\na\nb", 40), []string{"  a", "  b"})    // no closing fence: the rest is code
	check(t, Render("```\nabcdefghij\n```", 6), []string{"  abcd", "  efgh", "  ij"})
	check(t, Render("```\na  \n```", 40), []string{"  a"})

	hook.Reset()
	forceTTY(t)
	bar := style(" ", "bar", false) + " "
	check(t, Render("```\nx = 1\n```", 40), []string{bar + "x = 1"})
}

func TestRenderStyledBlocks(t *testing.T) {
	forceTTY(t)
	check(t, Render("# Title", 40), []string{style("Title", "highlight", true)})
	check(t, Render("# Two Words", 40), []string{style("Two", "highlight", true) + " " + style("Words", "highlight", true)})
	check(t, Render("###### Six", 40), []string{style("Six", "highlight", true)})
	check(t, Render("# **Bold** `x`", 40), []string{style("Bold", "highlight", true) + " " + style("x", "highlight", true)})
	check(t, Render("####### Seven", 40), []string{"####### Seven"})
	check(t, Render("#NoSpace", 40), []string{"#NoSpace"})
	check(t, Render("# ", 40), []string{""})

	check(t, Render("---", 10), []string{style(strings.Repeat("─", 10), "muted", false)})
	check(t, Render("***", 100), []string{style(strings.Repeat("─", 40), "muted", false)})
	check(t, Render("- - -", 8), []string{style(strings.Repeat("─", 8), "muted", false)})
	check(t, Render("___", 8), []string{style(strings.Repeat("─", 8), "muted", false)})
	check(t, Render("--", 8), []string{"--"})
	check(t, Render("-*-", 8), []string{"-*-"})

	gutter := style("│ ", "muted", false)
	check(t, Render("> hello world", 40), []string{gutter + "hello world"})
	check(t, Render("> one two three", 10), []string{gutter + "one two", gutter + "three"})
	check(t, Render("> **bold** text", 40), []string{gutter + style("bold", "primary", true) + " text"})

	bullet := style("•", "highlight", false) + " "
	check(t, Render("- one two three", 10), []string{bullet + "one two", "  three"})
	check(t, Render("* star", 40), []string{bullet + "star"})
	check(t, Render("+ plus", 40), []string{bullet + "plus"})
	check(t, Render("  * nested item", 40), []string{"  " + bullet + "nested item"})
	check(t, Render("1. one", 40), []string{style("1.", "highlight", false) + " one"})
	check(t, Render("10) alpha beta gamma", 12), []string{
		style("10)", "highlight", false) + " alpha", "    beta", "    gamma",
	})
}

func TestRenderTables(t *testing.T) {
	forcePlain(t)
	// Columns give way to fit: [4, 14], cells wrap and thin lines separate rows.
	text := "| Head | Note |\n|------|------|\n| one | alpha beta gamma delta |\n| two | x |"
	check(t, Render(text, 20), []string{
		"Head  Note",
		"━━━━  " + strings.Repeat("━", 14),
		"one   alpha beta",
		"      gamma delta",
		"────  " + strings.Repeat("─", 14),
		"two   x",
	})
	// A table that fits has no thin lines, even when one column is short.
	check(t, Render("| A | B |\n|---|---|\n| 1 | short |", 40), []string{
		"A  B", "━  ━━━━━", "1  short",
	})
	// Missing cells are padded, extra cells dropped.
	check(t, Render("| A | B |\n|---|---|\n| 1 |\n| 2 | x | extra |", 40), []string{
		"A  B", "━  ━", "1", "2  x",
	})
	// Header alone loses its trailing rule, as the last separator.
	check(t, Render("| A |\n|---|", 40), []string{"A"})
	// Table found after white space.
	check(t, Render("  | A |\n  |---|\n  | 1 |", 40), []string{"A", "━", "1"})

	hook.Reset()
	forceTTY(t)
	check(t, Render("| Head | Note |\n|---|---|\n| one | alpha beta gamma delta |\n| two | x |", 20), []string{
		style("Head", "highlight", true) + "  " + style("Note", "highlight", true),
		style("━━━━  "+strings.Repeat("━", 14), "rule", false),
		"one   alpha beta",
		"      gamma delta",
		style("────  "+strings.Repeat("─", 14), "rule", false),
		"two   x",
	})
	// Still too narrow: every cell beside the head of its column, a line between records.
	check(t, Render("| Name | Words |\n|---|---|\n| first | "+strings.Repeat("word ", 6)+"|", 15), []string{
		style("Name", "highlight", true) + "   first",
		style("Words", "highlight", true) + "  word",
		"       word",
		"       word",
		"       word",
		"       word",
		"       word",
	})
}

func TestInline(t *testing.T) {
	forceTTY(t)
	plainCases := map[string]string{
		"":                        "",
		"nothing to style":        "nothing to style",
		"a_b stays":               "a_b stays",
		"a*b*c":                   "a*b*c",
		"2 * 3 * 4":               "2 * 3 * 4",
		"`open":                   "`open",
		"**open":                  "**open",
		"__open":                  "__open",
		"*open":                   "*open",
		"[a](b":                   "[a](b",
		"[a](b c)":                "[a](b c)",
		"[](":                     "[](",
		"a < b & c > d":           "a < b & c > d",
		`"quoted" <script> & 'x'`: `"quoted" <script> & 'x'`,
		"``":                      "``",
	}
	for in, want := range plainCases {
		if got := Inline(in); got != want {
			t.Errorf("Inline(%q) = %q, want %q", in, got, want)
		}
	}
	cases := []struct{ in, want string }{
		{"`code`", style("code", "highlight", false)},
		{"`a b`", style("a", "highlight", false) + " " + style("b", "highlight", false)},
		{"**bold**", style("bold", "primary", true)},
		{"__bold__", style("bold", "primary", true)},
		{"**two words**", style("two", "primary", true) + " " + style("words", "primary", true)},
		{"*it*", style("it", "3", false)},
		{"_it_", style("it", "3", false)},
		{"*two words*", style("two", "3", false) + " " + style("words", "3", false)},
		{"[label](https://x.y)", "label " + style("(https://x.y)", "muted", false)},
		{"see [docs](http://a) now", "see docs " + style("(http://a)", "muted", false) + " now"},
		// styles inside one another are not followed
		{"`**x**`", style("**x**", "highlight", false)},
		{"**`x`**", style("`x`", "primary", true)},
		{"**_x_**", style("_x_", "primary", true)},
		{"***both***", style("*both", "primary", true) + "*"},
		{"``x`", "`" + style("x", "highlight", false)},
		{
			"x **b** y *i* z `c` [l](u)",
			"x " + style("b", "primary", true) + " y " + style("i", "3", false) + " z " +
				style("c", "highlight", false) + " l " + style("(u)", "muted", false),
		},
		{
			"**a** and **b**",
			style("a", "primary", true) + " and " + style("b", "primary", true),
		},
	}
	for _, tc := range cases {
		if got := Inline(tc.in); got != tc.want {
			t.Errorf("Inline(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestInlinePlain(t *testing.T) {
	forcePlain(t)
	cases := []struct{ in, want string }{
		{"# not inline", "# not inline"},
		{"**bold** and `code`, a_b stays", "bold and code, a_b stays"},
		{"[a](b)", "a (b)"},
		{"*a _b_ c*", "a _b c*"}, // the style is not followed inside another
		{"_a *b* c_", "a *b c_"},
		{"*a**b*", "a*b*"},
		{"__a_b__", "a_b"},
	}
	for _, tc := range cases {
		if got := Inline(tc.in); got != tc.want {
			t.Errorf("Inline(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	check(t, Render("a < b & c > d \"quoted\" <script>", 40), []string{"a < b & c > d \"quoted\" <script>"})
}

func TestRenderWidths(t *testing.T) {
	forceTTY(t)
	texts := []string{
		"# Heading with a long title that keeps going\n\nSome paragraph with **bold words** and `code here` and [a link](https://example.com/path).\n\n- first item that is quite long and keeps going on and on\n12) numbered item\n> quoted line that is also long enough to wrap\n---\n```\ncode line with words and averyveryverylongwordthatbreaks\n```",
		"| A | B |\n|---|---|\n| alpha | some longer text in a cell with words |\n| beta | short |\n\nafter the table",
		"> quote\n> second line\n\n# Title\n\nparagraph text with words and averyveryverylongwordthatbreaks",
	}
	widths := []int{6, 8, 10, 14, 20, 30, 40, 80}
	for _, text := range texts {
		for _, width := range widths {
			rows := Render(text, width)
			if len(rows) == 0 {
				t.Fatalf("width %d: no rows", width)
			}
			for _, row := range rows {
				if termtext.Cells(row) > width {
					t.Errorf("width %d: row %q is %d cells wide", width, row, termtext.Cells(row))
				}
			}
		}
	}
}

func TestRegister(t *testing.T) {
	forcePlain(t)
	Register()
	Register() // idempotent
	rows := func(args ...any) (any, int) {
		calls := 0
		res, err := hook.Do("extensions.input.layout", args, func(c *hook.Call) error {
			calls++
			c.SetResult([]string{"original"})
			return nil
		})
		if err != nil {
			t.Fatalf("hook.Do: %v", err)
		}
		return res, calls
	}
	res, calls := rows("# Hi\n**x**", 40, "md")
	if calls != 0 {
		t.Fatalf("original called %d times for mark md", calls)
	}
	got, ok := res.([]string)
	if !ok {
		t.Fatalf("result is %T, want []string", res)
	}
	check(t, got, []string{"Hi", "x"})

	for _, args := range [][]any{
		{"# Hi", 40},
		{"# Hi", 40, ""},
		{"# Hi", 40, "other"},
		{"# Hi", 40, "md", "extra"},
		{"# Hi", "40", "md"},
		{42, 40, "md"},
	} {
		if _, calls := rows(args...); calls != 1 {
			t.Errorf("args %#v: original called %d times, want 1", args, calls)
		}
	}
	check(t, Laid("**x**", 10), []string{"x"})
}
