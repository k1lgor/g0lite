package chat

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/k1lgor/g0lite/internal/config"
	"github.com/k1lgor/g0lite/internal/hook"
)

// UNITS are the age units from largest to smallest: year 365d, month 30d.
var UNITS = []struct {
	name    string
	seconds float64
}{
	{"y", 31536000},
	{"mo", 2592000},
	{"w", 604800},
	{"d", 86400},
	{"h", 3600},
	{"m", 60},
	{"s", 1},
}

// Age formats a span in its two largest units, such as "9d 5h", or seconds
// alone under a minute.
func Age(seconds float64) string {
	for i := 0; i+1 < len(UNITS); i++ {
		unit, size := UNITS[i].name, UNITS[i].seconds
		below, part := UNITS[i+1].name, UNITS[i+1].seconds
		if seconds >= size {
			whole := int64(seconds / size)
			rem := int64((seconds - float64(whole)*size) / part)
			return fmt.Sprintf("%d%s %d%s", whole, unit, rem, below)
		}
	}
	return fmt.Sprintf("%ds", int64(seconds))
}

// Row is one saved chat as /resume lists it: ID, the time its scrollback was
// last updated, and the last input that was not a command (raw, not collapsed).
type Row struct {
	ID      string
	When    time.Time
	Message string
}

// List returns saved chats, latest first. Chats whose inputs.json or
// scrollback.jsonl cannot be read or are invalid are skipped.
func List() []Row {
	root := filepath.Join(config.Home, "chats")
	entries, err := os.ReadDir(root)
	if err != nil {
		return []Row{}
	}
	rows := make([]Row, 0, len(entries))
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		st, err := os.Stat(dir)
		if err != nil || !st.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "meta.json")); err != nil {
			continue
		}
		inputs, err := readHistory(dir, e.Name())
		if err != nil {
			continue
		}
		updated, err := os.Stat(filepath.Join(dir, "scrollback.jsonl"))
		if err != nil {
			continue
		}
		message := ""
		for i := len(inputs) - 1; i >= 0; i-- {
			if !strings.HasPrefix(inputs[i], "/") {
				message = inputs[i]
				break
			}
		}
		rows = append(rows, Row{ID: e.Name(), When: updated.ModTime(), Message: message})
	}
	sortRows(rows)
	return rows
}

// Listing returns one line per saved chat, latest first, as /resume shows the
// table rows: "<id>  <age right-aligned in 7>  <last message on one line>".
func Listing() []string {
	rows := List()
	now := time.Now()
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		age := Age(now.Sub(row.When).Seconds())
		message := strings.Join(strings.Fields(row.Message), " ")
		out = append(out, fmt.Sprintf("%s  %7s  %s", row.ID, age, message))
	}
	return out
}

// Old lists the folders of chats nothing was written to for days days, by the
// latest modification time of the folder and everything inside it, excluding
// the current chat and chats InUse rejects. The extensions.chat.old hook may
// filter the result (Args: [days int], Result: []string folder paths).
func Old(days int) ([]string, error) {
	res, err := hook.Do("extensions.chat.old", []any{days}, func(c *hook.Call) error {
		found, err := oldImpl(days)
		if err != nil {
			return err
		}
		c.SetResult(found)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if out, ok := res.([]string); ok {
		if out == nil {
			return []string{}, nil
		}
		return out, nil
	}
	return []string{}, nil
}

func oldImpl(days int) ([]string, error) {
	root := filepath.Join(config.Home, "chats")
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, err
	}
	mu.Lock()
	curID := ""
	if current != nil {
		curID = current.ID
	}
	mu.Unlock()
	before := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	out := make([]string, 0)
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		st, err := os.Stat(dir)
		if err != nil || !st.IsDir() {
			continue
		}
		if e.Name() == curID {
			continue
		}
		if InUse != nil {
			if err := InUse(e.Name(), true); err != nil {
				continue
			}
		}
		latest, err := latestModTime(dir)
		if err != nil {
			continue
		}
		if latest.Before(before) {
			out = append(out, dir)
		}
	}
	return out, nil
}

func latestModTime(path string) (time.Time, error) {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}, err
	}
	latest := info.ModTime()
	err = filepath.WalkDir(path, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if p == path {
				return walkErr
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if p == path {
				return err
			}
			return nil
		}
		if info.ModTime().After(latest) {
			latest = info.ModTime()
		}
		return nil
	})
	return latest, err
}

// Cleanup deletes the folders of old chats whole and returns how many were
// deleted; the caller writes "Chats deleted: N".
func Cleanup(days int) (int, error) {
	found, err := Old(days)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, folder := range found {
		if err := os.RemoveAll(folder); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

// Farewell returns the text a session with a saved chat prints on exit so the
// conversation can be resumed, or "" when there is no saved chat.
func Farewell() string {
	mu.Lock()
	defer mu.Unlock()
	if current == nil || !current.saved {
		return ""
	}
	return fmt.Sprintf("To resume the conversation run:\n\x1b[1m%s resume %s\x1b[0m\n", config.Command, current.ID)
}
