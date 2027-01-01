package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/Jakub3628800/pomo/internal/api"
	"github.com/Jakub3628800/pomo/internal/client"
)

// status prints the timer state once, or keeps printing it with --follow.
func (a *App) status(ctx context.Context, args []string) error {
	fs := newFlags()
	follow := fs.Bool("follow", false, "")
	asJSON := fs.Bool("json", false, "")
	waybar := fs.Bool("waybar", false, "")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *asJSON && *waybar {
		return usagef("--json and --waybar do not go together")
	}
	format := plainStatus
	switch {
	case *asJSON:
		format = jsonStatus
	case *waybar:
		format = waybarStatus
	}
	if !*follow {
		state, err := a.client.State(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintln(a.Stdout, format(state))
		return nil
	}
	return a.followStatus(ctx, format)
}

// followStatus prints a line whenever the output changes. It outlives the
// daemon: while the daemon is unreachable it prints the idle line and
// reconnects, because bars like waybar start it once at login.
func (a *App) followStatus(ctx context.Context, format func(api.State) string) error {
	var last string
	print := func(s api.State) bool {
		if line := format(s); line != last {
			fmt.Fprintln(a.Stdout, line)
			last = line
		}
		return true
	}
	for {
		err := a.client.Events(ctx, print)
		if ctx.Err() != nil {
			return nil
		}
		// A daemon that is down or restarting looks idle; other errors are
		// worth a note.
		print(api.State{Status: api.Idle})
		if !errors.Is(err, client.ErrUnreachable) && !errors.Is(err, client.ErrClosed) {
			fmt.Fprintf(a.Stderr, "pomo: %v\n", err)
		}
		select {
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
			return nil
		}
	}
}

func hasVisibleSession(s api.State) bool {
	return s.Session != nil && s.Status != api.Idle
}

func plainStatus(s api.State) string {
	if !hasVisibleSession(s) {
		return "idle"
	}
	line := s.Status + " " + clock(s.Session.Remaining())
	if len(s.Session.Tags) > 0 {
		line += " " + strings.Join(s.Session.Tags, ",")
	}
	return line
}

func jsonStatus(s api.State) string {
	data, _ := json.Marshal(s)
	return string(data)
}

// waybarStatus formats s for a waybar custom module with "return-type":
// "json". The text is the remaining time; "alt" (running or paused) picks the
// icon from the module's format-icons. Idle prints empty text, which hides
// the module. Text is escaped because waybar renders Pango markup.
func waybarStatus(s api.State) string {
	out := struct {
		Text       string `json:"text"`
		Alt        string `json:"alt"`
		Class      string `json:"class"`
		Tooltip    string `json:"tooltip"`
		Percentage int    `json:"percentage"`
	}{Alt: api.Idle, Class: api.Idle}
	if hasVisibleSession(s) {
		sess := s.Session
		out.Text = clock(sess.Remaining())
		out.Alt, out.Class = s.Status, s.Status
		tip := fmt.Sprintf("%d-minute session, started %s", sess.DurationSeconds/60, sess.Start.Local().Format("15:04"))
		if len(sess.Tags) > 0 {
			tip += "\nTags: " + strings.Join(sess.Tags, ", ")
		}
		out.Tooltip = html.EscapeString(tip)
		if total := sess.Duration(); total > 0 {
			out.Percentage = int((total - sess.Remaining()) * 100 / total)
		}
	}
	data, _ := json.Marshal(out)
	return string(data)
}
