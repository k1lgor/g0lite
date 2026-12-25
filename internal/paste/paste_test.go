package paste

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/ui"
)

var fakeClipboard []byte

func TestMain(m *testing.M) {
	hook.Reset()
	Reset()
	Register()
	hook.Before("extensions.paste.clipboard_image", -100, func(c *hook.Call) {
		if fakeClipboard != nil {
			c.SetResult(fakeClipboard)
		}
	})
	os.Exit(m.Run())
}

func eq(t *testing.T, got, want any, what string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %#v, want %#v", what, got, want)
	}
}

func setupPaste(t *testing.T) {
	t.Helper()
	oldHome, oldRoot, oldTerm := config.Home, config.Root, ui.Terminal
	home := filepath.Join(t.TempDir(), "home", ".g0lite")
	config.SetDirs(home, "")
	config.ResetState()
	chat.Reset()
	ui.Terminal = io.Discard
	Reset()
	fakeClipboard = nil
	t.Cleanup(func() {
		Reset()
		fakeClipboard = nil
		chat.Reset()
		config.ResetState()
		config.SetDirs(oldHome, oldRoot)
		ui.Terminal = oldTerm
	})
}

func TestMarkNumbersDistinctPastesAndReusesSameMarker(t *testing.T) {
	setupPaste(t)
	long := strings.Repeat("x", 3000)
	other := strings.Repeat("y", 3000)
	m1 := Mark(long)
	eq(t, m1, "[Pasted 2kb]", "first text marker")
	eq(t, Mark(long), m1, "same text gets same marker")
	eq(t, Mark(other), "[Pasted 2kb #2]", "second distinct text of same size")
	eq(t, Mark(other), "[Pasted 2kb #2]", "second text reuses its marker")
	eq(t, Mark(long), m1, "first text reuses its marker after another paste")

	Reset()
	eq(t, Mark("hi"), "[Pasted 1kb]", "short text is at least 1kb")
	Reset()
	eq(t, Mark(strings.Repeat("é", 1100)), "[Pasted 2kb]", "size counts UTF-8 bytes")
	Reset()
	eq(t, Mark(strings.Repeat("x", 1024)), "[Pasted 1kb]", "1024 bytes is 1kb")
	eq(t, Mark(strings.Repeat("x", 1025)), "[Pasted 1kb #2]", "1025 bytes is still 1kb")
	Reset()
	eq(t, Mark(strings.Repeat("x", 2048)), "[Pasted 2kb]", "2048 bytes is 2kb")
	eq(t, Mark(nil), "", "unsupported paste type")

	Reset()
	path1, path2 := filepath.Join("dir", "1.png"), filepath.Join("dir", "2.png")
	eq(t, Mark(Image(path1)), "[Image]", "first image")
	eq(t, Mark(Image(path1)), "[Image]", "same image same marker")
	eq(t, Mark(Image(path2)), "[Image #2]", "second image")
	eq(t, Mark(Path(path1)), "[Image]", "Path alias")
	eq(t, Mark(path1), "[Pasted 1kb]", "plain string is text, even if it looks like a path")
}

func TestMarkerCollapsesOnlyLongText(t *testing.T) {
	setupPaste(t)
	eq(t, Marker("short"), "short", "short unchanged")
	line := strings.Repeat("a", 1000)
	eq(t, Marker(line), line, "1000 characters unchanged")
	exactLines := strings.Repeat("a\n", 10) + "a"
	eq(t, Marker(exactLines), exactLines, "10 line breaks unchanged")
	long := strings.Repeat("x", 1001)
	eq(t, Marker(long), "[Pasted 1kb]", "more than 1000 characters collapses")
	eq(t, Expand("[Pasted 1kb]"), long, "collapsed text expands")
	Reset()
	lines := strings.Repeat("a\n", 11)
	eq(t, Marker(lines), "[Pasted 1kb]", "more than 10 line breaks collapses")
	eq(t, Expand("[Pasted 1kb]"), lines, "collapsed lines expand")
}

