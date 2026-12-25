package paste

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/k1lgor/g0lite/internal/hook"
)

// CLIPBOARD holds commands that write the image in the clipboard to stdout as
// PNG on platforms other than macOS and Windows; the first that does is used.
var CLIPBOARD = [][]string{
	{"wl-paste", "--type", "image/png"},
	{"xclip", "-selection", "clipboard", "-target", "image/png", "-out"},
}

// MACClipboard is the AppleScript that writes the clipboard PNG to the file
// named by its argument.
const MACClipboard = `
on run argv
    set png to the clipboard as «class PNGf»
    set output to open for access (POSIX file (item 1 of argv)) with write permission
    write png to output
    close access output
end run
`

// windowsClipboardScript saves the clipboard image as PNG and prints it as
// base64, or prints nothing when the clipboard holds no image.
const windowsClipboardScript = `Add-Type -AssemblyName System.Windows.Forms; Add-Type -AssemblyName System.Drawing; $img=[System.Windows.Forms.Clipboard]::GetImage(); if ($img -ne $null) { $ms=New-Object System.IO.MemoryStream; $img.Save($ms,[System.Drawing.Imaging.ImageFormat]::Png); [Convert]::ToBase64String($ms.ToArray()) }`

const pngMagic = "\x89PNG"

// ClipboardImage returns the image in the clipboard as PNG bytes, or nil when
// there is none or it cannot be read. It is extensible through
// extensions.paste.clipboard_image; call.Args[0] is ctx.
func ClipboardImage(ctx context.Context) []byte {
	res, err := hook.Do("extensions.paste.clipboard_image", []any{ctx}, func(c *hook.Call) error {
		c.SetResult(platformClipboardImage(ctx))
		return nil
	})
	if err != nil {
		return nil
	}
	if data, ok := res.([]byte); ok {
		return data
	}
	return nil
}

func platformClipboardImage(ctx context.Context) []byte {
	switch runtime.GOOS {
	case "darwin":
		return macClipboardImage(ctx)
	case "windows":
		return windowsClipboardImage(ctx)
	default:
		return clipboardFromCommands(ctx, CLIPBOARD)
	}
}

func outputWithTimeout(parent context.Context, d time.Duration, name string, args ...string) ([]byte, error) {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, d)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Output()
}

// clipboardFromCommands runs each command until one prints PNG bytes.
func clipboardFromCommands(ctx context.Context, commands [][]string) []byte {
	if ctx == nil {
		ctx = context.Background()
	}
	for _, argv := range commands {
		if len(argv) == 0 {
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		out, _ := exec.CommandContext(callCtx, argv[0], argv[1:]...).Output()
		timedOut := callCtx.Err() != nil
		cancel()
		if timedOut {
			continue
		}
		if bytes.HasPrefix(out, []byte(pngMagic)) {
			return out
		}
	}
	return nil
}

// macClipboardImage runs osascript, which writes the PNG to a private
// temporary file (AppleScript cannot open /dev/stdout when it is a pipe).
func macClipboardImage(ctx context.Context) []byte {
	dir, err := os.MkdirTemp("", "g0lite-clipboard-*")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(dir)
	image := filepath.Join(dir, "clipboard.png")
	if _, err := outputWithTimeout(ctx, 5*time.Second, "/usr/bin/osascript", "-e", MACClipboard, image); err != nil {
		return nil
	}
	found, err := os.ReadFile(image)
	if err != nil || !bytes.HasPrefix(found, []byte(pngMagic)) {
		return nil
	}
	return found
}

// windowsClipboardImage reads the clipboard with Windows PowerShell and .NET.
func windowsClipboardImage(ctx context.Context) []byte {
	for _, exe := range []string{"powershell.exe", "pwsh"} {
		out, err := outputWithTimeout(ctx, 5*time.Second, exe, "-NoProfile", "-NonInteractive", "-STA", "-Command", windowsClipboardScript)
		if err != nil {
			continue
		}
		return decodeBase64PNG(out)
	}
	return nil
}

// decodeBase64PNG decodes the base64 text PowerShell printed, returning the
// bytes only when they start with the PNG magic.
func decodeBase64PNG(out []byte) []byte {
	text := strings.Join(strings.Fields(string(out)), "")
	if text == "" {
		return nil
	}
	data, err := base64.StdEncoding.DecodeString(text)
	if err != nil || !bytes.HasPrefix(data, []byte(pngMagic)) {
		return nil
	}
	return data
}
