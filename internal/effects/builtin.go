package effects

import (
	"context"
	"errors"
	"fmt"
	"html"
	"os/exec"
	"strings"
	"time"
)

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

// Handle implements Handler. Only a session that runs out is notified:
// start, pause, resume and stop follow the user's own command, which already
// shows its result. It is critical, which servers usually keep until it is
// dismissed.
func (n *Notifier) Handle(ctx context.Context, e Event) error {
	if !ranOut(e) || !n.Enabled() {
		return nil
	}
	summary, body := message(e)
	extra := []string{"--urgency=critical"}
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

// ranOut reports whether e ends a session whose time is up: it completed,
// or the daemon cancelled it at startup because it ran out while no daemon
// was running. A stop command always leaves time on the clock, because the
// daemon completes a session whose time is up before it handles a request.
func ranOut(e Event) bool {
	return e.Kind == Completed || e.Kind == Stopped && e.Remaining <= 0
}

// message returns the notification text for an event that ranOut.
func message(e Event) (summary, body string) {
	body = fmt.Sprintf("%d min", e.Duration/time.Minute)
	if len(e.Tags) > 0 {
		body += " · " + strings.Join(e.Tags, ", ")
	}
	if e.Kind == Stopped {
		return "Pomodoro ran out", body + " · ended while pomo was not running"
	}
	return "Pomodoro done", body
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
