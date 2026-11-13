// Package cli implements the pomo command line.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/Jakub3628800/pomo/internal/api"
	"github.com/Jakub3628800/pomo/internal/client"
	"github.com/Jakub3628800/pomo/internal/config"
	"github.com/Jakub3628800/pomo/internal/daemon"
	"github.com/Jakub3628800/pomo/internal/effects"
	"github.com/Jakub3628800/pomo/internal/paths"
)

const usage = `pomo - a Pomodoro timer daemon and client

Usage:
  pomo [-d MINUTES] [-t TAG]...   start a session and follow it; with no
                                  flags, follow the running session if any
  pomo start [-d MINUTES] [-t TAG]...
                                  start a session in the background
  pomo attach                     follow the running session
  pomo pause [--toggle]           pause (--toggle: pause or resume)
  pomo unpause | resume           resume a paused session
  pomo stop                       cancel the running session
  pomo status [--follow] [--json | --waybar]
  pomo list [--today | --after DATE] [--before DATE]
  pomo --today                    list today's sessions (same as list --today)
  pomo config [list]
  pomo config get KEY
  pomo config set KEY VALUE
  pomo d | daemon                 run the daemon (for systemd)
  pomo --version                  show the client's and daemon's versions

Flags:
  -d, --duration MINUTES   session length (default: config default_duration_minutes)
  -t, --tag TAG            tag the session; repeatable

Environment:
  POMO_SOCKET              daemon socket (default $XDG_RUNTIME_DIR/pomo.sock)
  POMO_DB_PATH             database, used by the daemon
                           (default $XDG_DATA_HOME/pomo/sessions.db)

The daemon runs $XDG_CONFIG_HOME/pomo/hook, if it exists, on every event.
`

// Exit codes.
const (
	exitOK          = 0
	exitError       = 1
	exitUsage       = 2
	exitUnreachable = 3
)

// usageError is a mistake in the command line.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func usagef(format string, args ...any) error { return usageError{fmt.Sprintf(format, args...)} }

// App is one invocation of pomo. Main fills it from the process; tests fill
// it themselves.
type App struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Getenv         paths.Getenv
	Now            func() time.Time
	// Notify reports errors of state-changing commands when nobody sees
	// stderr, as when run from a key binding.
	Notify func(summary, body string)

	client *client.Client
}

// Main runs pomo with the process's arguments and returns the exit code.
func Main() int {
	// The daemon logs to the journal, which adds timestamps.
	log.SetFlags(0)
	app := &App{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Getenv: os.Getenv, Now: time.Now,
		Notify: func(summary, body string) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			effects.Notify(ctx, summary, body)
		},
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	return app.Run(ctx, os.Args[1:])
}

// stateChanging are the commands whose failures are worth a notification.
var stateChanging = []string{"start", "pause", "unpause", "resume", "stop"}

// Run runs one command and returns the exit code.
func (a *App) Run(ctx context.Context, args []string) int {
	err := a.run(ctx, args)
	if err == nil {
		return exitOK
	}
	if errors.Is(err, errHelp) {
		fmt.Fprint(a.Stdout, usage)
		return exitOK
	}
	fmt.Fprintf(a.Stderr, "pomo: %v\n", err)
	if errors.Is(err, client.ErrUnreachable) {
		fmt.Fprintln(a.Stderr, "Start it with 'systemctl --user start pomo' or 'pomo d'.")
	}
	if len(args) > 0 && slices.Contains(stateChanging, args[0]) && !isTerminal(a.Stderr) && a.Notify != nil {
		a.Notify("pomo "+args[0]+" failed", err.Error())
	}
	var ue usageError
	switch {
	case errors.As(err, &ue):
		fmt.Fprintln(a.Stderr, "Run 'pomo --help' for usage.")
		return exitUsage
	case errors.Is(err, client.ErrUnreachable):
		return exitUnreachable
	}
	return exitError
}

