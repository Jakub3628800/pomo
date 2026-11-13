package daemon

import (
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Jakub3628800/pomo/internal/api"
	"github.com/Jakub3628800/pomo/internal/effects"
	"github.com/Jakub3628800/pomo/internal/store"
)

// fakeClock is a settable clock.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type fixture struct {
	t      *testing.T
	path   string
	clock  *fakeClock
	timer  *Timer
	events []effects.Event
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, path: filepath.Join(t.TempDir(), "sessions.db"),
		clock: &fakeClock{now: time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)}}
	f.restart()
	return f
}

// restart opens the database again with a new timer, like a daemon restart.
func (f *fixture) restart() {
	f.t.Helper()
	st, err := store.Open(f.path)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { st.Close() })
	f.timer, err = NewTimer(st, f.clock.Now, func(e effects.Event) { f.events = append(f.events, e) })
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) kinds() []string {
	var k []string
	for _, e := range f.events {
		k = append(k, e.Kind)
	}
	return k
}

func (f *fixture) must(s api.State, err error) api.State {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f *fixture) state() api.State {
	f.t.Helper()
	return f.must(f.timer.State())
}

func (f *fixture) remaining() time.Duration {
	f.t.Helper()
	s := f.state()
	if s.Session == nil {
		f.t.Fatal("no session")
	}
	return s.Session.Remaining()
}

func TestPauseAndResume(t *testing.T) {
	f := newFixture(t)
	f.must(f.timer.Start(25*time.Minute, []string{"x"}))
	f.clock.Advance(10 * time.Minute)
	if s := f.must(f.timer.Pause()); s.Status != api.Paused {
		t.Fatalf("status = %s", s.Status)
	}
	f.clock.Advance(time.Hour)
	if got := f.remaining(); got != 15*time.Minute {
		t.Fatalf("remaining while paused = %v", got)
	}
	f.must(f.timer.Resume())
	f.clock.Advance(5 * time.Minute)
	if got := f.remaining(); got != 10*time.Minute {
		t.Fatalf("remaining after resume = %v", got)
	}
	f.must(f.timer.Toggle())
	f.must(f.timer.Toggle())
	if want := []string{"started", "paused", "resumed", "paused", "resumed"}; !slices.Equal(f.kinds(), want) {
		t.Fatalf("events = %v, want %v", f.kinds(), want)
	}
}

func TestConflicts(t *testing.T) {
	f := newFixture(t)
	for name, op := range map[string]func() (api.State, error){
		"pause": f.timer.Pause, "resume": f.timer.Resume, "toggle": f.timer.Toggle, "stop": f.timer.Stop,
	} {
		if _, err := op(); !errors.Is(err, ErrConflict) {
			t.Errorf("%s when idle: %v, want conflict", name, err)
		}
	}
	f.must(f.timer.Start(time.Minute, nil))
	if _, err := f.timer.Start(time.Minute, nil); !errors.Is(err, ErrConflict) {
		t.Errorf("start when running: %v", err)
	}
	if _, err := f.timer.Resume(); !errors.Is(err, ErrConflict) {
		t.Errorf("resume when running: %v", err)
	}
	f.must(f.timer.Pause())
	if _, err := f.timer.Pause(); !errors.Is(err, ErrConflict) {
		t.Errorf("pause when paused: %v", err)
	}
}

func TestTickCompletes(t *testing.T) {
	f := newFixture(t)
	f.must(f.timer.Start(time.Minute, nil))
	f.clock.Advance(59 * time.Second)
	f.timer.Tick()
	if f.state().Status != api.Running {
		t.Fatal("completed early")
	}
	f.clock.Advance(time.Second)
	f.timer.Tick()
	if s := f.state(); s.Status != api.Idle {
		t.Fatalf("status after the end = %s", s.Status)
	}
	if want := []string{"started", "completed"}; !slices.Equal(f.kinds(), want) {
		t.Fatalf("events = %v", f.kinds())
	}
}

// After a suspend the first tick comes late; the session still ends at its
// due time, not at the late tick.
func TestCompletionAfterSuspend(t *testing.T) {
	f := newFixture(t)
	start := f.clock.Now()
	f.must(f.timer.Start(25*time.Minute, nil))
	f.clock.Advance(3 * time.Hour)
	f.timer.Tick()
	s, err := f.timer.store.Get(1)
	if err != nil {
		t.Fatal(err)
	}
	if s.Status != store.Completed || !s.End.Equal(start.Add(25*time.Minute)) {
		t.Fatalf("session = %+v, end %v", s, s.End)
	}
}

// A request in the session's last moment sees the session completed, even
// if no tick has run yet.
func TestRequestsExpireFirst(t *testing.T) {
	f := newFixture(t)
	f.must(f.timer.Start(time.Minute, nil))
	f.clock.Advance(2 * time.Minute)
	if _, err := f.timer.Pause(); !errors.Is(err, ErrConflict) {
		t.Fatalf("pause after the end: %v", err)
	}
	if want := []string{"started", "completed"}; !slices.Equal(f.kinds(), want) {
		t.Fatalf("events = %v", f.kinds())
	}
}

