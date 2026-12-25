package tips

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/plugin"
	"github.com/k1lgor/g0lite/internal/ui"
)

func setup(t *testing.T) (root, home string) {
	t.Helper()
	oldHome, oldRoot := config.Home, config.Root
	oldLoaded := append([]plugin.Plugin(nil), plugin.Loaded...)
	home = filepath.Join(t.TempDir(), "home", ".g0lite")
	root = t.TempDir()
	hook.Reset()
	resetForTest()
	config.ResetState()
	config.SetDirs(home, root)
	plugin.SetLoaded(nil)
	t.Cleanup(func() {
		hook.Reset()
		resetForTest()
		config.ResetState()
		config.SetDirs(oldHome, oldRoot)
		plugin.SetLoaded(oldLoaded)
	})
	return root, home
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTipsGatherOrderCollapseAndDedupe(t *testing.T) {
	root, _ := setup(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	closest := filepath.Join(config.Personal(cwd), "tips.txt")
	writeFile(t, closest, "Closest tip\n")
	writeFile(t, filepath.Join(root, "tips.txt"), "  Alpha   tip\nBeta\t tip\n\nAlpha tip\nGamma\n   \n")
	pluginDir := t.TempDir()
	writeFile(t, filepath.Join(pluginDir, "tips.txt"), "Plugin tip\nBeta tip\n")
	plugin.SetLoaded([]plugin.Plugin{{Name: "someone/extra", Path: pluginDir}})

	got := Tips()
	want := []string{"Closest tip", "Alpha tip", "Beta tip", "Gamma", "Plugin tip"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Tips() = %#v, want %#v", got, want)
	}
}

func TestTipsCachedUntilReset(t *testing.T) {
	root, _ := setup(t)
	file := filepath.Join(root, "tips.txt")
	writeFile(t, file, "One\n")
	if got := Tips(); !reflect.DeepEqual(got, []string{"One"}) {
		t.Fatalf("Tips() = %#v, want [One]", got)
	}
	writeFile(t, file, "Two\n")
	if got := Tips(); !reflect.DeepEqual(got, []string{"One"}) {
		t.Fatalf("cached Tips() = %#v, want [One]", got)
	}
	Reset()
	if got := Tips(); !reflect.DeepEqual(got, []string{"Two"}) {
		t.Fatalf("Tips() after Reset = %#v, want [Two]", got)
	}
}

func TestTipsCommand(t *testing.T) {
	setup(t)
	Register()
	Register()
	cmd, ok := command.Find("tips")
	if !ok || cmd.Description != "List all tips" {
		t.Fatalf("tips command = %#v, %v", cmd, ok)
	}
	writes := []string{}
	hook.Before("core.ui.write", -1000, func(c *hook.Call) {
		if s, ok := c.Args[0].(string); ok {
			writes = append(writes, s)
		}
		c.SetResult(nil)
	})
	// Register called after the setup Reset; write the file and reset the cache.
	root := config.Root
	writeFile(t, filepath.Join(root, "tips.txt"), "One\nTwo\n")
	Reset()
	code, err := command.Run("tips")
	if err != nil || code != 0 {
		t.Fatalf("command.Run(tips) = %d, %v", code, err)
	}
	if len(writes) != 1 || writes[0] != "One\nTwo" {
		t.Fatalf("writes = %#v, want One\\nTwo", writes)
	}

	writes = nil
	if err := os.Remove(filepath.Join(root, "tips.txt")); err != nil {
		t.Fatal(err)
	}
	Reset()
	if code, err := command.Run("tips"); err != nil || code != 0 {
		t.Fatalf("command.Run(tips) empty = %d, %v", code, err)
	}
	if len(writes) != 1 || writes[0] != "No tips" {
		t.Fatalf("writes = %#v, want No tips", writes)
	}
}

func TestWrapText(t *testing.T) {
	cases := []struct {
		name  string
		text  string
		width int
		want  []string
	}{
		{"words", "Tip: hello world", 10, []string{"Tip: hello", "world"}},
		{"long word splits", "Tip: abcdefghijklmnop", 8, []string{"Tip:", "abcdefgh", "ijklmnop"}},
		{"last chunk joins next word", "abcdefg hi", 5, []string{"abcde", "fg hi"}},
		{"wide cells", "日本 語", 6, []string{"日本", "語"}},
		{"wide cells fit", "日本 語", 7, []string{"日本 語"}},
		{"whitespace collapsed", "one  two\tthree", 20, []string{"one two three"}},
		{"empty", "   ", 10, nil},
		{"zero width clamps", "ab cd", 0, []string{"a", "b", "c", "d"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := wrapText(tc.text, tc.width)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("wrapText(%q, %d) = %#v, want %#v", tc.text, tc.width, got, tc.want)
			}
		})
	}
}

func TestRowsAtSelectsByTimeAndWrapsToTwoRows(t *testing.T) {
	root, _ := setup(t)
	writeFile(t, filepath.Join(root, "tips.txt"), "First tip\nThis is a much longer second tip that wraps onto more rows\n")
	rows := []string{"working"}
	got := rowsAt(rows, 40, time.Unix(0, 0))
	want := []string{"working", ui.Paint(" └ Tip: First tip", "muted", false)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rowsAt t=0 = %#v, want %#v", got, want)
	}
	if len(rows) != 1 {
		t.Fatalf("input rows modified: %#v", rows)
	}

	// time.Unix(10,0)/10 % 2 == 1: the long second tip; width 20 wraps at 17.
	got = rowsAt([]string{"working"}, 20, time.Unix(10, 0))
	want = []string{
		"working",
		ui.Paint(" └ Tip: This is a", "muted", false),
		ui.Paint("   much longer", "muted", false),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rowsAt t=10 = %#v, want %#v", got, want)
	}

	// Very narrow width gives more than two wrapped rows; only two are added.
	got = rowsAt([]string{"working"}, 5, time.Unix(10, 0))
	if len(got) != 3 {
		t.Fatalf("narrow rowsAt = %#v, want input row plus two tip rows", got)
	}
	if !strings.HasPrefix(got[1], " └ ") || !strings.HasPrefix(got[2], "   ") {
		t.Fatalf("leads = %q, %q", got[1], got[2])
	}

	// time.Unix(20,0)/10 % 2 == 0 again.
	got = rowsAt([]string{"working"}, 40, time.Unix(20, 0))
	if got[1] != ui.Paint(" └ Tip: First tip", "muted", false) {
		t.Fatalf("t=20 selected %q", got[1])
	}
}

func TestRowsAtWithoutTipsOrRows(t *testing.T) {
	setup(t)
	rows := []string{"working"}
	if got := rowsAt(rows, 40, time.Unix(0, 0)); !reflect.DeepEqual(got, rows) {
		t.Fatalf("no tips = %#v, want unchanged %#v", got, rows)
	}
	root := config.Root
	writeFile(t, filepath.Join(root, "tips.txt"), "Only tip\n")
	Reset()
	if got := rowsAt(nil, 40, time.Unix(0, 0)); len(got) != 0 {
		t.Fatalf("empty rows = %#v, want empty", got)
	}
}

func TestRowsHookAndHookRegistration(t *testing.T) {
	root, _ := setup(t)
	writeFile(t, filepath.Join(root, "tips.txt"), "Only tip\n")
	Reset()
	got := RowsHook([]string{"row"}, 40)
	want := []string{"row", ui.Paint(" └ Tip: Only tip", "muted", false)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RowsHook = %#v, want %#v", got, want)
	}
	if got := RowsHook(nil, 40); len(got) != 0 {
		t.Fatalf("RowsHook(nil) = %#v, want empty", got)
	}

	Register()
	Register()
	res, err := hook.Do("extensions.progress.rows", []any{40}, func(c *hook.Call) error {
		c.SetResult([]string{"row"})
		return nil
	})
	if err != nil {
		t.Fatalf("rows hook: %v", err)
	}
	if rows, ok := res.([]string); !ok || !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows hook result = %#v, want %#v", res, want)
	}

	res, err = hook.Do("extensions.progress.rows", []any{40}, func(c *hook.Call) error {
		c.SetResult([]string{})
		return nil
	})
	if err != nil {
		t.Fatalf("rows hook empty: %v", err)
	}
	if rows, ok := res.([]string); !ok || len(rows) != 0 {
		t.Fatalf("empty rows hook result = %#v, want empty", res)
	}

	boom := errors.New("boom")
	res, err = hook.Do("extensions.progress.rows", []any{40}, func(c *hook.Call) error {
		c.SetResult([]string{"row"})
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if rows, ok := res.([]string); !ok || !reflect.DeepEqual(rows, []string{"row"}) {
		t.Fatalf("failed hook changed rows to %#v", res)
	}
}