func (a *App) run(ctx context.Context, args []string) error {
	cmd, rest := "", args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, rest = args[0], args[1:]
	}
	switch cmd {
	case "help":
		cmd, rest = "", []string{"--help"}
	case "version":
		cmd, rest = "", []string{"--version"}
	}
	if cmd == "" && len(rest) == 1 {
		switch rest[0] {
		case "-h", "-help", "--help":
			fmt.Fprint(a.Stdout, usage)
			return nil
		case "--version":
			return a.version(ctx)
		case "--today":
			cmd = "list"
		}
	}
	if cmd == "d" || cmd == "daemon" {
		if err := noArgs(cmd, rest); err != nil {
			return err
		}
		socket, err := paths.Socket(a.Getenv)
		if err != nil {
			return err
		}
		return daemon.Run(ctx, daemon.Options{
			DB:     paths.DB(a.Getenv),
			Socket: socket,
			Hook:   paths.Hook(a.Getenv),
		})
	}
	socket, err := paths.Socket(a.Getenv)
	if err != nil {
		return err
	}
	a.client = client.New(socket)
	switch cmd {
	case "":
		return a.timer(ctx, rest)
	case "start":
		return a.start(ctx, rest)
	case "attach":
		if err := noArgs(cmd, rest); err != nil {
			return err
		}
		return a.attach(ctx)
	case "pause":
		fs := newFlags()
		toggle := fs.Bool("toggle", false, "")
		if err := parse(fs, rest); err != nil {
			return err
		}
		if *toggle {
			return a.action(ctx, "toggle")
		}
		return a.action(ctx, "pause")
	case "unpause", "resume":
		if err := noArgs(cmd, rest); err != nil {
			return err
		}
		return a.action(ctx, "resume")
	case "stop":
		if err := noArgs(cmd, rest); err != nil {
			return err
		}
		return a.action(ctx, "stop")
	case "status":
		return a.status(ctx, rest)
	case "list":
		return a.list(ctx, rest)
	case "config":
		return a.config(ctx, rest)
	}
	return usagef("unknown command %q", cmd)
}

// version prints the client's version, and the daemon's if it runs.
func (a *App) version(ctx context.Context) error {
	fmt.Fprintln(a.Stdout, "pomo", api.Version())
	socket, err := paths.Socket(a.Getenv)
	if err != nil {
		return nil
	}
	if v, err := client.New(socket).Version(ctx); err == nil {
		fmt.Fprintln(a.Stdout, "daemon", v)
		if v != api.Version() {
			fmt.Fprintln(a.Stdout, "The daemon runs another version; restart it with 'systemctl --user restart pomo'.")
		}
	}
	return nil
}

// noArgs rejects arguments, except a request for help.
func noArgs(cmd string, args []string) error {
	if err := parse(newFlags(), args); err != nil {
		if errors.Is(err, errHelp) {
			return err
		}
		return usagef("%s takes no arguments", cmd)
	}
	return nil
}

func newFlags() *flag.FlagSet {
	fs := flag.NewFlagSet("pomo", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// errHelp asks Run to print the usage.
var errHelp = errors.New("help requested")

// parse parses flags and rejects positional arguments.
func parse(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return errHelp
	} else if err != nil {
		return usageError{err.Error()}
	}
	if fs.NArg() > 0 {
		return usagef("unexpected argument %q", fs.Arg(0))
	}
	return nil
}

// tagList is a repeatable -t flag.
type tagList []string

func (t *tagList) String() string { return strings.Join(*t, ",") }

func (t *tagList) Set(v string) error {
	v = strings.TrimSpace(v)
	if err := config.CheckTags([]string{v}); err != nil {
		return err
	}
	*t = append(*t, v)
	return nil
}

// startRequest parses the session flags; given reports whether any were.
func startRequest(args []string) (req api.StartRequest, given bool, err error) {
	fs := newFlags()
	var minutes string
	var tags tagList
	fs.StringVar(&minutes, "d", "", "")
	fs.StringVar(&minutes, "duration", "", "")
	fs.Var(&tags, "t", "")
	fs.Var(&tags, "tag", "")
	if err := parse(fs, args); err != nil {
		return req, false, err
	}
	if minutes != "" {
		if req.DurationMinutes, err = config.ParseMinutes(minutes); err != nil {
			return req, false, usageError{err.Error()}
		}
	}
	if err := config.CheckTags(tags); err != nil {
		return req, false, usageError{err.Error()}
	}
	req.Tags = tags
	return req, len(args) > 0, nil
}

func (a *App) start(ctx context.Context, args []string) error {
	req, _, err := startRequest(args)
	if err != nil {
		return err
	}
	state, err := a.client.Start(ctx, req)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.Stdout, "Started a %d-minute session.\n", state.Session.DurationSeconds/60)
	return nil
}

