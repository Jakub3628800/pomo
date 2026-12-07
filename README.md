# pomo

A Pomodoro timer for Linux desktops, split into a daemon that owns the timer
and a small command-line client. Sessions survive closed terminals, and you
can drive them from a terminal, key bindings or a status bar.

```
$ pomo -d 30 -t writing        # start a session and watch it
  24:13  writing
  [##########----------------------------------------]

  p/space pause   s stop   q detach
```

- **The daemon** keeps all state in SQLite. It resumes a running session
  after a restart or crash, sends desktop notifications, can pause your music
  with the session, and runs a hook of your own on every event.
- **The client** talks to the daemon over a unix socket. Most commands return
  immediately, so they work well from key bindings.
- **A waybar module** shows the countdown, hides when idle, and pauses on
  click.

Requirements: Linux, Go, and a C compiler (the SQLite driver uses cgo).
Optional: `notify-send` for notifications, `playerctl` for music control.

## Install

```sh
go install github.com/Jakub3628800/pomo/cmd/pomo@latest   # installs to ~/go/bin
cp contrib/pomo.service ~/.config/systemd/user/   # check ExecStart's path
systemctl --user daemon-reload
systemctl --user enable --now pomo
```

The daemon starts at login and runs until `systemctl --user stop pomo`.

## Usage

```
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
pomo config [list] | get KEY | set KEY VALUE
pomo d | daemon                 run the daemon (for systemd)
```

In the attached view, `p` or space toggles pause, `s` stops the session, and
`q` or Ctrl-C detach. Detaching leaves the session running.

`pomo --today` is short for `pomo list --today`. `pomo --version` shows the
client's and the daemon's versions; after upgrading, restart the daemon with
`systemctl --user restart pomo`.

Exit codes: 0 success, 1 failure (such as pausing when nothing runs), 2 bad
usage, 3 daemon not running. When a command that changes the timer fails and
stderr is not a terminal (for example under a key binding), the error is also
sent as a desktop notification.

### Settings

| Key | Default | |
|---|---|---|
| `default_duration_minutes` | 25 | session length without `-d` |
| `notifications_enabled` | true | notify when a session runs out |
| `music_control_enabled` | false | `playerctl` play/pause/stop with the session |

Only a session that runs out is notified; start, pause, resume and stop are
not, since you just ran the command. The notification is sent as critical,
which servers usually keep until dismissed. A session that ran out while the
daemon was down is notified when the daemon starts again. Each notification
replaces the previous one.

### Files

| | Default | Override |
|---|---|---|
| database | `$XDG_DATA_HOME/pomo/sessions.db` | `POMO_DB_PATH` (daemon) |
| socket | `$XDG_RUNTIME_DIR/pomo.sock` | `POMO_SOCKET` |
| hook | `$XDG_CONFIG_HOME/pomo/hook` | |

## Desktop integration

- **waybar:** see [contrib/waybar.jsonc](contrib/waybar.jsonc). It shows
  `🍅 12:34` while running and `⏸ 12:34` while paused. Click to pause or
  resume; right-click to stop.
- **sway:** see [contrib/sway.conf](contrib/sway.conf) for key bindings.
- **Hooks:** if `$XDG_CONFIG_HOME/pomo/hook` is executable, the daemon runs
  it on every event with `POMO_EVENT`, `POMO_SESSION_ID`,
  `POMO_DURATION_SECONDS`, `POMO_REMAINING_SECONDS` and `POMO_TAGS` set.
  [contrib/hook.example](contrib/hook.example) turns on mako's
  do-not-disturb mode during sessions. Hooks run in the systemd user
  manager's environment, and their output goes to the journal
  (`journalctl --user -u pomo`).

Notifications go through D-Bus, which the systemd user manager always
reaches, so they work with any freedesktop notification server: mako, dunst,
swaync and others.

## Development

```sh
go test -race ./...
```

The tests run the daemon in-process on a temporary socket with a fake clock
and stub desktop tools. They never touch your real database or socket. See
[DESIGN.md](DESIGN.md) for how it fits together.