func TestStopWhilePausedKeepsPauseTotal(t *testing.T) {
	f := newFixture(t)
	f.must(f.timer.Start(25*time.Minute, nil))
	f.clock.Advance(5 * time.Minute)
	f.must(f.timer.Pause())
	f.clock.Advance(7 * time.Minute)
	f.must(f.timer.Stop())
	s, err := f.timer.store.Get(1)
	if err != nil {
		t.Fatal(err)
	}
	if s.Status != store.Cancelled || s.PausedAt != nil || s.Paused != 7*time.Minute {
		t.Fatalf("session = %+v", s)
	}
}

func TestRestartResumes(t *testing.T) {
	f := newFixture(t)
	f.must(f.timer.Start(25*time.Minute, []string{"x"}))
	f.clock.Advance(10 * time.Minute)
	f.restart()
	if got := f.remaining(); got != 15*time.Minute {
		t.Fatalf("remaining after restart = %v", got)
	}
	f.must(f.timer.Pause())
	// A paused session survives any downtime.
	f.clock.Advance(48 * time.Hour)
	f.restart()
	if s := f.state(); s.Status != api.Paused || s.Session.Remaining() != 15*time.Minute {
		t.Fatalf("state after a long paused downtime = %+v", s)
	}
}

func TestRestartAfterTheEndCancels(t *testing.T) {
	f := newFixture(t)
	f.must(f.timer.Start(25*time.Minute, nil))
	f.clock.Advance(time.Hour)
	f.events = nil
	f.restart()
	if s := f.state(); s.Status != api.Idle {
		t.Fatalf("status = %s", s.Status)
	}
	s, err := f.timer.store.Get(1)
	if err != nil {
		t.Fatal(err)
	}
	if s.Status != store.Cancelled {
		t.Fatalf("status in the database = %s", s.Status)
	}
	// Hooks hear about it, so they can undo what "started" did.
	if want := []string{"stopped"}; !slices.Equal(f.kinds(), want) {
		t.Fatalf("events = %v", f.kinds())
	}
}

func TestWallClockStepsBack(t *testing.T) {
	f := newFixture(t)
	f.must(f.timer.Start(25*time.Minute, nil))
	f.must(f.timer.Pause())
	f.clock.Advance(-time.Hour)
	f.must(f.timer.Resume())
	if got := f.remaining(); got != 25*time.Minute {
		t.Fatalf("remaining = %v", got)
	}
}

func TestStopWhilePausedAfterClockStepsBack(t *testing.T) {
	f := newFixture(t)
	start := f.clock.Now()
	f.must(f.timer.Start(25*time.Minute, nil))
	f.clock.Advance(time.Minute)
	f.must(f.timer.Pause())
	f.clock.Advance(-time.Hour)
	f.must(f.timer.Stop())
	s, err := f.timer.store.Get(1)
	if err != nil {
		t.Fatal(err)
	}
	if s.Paused != 0 || s.End.Before(start) {
		t.Fatalf("session = %+v, end %v", s, s.End)
	}
}

// Ended sessions keep the time they had left; it doesn't change later.
func TestRemainingFreezesAtTheEnd(t *testing.T) {
	f := newFixture(t)
	f.must(f.timer.Start(25*time.Minute, nil))
	f.clock.Advance(5 * time.Minute)
	st := f.must(f.timer.Stop())
	if st.Session.Remaining() != 20*time.Minute {
		t.Fatalf("remaining at stop = %v", st.Session.Remaining())
	}
	f.clock.Advance(time.Hour)
	s, err := f.timer.store.Get(1)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.timer.Session(s).Remaining(); got != 20*time.Minute {
		t.Fatalf("remaining an hour later = %v", got)
	}
}

// A status request after a suspend sees the session completed even before
// the next tick.
func TestStateExpiresFirst(t *testing.T) {
	f := newFixture(t)
	f.must(f.timer.Start(time.Minute, nil))
	f.clock.Advance(time.Hour)
	if s := f.state(); s.Status != api.Idle {
		t.Fatalf("status = %s", s.Status)
	}
}

func TestSubscribe(t *testing.T) {
	f := newFixture(t)
	states, cancel := f.timer.Subscribe()
	defer cancel()
	if s := <-states; s.Status != api.Idle {
		t.Fatalf("first state = %+v", s)
	}
	f.must(f.timer.Start(time.Minute, nil))
	f.must(f.timer.Pause())
	// The subscriber did not read in between; only the newest state is kept.
	if s := <-states; s.Event != effects.Paused {
		t.Fatalf("state = %+v, want the pause", s)
	}
	f.must(f.timer.Resume())
	<-states
	f.clock.Advance(time.Second)
	f.timer.Tick()
	if s := <-states; s.Event != "" || s.Session.Remaining() != 59*time.Second {
		t.Fatalf("tick state = %+v", s)
	}
}