// timer starts a session and follows it. With no flags it follows the
// running session instead, if there is one.
func (a *App) timer(ctx context.Context, args []string) error {
	req, given, err := startRequest(args)
	if err != nil {
		return err
	}
	if !isTerminal(a.Stdin) || !isTerminal(a.Stdout) {
		return errors.New("following a session needs a terminal; use 'pomo start' instead")
	}
	if _, err := a.client.Start(ctx, req); err != nil && (given || !client.IsConflict(err)) {
		return err
	}
	return a.attach(ctx)
}

func (a *App) action(ctx context.Context, action string) error {
	state, err := a.client.Action(ctx, action)
	if err != nil {
		return err
	}
	left := clock(state.Session.Remaining())
	switch state.Status {
	case api.Paused:
		fmt.Fprintf(a.Stdout, "Paused with %s left.\n", left)
	case api.Running:
		fmt.Fprintf(a.Stdout, "Resumed with %s left.\n", left)
	default:
		fmt.Fprintf(a.Stdout, "Stopped with %s left.\n", left)
	}
	return nil
}

// day parses a local date.
func day(s string) (time.Time, error) {
	t, err := time.ParseInLocation(time.DateOnly, s, time.Local)
	if err != nil {
		return t, usagef("invalid date %q; expected YYYY-MM-DD", s)
	}
	return t, nil
}

func (a *App) list(ctx context.Context, args []string) error {
	fs := newFlags()
	after := fs.String("after", "", "")
	before := fs.String("before", "", "")
	today := fs.Bool("today", false, "")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *today {
		if *after != "" || *before != "" {
			return usagef("--today does not go with --after or --before")
		}
		*after = a.Now().Local().Format(time.DateOnly)
		*before = *after
	}
	// Both dates are inclusive, so the range ends at midnight after
	// --before. AddDate keeps local midnight across DST changes.
	from := time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
	if *after != "" {
		t, err := day(*after)
		if err != nil {
			return err
		}
		from = t
	}
	if *before != "" {
		t, err := day(*before)
		if err != nil {
			return err
		}
		to = t.AddDate(0, 0, 1)
	}
	sessions, err := a.client.Sessions(ctx, from, to)
	if err != nil {
		return err
	}
	if len(sessions) == 0 {
		fmt.Fprintln(a.Stdout, "No sessions.")
		return nil
	}
	w := tabwriter.NewWriter(a.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tDATE\tSTART\tLENGTH\tSTATUS\tTAGS")
	for _, s := range sessions {
		start := s.Start.Local()
		tags := strings.Join(s.Tags, ",")
		if r := []rune(tags); len(r) > 32 {
			tags = string(r[:29]) + "..."
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%dm\t%s\t%s\n", s.ID, start.Format(time.DateOnly),
			start.Format("15:04"), s.DurationSeconds/60, s.Status, tags)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	noun := "sessions"
	if len(sessions) == 1 {
		noun = "session"
	}
	fmt.Fprintf(a.Stdout, "Total: %d %s\n", len(sessions), noun)
	return nil
}

func (a *App) config(ctx context.Context, args []string) error {
	sub := "list"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "-h", "-help", "--help", "help":
		return errHelp
	case "list":
		if len(args) > 0 {
			return usagef("config list takes no arguments")
		}
		settings, err := a.client.Config(ctx)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(a.Stdout, 0, 0, 2, ' ', 0)
		for _, s := range settings {
			fmt.Fprintf(w, "%s\t%s\t%s\n", s.Key, s.Value, s.Description)
		}
		return w.Flush()
	case "get":
		if len(args) != 1 {
			return usagef("usage: pomo config get KEY")
		}
		if _, err := config.Lookup(args[0]); err != nil {
			return usageError{err.Error()}
		}
		settings, err := a.client.Config(ctx)
		if err != nil {
			return err
		}
		for _, s := range settings {
			if s.Key == args[0] {
				fmt.Fprintln(a.Stdout, s.Value)
			}
		}
		return nil
	case "set":
		if len(args) != 2 {
			return usagef("usage: pomo config set KEY VALUE")
		}
		if _, err := config.Lookup(args[0]); err != nil {
			return usageError{err.Error()}
		}
		s, err := a.client.SetConfig(ctx, args[0], args[1])
		if err != nil {
			return err
		}
		fmt.Fprintf(a.Stdout, "%s = %s\n", s.Key, s.Value)
		return nil
	}
	return usagef("unknown config command %q", sub)
}
