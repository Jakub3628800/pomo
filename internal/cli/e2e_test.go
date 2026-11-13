package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/Jakub3628800/pomo/internal/api"
	"github.com/Jakub3628800/pomo/internal/daemon"
)

func TestMain(m *testing.M) {
	log.SetOutput(io.Discard) // daemon chatter
	// Run in a zone with DST and an offset, so UTC slips show. time.Local is
	// set before any goroutine starts, to keep the race detector happy.
	if zone, err := time.LoadLocation("America/New_York"); err == nil {
		time.Local = zone
	}
	os.Exit(m.Run())
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Set(t time.Time) {
	c.mu.Lock()
	c.now = t
	c.mu.Unlock()
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// world is a daemon with its own directory, clock and stubbed desktop tools.
type world struct {
	t      *testing.T
	dir    string
	env    map[string]string
	clock  *fakeClock
	ticks  chan time.Time
	stop   context.CancelFunc
	done   chan error
	notify []string // CLI error notifications
}

func newWorld(t *testing.T) *world {
	// Unix socket paths are limited to 108 bytes, so avoid t.TempDir's long
	// names.
	dir, err := os.MkdirTemp("", "pomo")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// Stubs log their arguments; notify-send prints an id like the real one.
	for name, extra := range map[string]string{"notify-send": "echo 42", "playerctl": ""} {
		script := fmt.Sprintf("#!/bin/sh\necho \"%s $*\" >>%q\n%s\n", name, filepath.Join(dir, "effects.log"), extra)
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	w := &world{
		t:   t,
		dir: dir,
		env: map[string]string{
			"HOME":            dir,
			"POMO_SOCKET":     filepath.Join(dir, "s"),
			"XDG_DATA_HOME":   filepath.Join(dir, "data"),
			"XDG_CONFIG_HOME": filepath.Join(dir, "config"),
		},
		clock: &fakeClock{now: time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)},
		ticks: make(chan time.Time),
	}
	w.start()
	t.Cleanup(w.shutdown)
	return w
}

func (w *world) start() {
	ctx, stop := context.WithCancel(context.Background())
	w.stop, w.done = stop, make(chan error, 1)
	go func() {
		w.done <- daemon.Run(ctx, daemon.Options{
			DB:     filepath.Join(w.env["XDG_DATA_HOME"], "pomo", "sessions.db"),
			Socket: w.env["POMO_SOCKET"],
			Hook:   filepath.Join(w.env["XDG_CONFIG_HOME"], "pomo", "hook"),
			Clock:  w.clock.Now,
			Ticks:  w.ticks,
		})
	}()
	// Wait for the socket.
	for i := 0; ; i++ {
		if _, err := os.Stat(w.env["POMO_SOCKET"]); err == nil {
			return
		}
		if i == 500 {
			w.t.Fatal("daemon did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// shutdown stops the daemon; its queued side effects have run when it returns.
func (w *world) shutdown() {
	if w.stop == nil {
		return
	}
	w.stop()
	if err := <-w.done; err != nil {
		w.t.Errorf("daemon: %v", err)
	}
	w.stop = nil
}

// tick advances the clock and lets the daemon handle a tick. The second
// send returns only after the first tick was handled.
func (w *world) tick(d time.Duration) {
	w.clock.Advance(d)
	w.ticks <- w.clock.Now()
	w.ticks <- w.clock.Now()
}

func (w *world) app(stdin io.Reader, stdout, stderr io.Writer) *App {
	return &App{
		Stdin: stdin, Stdout: stdout, Stderr: stderr,
		Getenv: func(k string) string { return w.env[k] },
		Now:    w.clock.Now,
		Notify: func(summary, body string) { w.notify = append(w.notify, summary+": "+body) },
	}
}

// run runs pomo and returns its exit code and output.
func (w *world) run(args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = w.app(strings.NewReader(""), &out, &errOut).Run(context.Background(), args)
	return code, out.String(), errOut.String()
}

// ok runs pomo, expecting success, and returns its output.
func (w *world) ok(args ...string) string {
	w.t.Helper()
	code, out, errOut := w.run(args...)
	if code != 0 {
		w.t.Fatalf("pomo %v: exit %d, stderr %q", args, code, errOut)
	}
	return out
}

// waitStatus waits until pomo status prints want.
func (w *world) waitStatus(want string) {
	w.t.Helper()
	for i := 0; i < 500; i++ {
		if w.ok("status") == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	w.t.Fatalf("status never became %q", want)
}

func (w *world) effects() string {
	data, _ := os.ReadFile(filepath.Join(w.dir, "effects.log"))
	return string(data)
}

func TestCommands(t *testing.T) {
	w := newWorld(t)
	if got := w.ok("status"); got != "idle\n" {
		t.Errorf("status = %q", got)
	}
	if got := w.ok("start", "-d", "30", "-t", "deep", "--tag=work"); got != "Started a 30-minute session.\n" {
		t.Errorf("start = %q", got)
	}
	w.tick(65 * time.Second)
	if got := w.ok("status"); got != "running 28:55 deep,work\n" {
		t.Errorf("status = %q", got)
	}
	if got := w.ok("pause"); got != "Paused with 28:55 left.\n" {
		t.Errorf("pause = %q", got)
	}
	w.tick(time.Hour)
	if got := w.ok("pause", "--toggle"); got != "Resumed with 28:55 left.\n" {
		t.Errorf("toggle = %q", got)
	}
	w.ok("pause", "--toggle")
	if got := w.ok("unpause"); got != "Resumed with 28:55 left.\n" {
		t.Errorf("unpause = %q", got)
	}
	if got := w.ok("stop"); got != "Stopped with 28:55 left.\n" {
		t.Errorf("stop = %q", got)
	}
	w.ok("start", "-d", "1")
	w.tick(time.Minute)
	if got := w.ok("status"); got != "idle\n" {
		t.Errorf("status after completion = %q", got)
	}
	list := w.ok("--today")
	for _, want := range []string{"cancelled  deep,work", "completed", "Total: 2 sessions"} {
		if !strings.Contains(list, want) {
			t.Errorf("list lacks %q:\n%s", want, list)
		}
	}
	w.shutdown()
	want := `notify-send --app-name=pomo --print-id --expire-time=3000 -- Pomodoro started 30 min · deep, work
notify-send --app-name=pomo --print-id --expire-time=3000 --replace-id=42 -- Pomodoro paused 28:55 left
notify-send --app-name=pomo --print-id --expire-time=3000 --replace-id=42 -- Pomodoro resumed 28:55 left
notify-send --app-name=pomo --print-id --expire-time=3000 --replace-id=42 -- Pomodoro paused 28:55 left
notify-send --app-name=pomo --print-id --expire-time=3000 --replace-id=42 -- Pomodoro resumed 28:55 left
notify-send --app-name=pomo --print-id --replace-id=42 -- Pomodoro stopped 28:55 left
notify-send --app-name=pomo --print-id --expire-time=3000 --replace-id=42 -- Pomodoro started 1 min
notify-send --app-name=pomo --print-id --urgency=critical --replace-id=42 -- Pomodoro done 1 min
`
	if got := w.effects(); got != want {
		t.Errorf("effects:\n%s\nwant:\n%s", got, want)
	}
}

func TestErrors(t *testing.T) {
	w := newWorld(t)
	for _, c := range []struct {
		args []string
		code int
		err  string
	}{
		{[]string{"pause"}, 1, "pomo: no session is running\n"},
		{[]string{"bogus"}, 2, "pomo: unknown command \"bogus\"\nRun 'pomo --help' for usage.\n"},
		{[]string{"start", "-d", "0"}, 2, "pomo: duration must be between 1 and 1440 minutes\nRun 'pomo --help' for usage.\n"},
		{[]string{"start", "-t", "a,b"}, 2, "pomo: invalid value \"a,b\" for flag -t: tag \"a,b\" must not contain commas or control characters\nRun 'pomo --help' for usage.\n"},
		{[]string{"stop", "now"}, 2, "pomo: stop takes no arguments\nRun 'pomo --help' for usage.\n"},
		{[]string{"list", "--after", "2026-02-30"}, 2, "pomo: invalid date \"2026-02-30\"; expected YYYY-MM-DD\nRun 'pomo --help' for usage.\n"},
		{[]string{"config", "set", "notifications_enabled", "maybe"}, 1, "pomo: value must be true or false, got \"maybe\"\n"},
		{[]string{"config", "get", "nope"}, 2, "pomo: unknown config key \"nope\"\nRun 'pomo --help' for usage.\n"},
		{[]string{"-d", "5"}, 1, "pomo: following a session needs a terminal; use 'pomo start' instead\n"},
	} {
		code, out, errOut := w.run(c.args...)
		if code != c.code || errOut != c.err || out != "" {
			t.Errorf("pomo %v = %d, %q, %q; want %d, %q", c.args, code, out, errOut, c.code, c.err)
		}
	}
	// Failed state changes are notified, since stderr is no terminal and the
	// command may come from a key binding. Other commands are not.
	for i, want := range []string{"pomo pause failed", "pomo start failed", "pomo start failed", "pomo stop failed"} {
		if i >= len(w.notify) || !strings.HasPrefix(w.notify[i], want+": ") {
			t.Errorf("notifications = %q", w.notify)
			break
		}
	}

	w.shutdown()
	w.notify = nil
	code, _, errOut := w.run("stop")
	if code != 3 || !strings.Contains(errOut, "the pomo daemon is not running") {
		t.Errorf("stop without daemon = %d, %q", code, errOut)
	}
	if len(w.notify) != 1 {
		t.Errorf("notifications = %q", w.notify)
	}
}

func TestDefaultDurationAndConfig(t *testing.T) {
	w := newWorld(t)
	if got := w.ok("config", "set", "default_duration_minutes", " 50 "); got != "default_duration_minutes = 50\n" {
		t.Errorf("config set = %q", got)
	}
	if got := w.ok("config", "get", "default_duration_minutes"); got != "50\n" {
		t.Errorf("config get = %q", got)
	}
	w.ok("config", "set", "notifications_enabled", "off")
	w.ok("config", "set", "music_control_enabled", "on")
	if got := w.ok("start"); got != "Started a 50-minute session.\n" {
		t.Errorf("start = %q", got)
	}
	w.ok("pause")
	w.ok("stop")
	w.shutdown()
	if got, want := w.effects(), "playerctl play\nplayerctl pause\nplayerctl stop\n"; got != want {
		t.Errorf("effects = %q, want %q", got, want)
	}
}

func TestHook(t *testing.T) {
	w := newWorld(t)
	hook := filepath.Join(w.env["XDG_CONFIG_HOME"], "pomo", "hook")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\necho \"$POMO_EVENT $POMO_SESSION_ID $POMO_DURATION_SECONDS $POMO_REMAINING_SECONDS $POMO_TAGS\" >>%q\n",
		filepath.Join(w.dir, "hook.log"))
	if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	w.ok("config", "set", "notifications_enabled", "false")
	w.ok("start", "-d", "2", "-t", "a", "-t", "b")
	w.tick(30 * time.Second)
	w.ok("pause")
	w.ok("unpause")
	w.tick(90 * time.Second)
	w.shutdown()
	data, _ := os.ReadFile(filepath.Join(w.dir, "hook.log"))
	want := "started 1 120 120 a,b\npaused 1 120 90 a,b\nresumed 1 120 90 a,b\ncompleted 1 120 0 a,b\n"
	if string(data) != want {
		t.Errorf("hook log = %q, want %q", data, want)
	}
}

func TestDaemonRestart(t *testing.T) {
	w := newWorld(t)
	w.ok("start", "-d", "10")
	w.tick(4 * time.Minute)
	w.shutdown()
	w.clock.Advance(time.Minute) // time passes while the daemon is down
	w.start()
	if got := w.ok("status"); got != "running 05:00\n" {
		t.Errorf("status after restart = %q", got)
	}
	w.shutdown()
	w.clock.Advance(time.Hour)
	w.start()
	if got := w.ok("status"); got != "idle\n" {
		t.Errorf("status after a long downtime = %q", got)
	}
	if list := w.ok("list"); !strings.Contains(list, "cancelled") {
		t.Errorf("list = %q", list)
	}
}

// lineReader collects output lines written by a command running in the
// background.
func lineReader(t *testing.T) (io.Writer, func() string) {
	r, wr := io.Pipe()
	t.Cleanup(func() { wr.Close() })
	lines := make(chan string, 100)
	go func() {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	return wr, func() string {
		t.Helper()
		select {
		case l := <-lines:
			return l
		case <-time.After(5 * time.Second):
			t.Fatal("no output")
			return ""
		}
	}
}

func TestStatusFollowWaybar(t *testing.T) {
	w := newWorld(t)
	out, next := lineReader(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int)
	go func() { done <- w.app(nil, out, io.Discard).Run(ctx, []string{"status", "--follow", "--waybar"}) }()
	if got := next(); got != `{"text":"","alt":"idle","class":"idle","tooltip":"","percentage":0}` {
		t.Errorf("idle = %s", got)
	}
	w.ok("start", "-d", "1", "-t", "<b>&")
	var v struct{ Text, Alt, Tooltip string }
	if err := json.Unmarshal([]byte(next()), &v); err != nil {
		t.Fatal(err)
	}
	if v.Text != "01:00" || v.Alt != "running" || !strings.Contains(v.Tooltip, "&lt;b&gt;&amp;") {
		t.Errorf("running = %+v", v)
	}
	w.tick(15 * time.Second)
	if got := next(); !strings.Contains(got, `"text":"00:45"`) || !strings.Contains(got, `"percentage":25`) {
		t.Errorf("after a tick = %s", got)
	}
	w.ok("pause")
	if got := next(); !strings.Contains(got, `"alt":"paused"`) {
		t.Errorf("paused = %s", got)
	}
	// The follower outlives the daemon and reconnects to a new one.
	w.shutdown()
	if got := next(); !strings.Contains(got, `"alt":"idle"`) {
		t.Errorf("daemon down = %s", got)
	}
	w.start()
	if got := next(); !strings.Contains(got, `"alt":"paused"`) {
		t.Errorf("after reconnect = %s", got)
	}
	cancel()
	if code := <-done; code != 0 {
		t.Errorf("exit = %d", code)
	}
}

func TestStatusJSON(t *testing.T) {
	w := newWorld(t)
	w.ok("start", "-d", "5")
	var s api.State
	if err := json.Unmarshal([]byte(w.ok("status", "--json")), &s); err != nil {
		t.Fatal(err)
	}
	if s.Status != api.Running || s.Session.RemainingSeconds != 300 || s.Session.DurationSeconds != 300 {
		t.Errorf("status = %+v", s)
	}
}

// A second daemon must not take over a live socket, even with another
// database, nor delete a file that isn't a socket.
func TestSocketProtection(t *testing.T) {
	w := newWorld(t)
	err := daemon.Run(context.Background(), daemon.Options{
		DB: filepath.Join(w.dir, "other.db"), Socket: w.env["POMO_SOCKET"], Clock: w.clock.Now, Ticks: w.ticks,
	})
	if err == nil || !strings.Contains(err.Error(), "another pomo daemon is listening") {
		t.Errorf("second daemon = %v", err)
	}
	if got := w.ok("status"); got != "idle\n" {
		t.Errorf("first daemon after the attempt: %q", got)
	}
	file := filepath.Join(w.dir, "file")
	os.WriteFile(file, []byte("keep"), 0o600)
	err = daemon.Run(context.Background(), daemon.Options{
		DB: filepath.Join(w.dir, "third.db"), Socket: file, Clock: w.clock.Now, Ticks: w.ticks,
	})
	if data, _ := os.ReadFile(file); err == nil || string(data) != "keep" {
		t.Errorf("daemon on a regular file = %v, file now %q", err, data)
	}
}

func TestListLocalDates(t *testing.T) {
	if time.Local.String() != "America/New_York" {
		t.Skip("no America/New_York zone")
	}
	w := newWorld(t)
	// DST starts in New York on 2026-03-08 at 02:00 local time (07:00 UTC).
	w.clock.Set(time.Date(2026, 3, 8, 4, 59, 0, 0, time.UTC)) // 23:59 local, the 7th
	w.ok("start", "-d", "1", "-t", "first")
	w.tick(time.Minute)
	w.clock.Set(time.Date(2026, 3, 9, 3, 59, 0, 0, time.UTC)) // 23:59 local, the 8th (-04:00)
	w.ok("start", "-d", "1", "-t", "second")
	w.tick(time.Minute)
	w.clock.Set(time.Date(2026, 3, 9, 4, 0, 0, 0, time.UTC)) // 00:00 local, the 9th
	w.ok("start", "-d", "1", "-t", "third")
	list := w.ok("list", "--after", "2026-03-08", "--before", "2026-03-08")
	if !strings.Contains(list, "2026-03-08  23:59") || !strings.Contains(list, "Total: 1 session") {
		t.Errorf("list of the 8th:\n%s", list)
	}
	if list := w.ok("--today"); !strings.Contains(list, "third") || !strings.Contains(list, "Total: 1 session") {
		t.Errorf("today:\n%s", list)
	}
}

func TestHelp(t *testing.T) {
	w := newWorld(t)
	for _, args := range [][]string{{"--help"}, {"help"}, {"start", "--help"}, {"list", "-h"}, {"status", "--help"},
		{"stop", "--help"}, {"attach", "-h"}, {"config", "--help"}} {
		if code, out, _ := w.run(args...); code != 0 || !strings.HasPrefix(out, "pomo - ") {
			t.Errorf("pomo %v = %d, %.20q", args, code, out)
		}
	}
	if out := w.ok("--version"); !strings.Contains(out, "pomo (devel)\ndaemon (devel)\n") {
		t.Errorf("version = %q", out)
	}
}

// pty opens a pseudo-terminal pair.
func pty(t *testing.T) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminals: %v", err)
	}
	var unlock int32
	var n uint32
	if err := ioctl(master.Fd(), syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); err != nil {
		t.Fatal(err)
	}
	if err := ioctl(master.Fd(), syscall.TIOCGPTN, unsafe.Pointer(&n)); err != nil {
		t.Fatal(err)
	}
	slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	ws := struct{ Row, Col, X, Y uint16 }{24, 80, 0, 0}
	ioctl(slave.Fd(), syscall.TIOCSWINSZ, unsafe.Pointer(&ws))
	t.Cleanup(func() { master.Close(); slave.Close() })
	return master, slave
}

// terminal runs pomo on a pseudo-terminal in the background.
type terminal struct {
	t      *testing.T
	master *os.File
	mu     sync.Mutex
	out    strings.Builder
	code   chan int
}

func (w *world) terminal(args ...string) *terminal {
	master, slave := pty(w.t)
	term := &terminal{t: w.t, master: master, code: make(chan int, 1)}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := master.Read(buf)
			term.mu.Lock()
			term.out.Write(buf[:n])
			term.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	app := w.app(slave, slave, slave)
	go func() { term.code <- app.Run(context.Background(), args) }()
	return term
}

// wait waits until the output contains s.
func (term *terminal) wait(s string) {
	term.t.Helper()
	for i := 0; i < 500; i++ {
		term.mu.Lock()
		found := strings.Contains(term.out.String(), s)
		term.mu.Unlock()
		if found {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	term.mu.Lock()
	defer term.mu.Unlock()
	term.t.Fatalf("output lacks %q:\n%q", s, term.out.String())
}

func (term *terminal) press(keys string) {
	term.t.Helper()
	if _, err := term.master.WriteString(keys); err != nil {
		term.t.Fatal(err)
	}
}

func (term *terminal) exit() int {
	term.t.Helper()
	select {
	case code := <-term.code:
		return code
	case <-time.After(5 * time.Second):
		term.t.Fatal("pomo did not exit")
		return -1
	}
}

func TestAttachKeys(t *testing.T) {
	w := newWorld(t)
	term := w.terminal("-d", "2", "-t", "x")
	term.wait("02:00  x")
	w.tick(30 * time.Second)
	term.wait("01:30  x\r\n  [############--------")
	term.press("p")
	term.wait("01:30 paused")
	if got := w.ok("status"); got != "paused 01:30 x\n" {
		t.Errorf("status = %q", got)
	}
	term.press(" ")
	w.waitStatus("running 01:30 x\n")
	term.press("\x1b[A") // an arrow key must not detach
	w.tick(time.Second)
	term.wait("01:29  x")
	term.press("s")
	term.wait("01:29 stopped  x")
	if code := term.exit(); code != 0 {
		t.Errorf("exit = %d", code)
	}
}

func TestAttachDetachAndComplete(t *testing.T) {
	w := newWorld(t)
	// Bare pomo starts a session with the default duration.
	term := w.terminal()
	term.wait("25:00")
	term.press("q")
	term.wait("Detached; the session keeps running.")
	if code := term.exit(); code != 0 {
		t.Errorf("exit = %d", code)
	}
	if got := w.ok("status"); got != "running 25:00\n" {
		t.Errorf("status after detach = %q", got)
	}
	// Bare pomo with a session running attaches to it.
	term = w.terminal()
	term.wait("25:00")
	w.tick(25 * time.Minute)
	term.wait("00:00 completed")
	if code := term.exit(); code != 0 {
		t.Errorf("exit = %d", code)
	}
	// With flags, a running session is an error rather than an attach.
	w.ok("start")
	term = w.terminal("-d", "5")
	if code := term.exit(); code != 1 {
		t.Errorf("exit = %d", code)
	}
	term.wait("a session is already running")
}

func TestAttachWhenIdle(t *testing.T) {
	w := newWorld(t)
	term := w.terminal("attach")
	if code := term.exit(); code != 1 {
		t.Errorf("exit = %d", code)
	}
	term.wait("no session is running")
}