func TestPictureBase64DataURL(t *testing.T) {
	got := Picture("image/png", []byte("\x89PNG"))
	want := map[string]any{
		"type": "image_url",
		"image_url": map[string]any{
			"url": "data:image/png;base64,iVBORw==",
		},
	}
	eq(t, got, want, "picture part")
	got = Picture("image/jpeg", []byte{1, 2, 3})
	eq(t, got["image_url"].(map[string]any)["url"], "data:image/jpeg;base64,AQID", "other media")
}

func TestExpandTextInPlace(t *testing.T) {
	setupPaste(t)
	long := strings.Repeat("x", 3000)
	marker := Mark(long)
	got := Expand("see " + marker + " now")
	eq(t, got, "see "+long+" now", "text paste inline")
	eq(t, Expand("plain text"), "plain text", "no marker")
	eq(t, Expand("[Image #9]"), "[Image #9]", "unknown marker stays text")
	eq(t, Expand(""), "", "empty")

	Reset()
	hello := Mark("hello")
	eq(t, hello, "[Pasted 1kb]", "direct mark")
	eq(t, Expand("a "+hello+" b"), "a hello b", "known text marker")
	eq(t, Expand(hello+hello), "hellohello", "text marker twice stays string")
}

func TestExpandImageMarkerSendsPictureOnceAndKeepsTextApart(t *testing.T) {
	setupPaste(t)
	dir := t.TempDir()
	path1 := filepath.Join(dir, "1.png")
	path2 := filepath.Join(dir, "2.png")
	png1 := []byte("\x89PNG\r\n\x1a\nONE")
	png2 := []byte("\x89PNG\r\n\x1a\nTWO")
	if err := os.WriteFile(path1, png1, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path2, png2, 0o644); err != nil {
		t.Fatal(err)
	}
	m1 := Mark(Image(path1))
	m2 := Mark(Image(path2))

	got := Expand("[Image] and again [Image]")
	eq(t, got.([]map[string]any), []map[string]any{
		{"type": "text", "text": "[Image " + path1 + "]"},
		Picture("image/png", png1),
		{"type": "text", "text": " and again [Image " + path1 + "]"},
	}, "same image sent once, text continues in own part")

	got = Expand("see " + m1 + " and again " + m1)
	eq(t, got.([]map[string]any), []map[string]any{
		{"type": "text", "text": "see [Image " + path1 + "]"},
		Picture("image/png", png1),
		{"type": "text", "text": " and again [Image " + path1 + "]"},
	}, "same image behind first marker")

	got = Expand(m1 + " " + m2)
	eq(t, got.([]map[string]any), []map[string]any{
		{"type": "text", "text": "[Image " + path1 + "]"},
		Picture("image/png", png1),
		{"type": "text", "text": " [Image " + path2 + "]"},
		Picture("image/png", png2),
	}, "two images told apart")

	got = Expand(m1)
	eq(t, got.([]map[string]any), []map[string]any{
		{"type": "text", "text": "[Image " + path1 + "]"},
		Picture("image/png", png1),
	}, "marker only")

	// Missing file leaves the marker text without a picture part.
	Reset()
	missing := filepath.Join(dir, "missing.png")
	mm := Mark(Image(missing))
	eq(t, Expand("x "+mm+" y"), "x [Image "+missing+"] y", "unreadable image keeps marker text")
}

