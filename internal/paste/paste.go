// Package paste is g0lite's port of g0lite's extensions/paste.py: pasted long
// text and clipboard images enter the input as short markers and reach the
// model in full.
//
// A marker is `[Pasted 12kb]` for text and `[Image]` for an image kept as a
// file of the chat, numbered from the second distinct paste of its kind on
// (`[Image #2]`, `[Pasted 12kb #2]`). The pastes map holds each marker's text
// or image path for the process lifetime.
//
// Hooks:
//
//	extensions.input.insert    before; long pasted text into a session input
//	                           (box.Label == "") becomes a marker.
//	extensions.paste.clipboard_image  extensible; Args[0] is context.Context,
//	                           result is the PNG bytes or nil.
//	extensions.agent.content   after; the content text is in call.Result when
//	                           it is a string (or call.Args[0]); the result is
//	                           replaced by Expand: a string, or []map[string]any
//	                           content parts when an image is present.
//
// Input key handlers registered by Register: "paste" inserts a clipboard image
// as a marker, "backspace" and "delete" remove a whole known marker behind or
// ahead of the cursor.
package paste

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/k1lgor/g0lite/internal/chat"
)

// LONG is how many characters and line breaks pasted text may have before it
// is collapsed into a marker.
var LONG = [2]int{1000, 10}

// MARK matches a paste marker in text.
var MARK = regexp.MustCompile(`\[(?:Pasted \d+kb|Image)(?: #\d+)?\]`)

// Image is the path of an image file stored behind a marker. A plain string
// passed to Mark is pasted text.
type Image string

// Path is an alias of Image, for callers that speak of paths.
type Path = Image

type stored struct {
	text    string
	path    string
	isImage bool
}

var (
	pastesMu sync.Mutex
	pastes   = map[string]stored{}
)

// Reset clears the stored pastes. Normally pastes live for the process
// lifetime; Reset is for tests.
func Reset() {
	pastesMu.Lock()
	pastes = map[string]stored{}
	pastesMu.Unlock()
}

func isLong(text string) bool {
	return utf8.RuneCountInString(text) > LONG[0] || strings.Count(text, "\n") > LONG[1]
}

// Mark keeps a paste and returns the marker that stands for it. A string is
// pasted text, labeled by its UTF-8 size in whole kilobytes at least 1; an
// Image is an image path, labeled Image. A marker carries a number from the
// second distinct paste of its kind on; the same text gets the same marker.
func Mark(paste any) string {
	var label string
	var val stored
	switch p := paste.(type) {
	case string:
		label = fmt.Sprintf("Pasted %dkb", max(1, len(p)/1024))
		val = stored{text: p}
	case Image:
		label = "Image"
		val = stored{path: string(p), isImage: true}
	default:
		return ""
	}
	pastesMu.Lock()
	defer pastesMu.Unlock()
	prefix := "[" + label
	for marker, other := range pastes {
		if strings.HasPrefix(marker, prefix) && other == val {
			return marker
		}
	}
	taken := 0
	for marker, other := range pastes {
		if strings.HasPrefix(marker, prefix) && other != val {
			taken++
		}
	}
	marker := "[" + label + "]"
	if taken > 0 {
		marker = fmt.Sprintf("[%s #%d]", label, taken+1)
	}
	pastes[marker] = val
	return marker
}

// Marker returns text when it is short enough to be inserted as it is, or the
// marker that stands for it after Mark when it is long enough to collapse.
func Marker(text string) string {
	if isLong(text) {
		return Mark(text)
	}
	return text
}

// Picture returns an image as a content part for the model, with a data URL.
func Picture(media string, data []byte) map[string]any {
	return map[string]any{
		"type": "image_url",
		"image_url": map[string]any{
			"url": "data:" + media + ";base64," + base64.StdEncoding.EncodeToString(data),
		},
	}
}

// Upload keeps a pasted image as uploads/<n>.png in the current chat's folder,
// where the agent finds it, and returns its path.
func Upload(image []byte) (string, error) {
	dir := chat.Dir()
	if dir == "" {
		return "", errors.New("No chat is open")
	}
	folder := filepath.Join(dir, "uploads")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return "", err
	}
	file := filepath.Join(folder, strconv.Itoa(len(entries)+1)+".png")
	if err := os.WriteFile(file, image, 0o644); err != nil {
		return "", err
	}
	return file, nil
}

// Expand replaces every known marker in text: pasted text goes in place of its
// marker; an image becomes `[Image <path>]` followed by its image_url part
// once, the text going on in a part of its own. It returns a string when no
// image part was added, else []map[string]any content parts. Unknown markers
// stay as text.
func Expand(text string) any {
	pastesMu.Lock()
	snap := make(map[string]stored, len(pastes))
	for marker, val := range pastes {
		snap[marker] = val
	}
	pastesMu.Unlock()

	parts := []any{""}
	sent := map[string]bool{}
	addText := func(s string) {
		if s == "" {
			return
		}
		i := len(parts) - 1
		parts[i] = parts[i].(string) + s
	}
	last := 0
	for _, loc := range MARK.FindAllStringIndex(text, -1) {
		if loc[0] > last {
			addText(text[last:loc[0]])
		}
		piece := text[loc[0]:loc[1]]
		val, ok := snap[piece]
		if !ok {
			addText(piece)
		} else if !val.isImage {
			addText(val.text)
		} else {
			addText("[Image " + val.path + "]")
			if !sent[val.path] {
				sent[val.path] = true
				if data, err := os.ReadFile(val.path); err == nil {
					parts = append(parts, Picture("image/png", data), "")
				}
			}
		}
		last = loc[1]
	}
	if last < len(text) {
		addText(text[last:])
	}
	if len(parts) > 1 {
		out := make([]map[string]any, 0, len(parts))
		for _, part := range parts {
			switch v := part.(type) {
			case string:
				if v != "" {
					out = append(out, map[string]any{"type": "text", "text": v})
				}
			case map[string]any:
				out = append(out, v)
			}
		}
		return out
	}
	s, _ := parts[0].(string)
	return s
}
