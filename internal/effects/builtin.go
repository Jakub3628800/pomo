package effects

import (
	"context"
	"errors"
	"fmt"
	"html"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// briefTimeout is how long start, pause and resume notifications stay up.
const briefTimeout = 3 * time.Second

// Notifier sends desktop notifications with notify-send, so it works with any
// freedesktop notification server (mako, dunst, swaync, ...). Each one
// replaces the previous one instead of stacking up.
type Notifier struct {
	// Enabled is checked on every event, so a settings change applies at once.
	Enabled func() bool

	// id of the last notification, for --replace-id. The dispatcher calls a
	// handler from one goroutine only, so it needs no lock.
	id string
}

// Handle implements Handler.
func (n *Notifier) Handle(ctx context.Context, e Event) error {
	if !n.Enabled() {
		return nil
	}
	summary, body := message(e)
	// Start, pause and resume go away soon. Stop stays as long as the
	// server's default; completion is critical, which servers usually keep
	// until it is dismissed.
	var extra []string
	switch e.Kind {
	case Started, Paused, Resumed:
		extra = append(extra, "--expire-time="+strconv.FormatInt(briefTimeout.Milliseconds(), 10))
	case Completed:
		extra = append(extra, "--urgency=critical")
	}
	if n.id != "" {
		extra = append(extra, "--replace-id="+n.id)
	}
	id, err := Notify(ctx, summary, body, extra...)
	if err != nil {
		return err
	}
	n.id = id
	return nil
}

// message returns the notification text for e.
func message(e Event) (summary, body string) {
	length := fmt.Sprintf("%d min", e.Duration/time.Minute)
	if len(e.Tags) > 0 {
		length += " · " + strings.Join(e.Tags, ", ")
	}
	left := Clock(e.Remaining) + " left"
	switch e.Kind {
	case Started:
		return "Pomodoro started", length
	case Paused:
		return "Pomodoro paused", left
	case Resumed:
		return "Pomodoro resumed", left
	case Stopped:
		return "Pomodoro stopped", left
	case Completed:
		return "Pomodoro done", length
	}
	return "pomo", e.Kind
}

// Notify sends one notification and returns its id. Extra notify-send flags
// go before the text. The body is escaped, because servers may render it as
// markup.
func Notify(ctx context.Context, summary, body string, extra ...string) (string, error) {
	args := append([]string{"--app-name=pomo", "--print-id"}, extra...)
	args = append(args, "--", summary, html.EscapeString(body))
	out, err := output(ctx, "notify-send", args...)
	return strings.TrimSpace(out), err
}

// Music controls media players through playerctl: play on start and resume,
// pause on pause, stop when the session ends.
type Music struct {
	Enabled func() bool
}

// Handle implements Handler.
func (m Music) Handle(ctx context.Context, e Event) error {
	if !m.Enabled() {
		return nil
	}
	action := map[string]string{Started: "play", Resumed: "play", Paused: "pause", Stopped: "stop", Completed: "stop"}[e.Kind]
	if action == "" {
		return nil
	}
	// playerctl fails when no player runs, which is not worth logging; a
	// missing playerctl is.
	if _, err := output(ctx, "playerctl", action); errors.Is(err, exec.ErrNotFound) {
		return err
	}
	return nil
}