func TestAgentContentHookExpands(t *testing.T) {
	setupPaste(t)
	long := strings.Repeat("x", 3000)
	marker := Mark(long)

	res, err := hook.Do("extensions.agent.content", []any{"a " + marker}, func(c *hook.Call) error {
		c.SetResult("a " + marker)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, res, "a "+long, "expands call.Result string")

	res, err = hook.Do("extensions.agent.content", []any{"a " + marker}, func(c *hook.Call) error {
		return nil // no result: after hook reads Args[0]
	})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, res, "a "+long, "expands Args[0] when Result is nil")

	Reset()
	dir := t.TempDir()
	path := filepath.Join(dir, "shot.png")
	png := []byte("\x89PNG\r\n\x1a\nSHOT")
	if err := os.WriteFile(path, png, 0o644); err != nil {
		t.Fatal(err)
	}
	img := Mark(Image(path))
	res, err = hook.Do("extensions.agent.content", []any{img + " and again " + img}, func(c *hook.Call) error {
		c.SetResult(img + " and again " + img)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, res.([]map[string]any), []map[string]any{
		{"type": "text", "text": "[Image " + path + "]"},
		Picture("image/png", png),
		{"type": "text", "text": " and again [Image " + path + "]"},
	}, "content parts returned as []map[string]any")
}

func TestCollapseOnInsert(t *testing.T) {
	setupPaste(t)
	long := strings.Repeat("z", 3000)
	box := &inputbox.Box{}
	inputbox.Insert(box, long)
	eq(t, box.Text, "[Pasted 2kb]", "long insert collapsed")
	eq(t, Expand(box.Text), long, "marker expands back")

	Reset()
	lineBox := &inputbox.Box{}
	inputbox.Insert(lineBox, strings.Repeat("a\n", 11))
	eq(t, lineBox.Text, "[Pasted 1kb]", "many lines collapsed")
	eq(t, Expand(lineBox.Text), strings.Repeat("a\n", 11), "lines expand back")

	Reset()
	short := strings.Repeat("a", 1000)
	shortBox := &inputbox.Box{}
	inputbox.Insert(shortBox, short)
	eq(t, shortBox.Text, short, "1000 characters stay text")

	Reset()
	dialog := &inputbox.Box{Label: "Name"}
	inputbox.Insert(dialog, long)
	eq(t, dialog.Text, long, "dialog keeps pasted text as is")
}

func TestRemoveWholeMarkerBehindAndAhead(t *testing.T) {
	setupPaste(t)
	long := strings.Repeat("x", 3000)
	box := &inputbox.Box{}
	inputbox.Insert(box, "héllo ")
	inputbox.Insert(box, long)
	eq(t, box.Text, "héllo [Pasted 2kb]", "marker inserted after unicode text")
	inputbox.Press(box, "backspace")
	eq(t, box.Text, "héllo ", "backspace removes whole marker")
	eq(t, box.Cursor, 6, "cursor behind remaining text")

	box = &inputbox.Box{}
	inputbox.Insert(box, "see ")
	inputbox.Insert(box, long)
	inputbox.Insert(box, " now")
	eq(t, box.Text, "see [Pasted 2kb] now", "marker with text around")
	box.Cursor = 4
	inputbox.Press(box, "delete")
	eq(t, box.Text, "see  now", "delete removes whole marker ahead")
	eq(t, box.Cursor, 4, "cursor stays at marker start")

	box = &inputbox.Box{}
	inputbox.Insert(box, "see ")
	inputbox.Insert(box, long)
	box.Cursor = 4
	inputbox.Press(box, "backspace")
	eq(t, box.Text, "see[Pasted 2kb]", "backspace behind marker start removes one char")

	box = &inputbox.Box{}
	inputbox.Insert(box, "x")
	inputbox.Insert(box, long)
	anchor := 0
	box.Anchor = &anchor
	if removeHandler(box, "backspace") {
		t.Fatal("handler must not act with a selection")
	}
	eq(t, box.Text, "x[Pasted 2kb]", "selection leaves marker for the box")

	box = &inputbox.Box{}
	inputbox.Insert(box, "x [Image #9]")
	inputbox.Press(box, "backspace")
	eq(t, box.Text, "x [Image #9", "unknown marker deletes one character")
}

func TestUploadWritesNumberedPNGsInChatUploads(t *testing.T) {
	setupPaste(t)
	png := []byte("\x89PNG\r\n\x1a\nDATA")
	if _, err := Upload(png); err == nil {
		t.Fatal("Upload without a chat should fail")
	}
	if _, err := chat.New(""); err != nil {
		t.Fatal(err)
	}
	first, err := Upload(png)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, filepath.Base(first), "1.png", "first upload name")
	eq(t, first, filepath.Join(chat.Dir(), "uploads", "1.png"), "upload path")
	data, err := os.ReadFile(first)
	if err != nil || !bytes.Equal(data, png) {
		t.Fatalf("first upload bytes: %v %q", err, data)
	}
	other := []byte("\x89PNG-other")
	second, err := Upload(other)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, filepath.Base(second), "2.png", "second upload name")
	data, err = os.ReadFile(second)
	if err != nil || !bytes.Equal(data, other) {
		t.Fatalf("second upload bytes: %v %q", err, data)
	}
}

