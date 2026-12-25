package statusline

import (
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/ui"
)

func eq[T any](t *testing.T, got, want T, what string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %#v, want %#v", what, got, want)
	}
}

func setup(t *testing.T) {
	t.Helper()
	oldHome, oldRoot, oldTerm := config.Home, config.Root, ui.Terminal
	home := filepath.Join(t.TempDir(), "home", ".g0lite")
	hook.Reset()
	resetForTest()
	config.ResetState()
	config.SetDirs(home, "")
	ui.Terminal = io.Discard
	t.Cleanup(func() {
		hook.Reset()
		resetForTest()
		config.ResetState()
		config.SetDirs(oldHome, oldRoot)
		ui.Terminal = oldTerm
	})
}

func registerSample() {
	RegisterItem("cwd", -5, func() Item { return Item{Text: "~ /work", Title: "Directory"} })
	RegisterItem("model", -4, func() Item { return Item{Text: "✻ opus", Title: "Model"} })
	RegisterItem("context", -3, func() Item { return Item{Text: "⊞ 0", Title: "Context"} })
	RegisterItem("cache", -1, func() Item { return Item{Text: "↺ 97%", Title: "Cache", Off: true} })
	RegisterItem("title", 0, func() Item { return Item{Text: "", Title: "Title"} })
}

func refresh() {
	hook.Do("extensions.input.refresh", nil, func(c *hook.Call) error { return nil })
}

func TestPackMatchesOriginal(t *testing.T) {
	eq(t, Pack([]string{"aaa", "bbb"}, 20), [][]string{{"aaa", "bbb"}}, "one row")
	eq(t, Pack([]string{"aaaa", "bbbbbbbb", "cc"}, 10), [][]string{{"aaaa", "cc"}, {"bbbbbbbb"}}, "short fills gap")
	eq(t, Pack([]string{"aaaaaaaaaaaaaa", "bb"}, 10), [][]string{{"aaaaaaaaaaaaaa"}, {"bb"}}, "wide has own row")
	eq(t, Pack(nil, 80), [][]string{}, "empty")
	eq(t, Pack([]string{"日本", "ab"}, 8), [][]string{{"日本", "ab"}}, "wide characters count cells")
	eq(t, Pack([]string{"日本", "ab"}, 7), [][]string{{"日本"}, {"ab"}}, "wide characters take two columns")
}

func TestLookStylesFirstCharacterAndTakesNoExtraCells(t *testing.T) {
	setup(t)
	got := Look("⊞ 0")
	want := "\x1b[" + ui.COLORS["highlight"] + "m⊞\x1b[39;" + inputbox.Style("hint") + "m 0\x1b[22m"
	eq(t, got, want, "look")
	eq(t, inputbox.Cells(got), inputbox.Cells("⊞ 0"), "color codes take no columns")
	eq(t, Look(""), "\x1b["+ui.COLORS["highlight"]+"m\x1b[39;"+inputbox.Style("hint")+"m\x1b[22m", "empty")
}

func TestItemsArrangedOrderAndOffFromConfig(t *testing.T) {
	setup(t)
	registerSample()
	avail := Items()
	eq(t, len(avail), 5, "item count")
	eq(t, avail["cwd"], Item{Text: "~ /work", Title: "Directory"}, "cwd item")
	eq(t, Arranged(avail), []string{"~ /work", "✻ opus", "⊞ 0"}, "default arrangement skips empty and off")
	on, off := ArrangedNames(avail)
	eq(t, on, []string{"cwd", "model", "context", "title"}, "default on")
	eq(t, off, []string{"cache"}, "default off")

	err := config.Save(map[string]any{"status": map[string]any{
		"order": []string{"nope", "context", "cwd"},
		"off":   []string{"ghost", "context", "model"},
	}}, true)
	if err != nil {
		t.Fatal(err)
	}
	on, off = ArrangedNames(avail)
	eq(t, on, []string{"cwd", "title"}, "saved order, off wins, unknown ignored")
	eq(t, off, []string{"context", "model", "cache"}, "saved off")
	eq(t, Arranged(avail), []string{"~ /work"}, "arranged texts")
}

func TestRawHookItemFollowsRegisteredItemsSortedByName(t *testing.T) {
	setup(t)
	registerSample()
	hook.After("extensions.statusline.items", 0, func(c *hook.Call) {
		m := c.Result.(map[string]Item)
		m["zeta"] = Item{Text: "z", Title: "Zeta"}
		m["alpha"] = Item{Text: "a", Title: "Alpha"}
	})
	avail := Items()
	if _, ok := avail["zeta"]; !ok {
		t.Fatal("raw hook item missing")
	}
	eq(t, Arranged(avail), []string{"~ /work", "✻ opus", "⊞ 0", "a", "z"}, "raw items follow registered, by name")
}

