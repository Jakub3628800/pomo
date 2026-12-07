# pomo design

`pomo` is a Pomodoro timer split into a long-running daemon and a thin CLI.
The daemon owns all state and all side effects. The CLI only sends requests
over a unix socket and renders the replies. Sessions survive closed
terminals, and you can drive them from a terminal, sway key bindings or a
waybar click.

It replaces an earlier single-file bash script, whose data was migrated
once by hand; its schema is not kept.

## Goals

- A session ends only through an explicit command, completion, or a daemon
  that was down past the session's end. Closing a terminal never affects it.
- The daemon is effectively stateless. All session state lives in SQLite, so
  a crash or restart resumes the running session from the database.
- Few dependencies: the Go standard library plus `github.com/mattn/go-sqlite3`.
- Reusable by others: no personal paths, XDG locations, and side effects that
  extend through a hook.
- The local unix socket needs no authentication. The protocol is plain HTTP,
  so a remote daemon (TCP, TLS and a token) can be added later without
  changing the handlers.

## Non-goals (for now)

- Pause history. Only the current pause state is stored.
- Breaks and pomodoro cycles.
- Remote daemons and authentication.

## Layout

```
cmd/pomo           main: os.Exit(cli.Main())
internal/store     SQLite: migrations, sessions, settings
internal/config    setting keys, defaults, validation
internal/daemon    Timer state machine, HTTP handlers, event stream, tick loop
internal/effects   ordered dispatcher; notify-send, playerctl, user hook
internal/api       JSON types shared by daemon and client
internal/client    HTTP-over-unix-socket client, event stream reader
internal/cli       commands, attached view, status/waybar output, terminal ioctls
internal/paths     XDG path resolution
contrib/           systemd unit, waybar/sway snippets, example hook
```

## Data model

```sql
CREATE TABLE sessions (
    id               INTEGER PRIMARY KEY,
    start_time       TEXT    NOT NULL,           -- UTC, 2006-01-02T15:04:05Z
    end_time         TEXT,
    duration_seconds INTEGER NOT NULL CHECK (duration_seconds > 0),
    status           TEXT    NOT NULL CHECK (status IN ('running', 'completed', 'cancelled')),
    tags             TEXT    NOT NULL DEFAULT '', -- comma-separated
    paused_at        TEXT,                       -- set while paused
    paused_seconds   INTEGER NOT NULL DEFAULT 0 CHECK (paused_seconds >= 0),
    CHECK ((status = 'running') = (end_time IS NULL)),
    CHECK (paused_at IS NULL OR status = 'running')
);
CREATE UNIQUE INDEX sessions_one_running ON sessions(status) WHERE status = 'running';
CREATE INDEX sessions_start ON sessions(start_time);
CREATE TABLE config (key TEXT PRIMARY KEY, value TEXT NOT NULL);
```

- Timestamps are fixed-width UTC strings, so string order is time order.
  Whole seconds only.
- A paused session is still `running`, with `paused_at` set.
- Elapsed time is `(end_time, else paused_at, else now) - start_time -
  paused_seconds`.
  Resuming adds the pause to `paused_seconds`. Stopping while paused does
  the same, so the total stays right.
- Settings store only overrides; defaults live in code.
- Schema changes are numbered migrations tracked with `PRAGMA user_version`,
  each in its own transaction. A database newer than the binary is refused.

## Daemon

- **Startup:** set umask 077, so the socket, database and journal are
  private. Take an exclusive `flock` on `<db>.lock`, so two daemons never
  share a database. A socket that still answers belongs to another daemon
  (maybe with another database) and is left alone. A dead one is replaced,
  and a path that is not a socket is an error.
- **Protocol:** HTTP and JSON over the socket with `net/http`; the endpoints
  are listed in `internal/api`. Every response carries a `Pomo-Version`
  header, so `pomo --version` can spot a daemon left running after an
  upgrade. Unknown JSON fields are ignored, so versions a step apart still
  work. Client requests time out after 10 s, so a stuck daemon can't hang a
  key binding. `GET /events` is a server-sent event stream
  of full states. It sends the current state, every change, and a snapshot
  each second while a session runs. Shutdown cancels the streams first, so
  it doesn't wait for them. A per-write deadline drops clients that stopped
  reading, and shutdown force-closes whatever is still stuck after 5 s.
- **Timer:** one mutex covers check expiry, write to the database, update
  the cached row, and publish. Each request, status reads and new
  subscriptions included, first completes a session whose time is up, so a
  stop in the last second can't race the ticker. End times are clamped so a
  backward clock step can't store a negative pause or an end before the
  start.
- **Restart:** the running session is loaded again. If its time ran out
  while no daemon was running, it is cancelled and a `stopped` event is
  emitted, so hooks can undo what they did on `started`. A paused session
  survives any downtime.
- **SIGTERM** leaves the running session in the database.

### Timing

The daemon reads the wall clock in whole seconds. Truncating also drops Go's
monotonic clock reading, which stops during suspend, so time asleep counts as
elapsed. A ticker aligned just after each wall-clock second checks for
completion, so clients' countdowns never skip a second. A session that
completes on a late tick, after a suspend, records its due time as
`end_time`, not the tick time.

### Events and side effects

The timer emits `started`, `paused`, `resumed`, `stopped` and `completed`.
Each handler has its own queue and sees events one at a time, in order, so a
quick pause and resume reaches the player in the right order. Handlers don't
wait for each other, so a hung notification server can't delay the hook.
Each call has a timeout, and a hung command is killed with its whole process
group. Failures are logged to the journal and never affect the timer.

- **notify:** `notify-send`, so it works with any freedesktop notification
  server. Only a session that runs out is notified: completion, and the
  `stopped` event at startup for a session that ran out while the daemon
  was down (the only `stopped` event with no time left). Start, pause,
  resume and stop follow a command the user just gave. The notification is
  critical, and replaces the previous one through `--replace-id`. Bodies
  are markup-escaped.
- **music:** `playerctl` (MPRIS): play on start and resume, pause on pause,
  stop at the end.
- **hook:** `$XDG_CONFIG_HOME/pomo/hook`, one executable for all events,
  with the event in `POMO_*` environment variables. It is skipped unless it
  is executable. The daemon logs its output to the journal, reading the pipe
  in the background, so a child the hook leaves running doesn't hold it up.

## CLI

- No subcommand: start a session and attach. With no flags and a session
  already running, it attaches instead. With flags it fails, so it never
  quietly ignores `-d`.
- The attached view renders the daemon's per-second snapshots; it keeps no
  timer of its own. `q`, Ctrl-D and Ctrl-C detach; `s` stops. Esc is not a
  key, because arrow keys start with it. Ctrl-Z restores the terminal and
  `fg` takes it back.
- `status --follow` outlives the daemon. It shows idle while the daemon is
  unreachable and reconnects, because waybar starts it once at login.
- `list` turns local dates into UTC instants on the client side
  (`time.Local`, with `AddDate` across DST). The daemon only sees
  `[from, to)`.
- Failed state-changing commands are also sent as notifications when stderr
  is not a terminal, because nobody sees stderr under a key binding.

## Testing

- The `store` and `daemon.Timer` tests use a temporary database and a fake
  clock. They cover suspend, restarts, downtime, clock steps and races
  against expiry.
- The end-to-end tests run `daemon.Run` in-process on a short temporary
  socket, with a fake clock and a tick channel. The real CLI drives the
  daemon, with stub `notify-send`/`playerctl` on `PATH`. The attached view
  runs on a real pseudo-terminal.
- Tests never touch the user's database or socket.