func TestPasteKeyTakesClipboardImageInSessionInput(t *testing.T) {
	setupPaste(t)
	if _, err := chat.New(""); err != nil {
		t.Fatal(err)
	}
	png := []byte("\x89PNG\r\n\x1a\nSHOT")
	fakeClipboard = png
	box := &inputbox.Box{}
	inputbox.Insert(box, "see ")
	inputbox.Press(box, "paste")
	eq(t, box.Text, "see [Image]", "first pasted image")
	first := filepath.Join(chat.Dir(), "uploads", "1.png")
	data, err := os.ReadFile(first)
	if err != nil || !bytes.Equal(data, png) {
		t.Fatalf("uploaded image: %v %q", err, data)
	}
	inputbox.Press(box, "paste")
	eq(t, box.Text, "see [Image][Image #2]", "second pasted image numbered")
	if _, err := os.Stat(filepath.Join(chat.Dir(), "uploads", "2.png")); err != nil {
		t.Fatalf("second upload missing: %v", err)
	}

	dialog := &inputbox.Box{Label: "Name"}
	inputbox.Press(dialog, "paste")
	eq(t, dialog.Text, "", "dialog paste takes no image")
	if _, err := os.Stat(filepath.Join(chat.Dir(), "uploads", "3.png")); err == nil {
		t.Fatal("dialog paste must not upload")
	}

	fakeClipboard = []byte{}
	empty := &inputbox.Box{}
	inputbox.Press(empty, "paste")
	eq(t, empty.Text, "", "no clipboard image inserts nothing")

	eq(t, box.Text, "see [Image][Image #2]", "box unchanged by later keys")
	if got := ClipboardImage(context.Background()); len(got) != 0 {
		t.Fatalf("hook override for empty clipboard: %q", got)
	}
	fakeClipboard = png
	eq(t, ClipboardImage(context.Background()), png, "hook override for clipboard image")
}

func TestClipboardCommandsAndBase64Decoding(t *testing.T) {
	dir := t.TempDir()
	pngPath := filepath.Join(dir, "clip.png")
	txtPath := filepath.Join(dir, "clip.txt")
	png := []byte("\x89PNG\r\n\x1a\nPNGDATA")
	if err := os.WriteFile(pngPath, png, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(txtPath, []byte("not an image"), 0o644); err != nil {
		t.Fatal(err)
	}
	cat := func(path string) []string {
		if runtime.GOOS == "windows" {
			return []string{"cmd", "/c", "type", path}
		}
		return []string{"cat", path}
	}
	if !strings.ContainsAny(pngPath, " \t") {
		got := clipboardFromCommands(context.Background(), [][]string{
			{"g0lite-missing-command-xyz"},
			cat(pngPath),
		})
		eq(t, got, png, "first command that prints PNG wins")
	}
	eq(t, clipboardFromCommands(context.Background(), [][]string{cat(txtPath)}), []byte(nil), "non-PNG output ignored")
	eq(t, clipboardFromCommands(context.Background(), [][]string{{}}), []byte(nil), "empty command ignored")

	b64 := base64.StdEncoding.EncodeToString(png)
	eq(t, decodeBase64PNG([]byte("  "+b64+"\r\n")), png, "base64 PNG decoded")
	eq(t, decodeBase64PNG([]byte("")), []byte(nil), "empty output")
	eq(t, decodeBase64PNG([]byte("not base64!")), []byte(nil), "invalid base64")
	eq(t, decodeBase64PNG([]byte(base64.StdEncoding.EncodeToString([]byte("plain")))), []byte(nil), "non-PNG decoded")
}