func TestRegisterRefreshBarAndAbove(t *testing.T) {
	setup(t)
	calls := 0
	RegisterItem("count", -6, func() Item { calls++; return Item{Text: "n", Title: "N"} })
	registerSample()
	Register()
	Register() // idempotent
	refresh()
	eq(t, calls, 1, "items asked once per refresh")
	eq(t, Bar(), []string{"n", "~ /work", "✻ opus", "⊞ 0"}, "bar texts")
	refresh()
	eq(t, calls, 2, "second refresh asks once more")

	wantRow := strings.Join([]string{
		Look("n"), Look("~ /work"), Look("✻ opus"), Look("⊞ 0"),
	}, "  ")
	eq(t, Above(&inputbox.Box{Width: 80}), []string{wantRow}, "one row")
	eq(t, Above(&inputbox.Box{}), []string{wantRow}, "default width")
	packed := Pack([]string{"n", "~ /work", "✻ opus", "⊞ 0"}, 10)
	rows := Above(&inputbox.Box{Width: 10})
	eq(t, len(rows), len(packed), "rows match pack")
	for i, row := range packed {
		styled := make([]string, len(row))
		for j, text := range row {
			styled[j] = Look(text)
		}
		eq(t, rows[i], strings.Join(styled, "  "), "row styled")
	}

	res, err := hook.Do("extensions.input.above", []any{&inputbox.Box{Width: 80}}, func(c *hook.Call) error {
		c.SetResult([]string{})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	rowsFromHook, ok := res.([]string)
	if !ok {
		t.Fatalf("above hook result type %T", res)
	}
	eq(t, rowsFromHook, []string{wantRow}, "above hook adds rows")
}

func TestAboveFillsBarOnFirstDraw(t *testing.T) {
	setup(t)
	registerSample()
	Register()
	if len(Bar()) != 0 {
		t.Fatalf("bar should start empty: %v", Bar())
	}
	res, err := hook.Do("extensions.input.above", []any{&inputbox.Box{Width: 80}}, func(c *hook.Call) error {
		c.SetResult([]string{})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, ok := res.([]string)
	if !ok || len(rows) != 1 || !strings.Contains(rows[0], "✻") || !strings.Contains(rows[0], "opus") {
		t.Fatalf("above on first draw = %#v", res)
	}
}

func TestDialogDraftChoicesAndMoves(t *testing.T) {
	setup(t)
	Register()
	RegisterItem("a", 0, func() Item { return Item{Text: "A", Title: "Alpha"} })
	RegisterItem("b", 0, func() Item { return Item{Text: "B", Title: "Beta"} })
	RegisterItem("c", 0, func() Item { return Item{Text: "C", Title: "Gamma"} })
	avail := Items()
	rows := []string{"a", "b", LINE, "c"}
	setDraft(rows)

	on, off := ArrangedNames(avail)
	eq(t, on, []string{"a", "b"}, "draft on")
	eq(t, off, []string{"c"}, "draft off")
	eq(t, Arranged(avail), []string{"A", "B"}, "draft texts")
	refresh()
	eq(t, Bar(), []string{"A", "B"}, "bar shows draft")

	dialog := dialogFor(rows, avail)
	eq(t, dialog.Label, "Status line: ← → move, Enter saves", "label")
	eq(t, len(dialog.Choices), 4, "choices")
	eq(t, dialog.Choices[0].Text, "Alpha  ‹ 1 ›", "first shown entry")
	eq(t, dialog.Choices[1].Text, "Beta   ‹ 2 ›", "padded title")
	line := "\x1b[" + inputbox.Style("hint") + "m off below ─\x1b[22m"
	eq(t, dialog.Choices[2].Text, line, "line entry")
	eq(t, dialog.Choices[3].Text, "Gamma", "off entry")
	eq(t, dialog.Picked(), 0, "initial pick")

	if !dialog.OnKey(dialog, "left") {
		t.Fatal("left should be taken")
	}
	eq(t, rows, []string{"a", "b", LINE, "c"}, "left on first does not move")
	eq(t, dialog.Picked(), 0, "pick unchanged")

	if !dialog.OnKey(dialog, "right") {
		t.Fatal("right should be taken")
	}
	eq(t, rows, []string{"b", "a", LINE, "c"}, "right swaps items")
	eq(t, dialog.Picked(), 1, "pick follows moved item")
	eq(t, dialog.Choices[0].Text, "Beta   ‹ 1 ›", "first entry after move")
	eq(t, dialog.Choices[1].Text, "Alpha  ‹ 2 ›", "second entry after move")
	eq(t, dialog.Choices[2].Text, line, "line stays second")
	eq(t, dialog.Choices[3].Text, "Gamma", "gamma still off")
	on, off = ArrangedNames(avail)
	eq(t, on, []string{"b", "a"}, "draft on after move")
	eq(t, off, []string{"c"}, "draft off after move")

	dialog.OnKey(dialog, "right")
	eq(t, rows, []string{"b", LINE, "a", "c"}, "crossing the line turns item off")
	eq(t, dialog.Picked(), 2, "pick follows across line")
	eq(t, dialog.Choices[1].Text, line, "line moved up")
	eq(t, dialog.Choices[2].Text, "Alpha", "alpha now off, no position")
	eq(t, dialog.Choices[3].Text, "Gamma", "gamma off")
	on, off = ArrangedNames(avail)
	eq(t, on, []string{"b"}, "on across line")
	eq(t, off, []string{"a", "c"}, "off across line")

	// Save the draft as Enter does, then clearing restores the saved arrangement.
	on, off = ArrangedNames(avail)
	if err := saveStatus(on, off); err != nil {
		t.Fatal(err)
	}
	clearDraft()
	on, off = ArrangedNames(avail)
	eq(t, on, []string{"b"}, "saved on")
	eq(t, off, []string{"a", "c"}, "saved off")
	eq(t, Arranged(avail), []string{"B"}, "saved texts")
	settings, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	status, _ := settings["status"].(map[string]any)
	eq(t, stringList(status["order"]), []string{"b"}, "saved order shape")
	eq(t, stringList(status["off"]), []string{"a", "c"}, "saved off shape")

	dialog.Text = "filter"
	if dialog.OnKey(dialog, "right") {
		t.Fatal("left and right move in the filter text while typing")
	}
	eq(t, rows, []string{"b", LINE, "a", "c"}, "no move while filtering")
}

func TestStatuslineCommandSavesReportsAndRejectsUnknown(t *testing.T) {
	setup(t)
	registerSample()
	Register()
	inputbox.SetAsking(false)
	var written []string
	hook.Before("core.ui.write", -100, func(c *hook.Call) {
		if len(c.Args) > 0 {
			if s, ok := c.Args[0].(string); ok {
				written = append(written, s)
			}
		}
		c.SetResult(nil)
	})

	code, err := runStatusline("cwd nope")
	if code != 1 || err == nil {
		t.Fatalf("unknown item: code=%d err=%v", code, err)
	}
	wantErr := "No status item nope. The items are: cwd model context cache title"
	if err.Error() != wantErr {
		t.Fatalf("unknown item error: got %q, want %q", err.Error(), wantErr)
	}
	on, _ := ArrangedNames(Items())
	eq(t, on, []string{"cwd", "model", "context", "title"}, "unknown item saves nothing")

	code, err = runStatusline("context cwd")
	if code != 0 || err != nil {
		t.Fatalf("named items: code=%d err=%v", code, err)
	}
	eq(t, written, []string{"context cwd  off: model cache title"}, "report")
	eq(t, Bar(), []string{"⊞ 0", "~ /work"}, "refresh after save updates bar")
	settings, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	status, _ := settings["status"].(map[string]any)
	eq(t, stringList(status["order"]), []string{"context", "cwd"}, "saved order")
	eq(t, stringList(status["off"]), []string{"model", "cache", "title"}, "saved off")
	disk, err := config.Read(filepath.Join(config.Closest(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	diskStatus, _ := disk["status"].(map[string]any)
	eq(t, stringList(diskStatus["order"]), []string{"context", "cwd"}, "persisted order")
	eq(t, stringList(diskStatus["off"]), []string{"model", "cache", "title"}, "persisted off")

	written = nil
	code, err = runStatusline("")
	if code != 0 || err != nil {
		t.Fatalf("report without args: code=%d err=%v", code, err)
	}
	eq(t, written, []string{"context cwd  off: model cache title"}, "report without args")

	written = nil
	code, err = runStatusline("cwd model context cache title")
	if code != 0 || err != nil {
		t.Fatalf("all items: code=%d err=%v", code, err)
	}
	eq(t, written, []string{"cwd model context cache title"}, "no off suffix when nothing is off")
	code, err = runStatusline("")
	if code != 0 || err != nil {
		t.Fatalf("report all: code=%d err=%v", code, err)
	}
	eq(t, written, []string{"cwd model context cache title", "cwd model context cache title"}, "report all texts")
}
