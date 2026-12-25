// Package wait implements /wait: pause a turn after its tools, or schedule a
// turn when idle.
package wait

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k1lgor/g0lite/internal/agent"
	"github.com/k1lgor/g0lite/internal/chat"
	"github.com/k1lgor/g0lite/internal/command"
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/inputbox"
	"github.com/k1lgor/g0lite/internal/kernel"
	"github.com/k1lgor/g0lite/internal/steer"
	"github.com/k1lgor/g0lite/internal/ui"
)

var (
	mu          sync.Mutex
	timerCancel context.CancelFunc
	timerActive bool
	until       time.Time
	held        float64 // minutes while this wait owns the pause
)

func fmtMinutes(minutes float64) string {
	return strconv.FormatFloat(minutes, 'g', -1, 64)
}

func schedule(minutes float64) {
	mu.Lock()
	if timerCancel != nil {
		timerCancel()
		timerCancel = nil
	}
	until = time.Now().Add(time.Duration(minutes * 60 * float64(time.Second)))
	if minutes <= 0 {
		timerActive = false
		mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	timerCancel = cancel
	timerActive = true
	mu.Unlock()
	go func() {
		timer := time.NewTimer(time.Duration(minutes * 60 * float64(time.Second)))
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return
		}
		mu.Lock()
		if ctx.Err() != nil {
			mu.Unlock()
			return
		}
		h := held
		mu.Unlock()
		if h == 0 {
			_ = agent.Ready(context.Background())
		}
		mu.Lock()
		if timerCancel != nil {
			timerCancel = nil
			timerActive = false
		}
		mu.Unlock()
		ui.Write(ui.Paint(fmt.Sprintf("Waited %s minutes", fmtMinutes(minutes)), "muted", false), false, "\n", "")
		inputbox.Refresh()
		if h > 0 {
			steer.TogglePause()
		} else {
			_ = kernel.AnswerWait(context.Background(), fmt.Sprintf("The wait of %s minutes is over. Continue.", fmtMinutes(minutes)), false)
		}
	}()
}

func ready(c *hook.Call) {
	mu.Lock()
	h := held
	mu.Unlock()
	calls, _ := c.Args[0].(bool)
	if h > 0 && calls {
		schedule(h)
	}
}

func incoming(c *hook.Call) {
	mu.Lock()
	h := held
	mu.Unlock()
	if h > 0 && len(steer.Waiting()) > 0 {
		steer.TogglePause()
	}
}

func released(c *hook.Call) {
	mu.Lock()
	h := held
	mu.Unlock()
	if h > 0 && !steer.Paused() {
		mu.Lock()
		held = 0
		mu.Unlock()
		schedule(0)
	}
}

func ended(c *hook.Call) {
	mu.Lock()
	h := held
	mu.Unlock()
	if h > 0 {
		minutes := h
		steer.TogglePause()
		if c.Err == nil {
			schedule(minutes)
		}
	}
}

// Item returns the status item text for wait.
func Item() string {
	mu.Lock()
	defer mu.Unlock()
	if !timerActive {
		return ""
	}
	left := math.Max(1, math.Round(until.Sub(time.Now()).Minutes()))
	return fmt.Sprintf("◷ %dm", int(left))
}

func waitCommand(args string) (int, error) {
	args = strings.TrimSpace(args)
	minutes, err := strconv.ParseFloat(args, 64)
	if err != nil {
		minutes = -1
	}
	if math.IsNaN(minutes) || math.IsInf(minutes, 0) || minutes < 0 || len(chat.Meta()) == 0 {
		return 1, errors.New("Usage, inside a session: wait <N>")
	}
	if minutes > 0 && kernel.Busy() {
		if len(steer.Waiting()) > 0 {
			ui.Write("Message waiting; continuing now", false, "\n", "")
			return 0, nil
		}
		mu.Lock()
		h := held
		active := timerActive
		mu.Unlock()
		if steer.Paused() && h == 0 {
			ui.Write("Already paused", false, "\n", "")
			return 0, nil
		}
		counting := h > 0 && active
		if err := steer.PauseNow(); err != nil {
			return 1, err
		}
		mu.Lock()
		held = minutes
		mu.Unlock()
		if counting {
			schedule(minutes)
		} else {
			schedule(0)
		}
	} else if func() bool { mu.Lock(); defer mu.Unlock(); return held > 0 }() {
		steer.TogglePause()
	} else {
		schedule(minutes)
	}
	msg := "Wait cancelled"
	if minutes > 0 {
		msg = fmt.Sprintf("Waiting %s minutes, then continuing automatically", fmtMinutes(minutes))
	}
	agent.Note("/wait "+args, msg)
	inputbox.Refresh()
	return 0, nil
}

// Register installs hooks and the /wait command.
func Register() {
	hook.Before("extensions.agent.more", -1, ready)
	hook.After("extensions.steer.add", 0, incoming)
	hook.After("extensions.steer.pause", 0, released)
	hook.After("extensions.agent.turn", -1, ended)
	command.Register(command.Command{
		Name:        "wait",
		Description: "Pause after running tools or start a turn when idle: wait <minutes>; wait 0 cancels",
		Run:         waitCommand,
	})
}

// Reset stops timers and clears state (tests).
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	if timerCancel != nil {
		timerCancel()
	}
	timerCancel, timerActive = nil, false
	until, held = time.Time{}, 0
}
