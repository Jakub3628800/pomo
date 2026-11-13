// Package daemon runs pomo's timer and serves it over HTTP on a unix socket.
package daemon

import (
	"errors"
	"log"
	"sync"
	"time"

	"github.com/Jakub3628800/pomo/internal/api"
	"github.com/Jakub3628800/pomo/internal/effects"
	"github.com/Jakub3628800/pomo/internal/store"
)

// ErrConflict marks requests that don't fit the current state, such as
// pausing when nothing runs.
var ErrConflict = errors.New("conflict")

type conflictError string

func (e conflictError) Error() string        { return string(e) }
func (e conflictError) Is(target error) bool { return target == ErrConflict }

const (
	errIdle    = conflictError("no session is running")
	errRunning = conflictError("a session is already running")
	errPaused  = conflictError("the session is already paused")
	errActive  = conflictError("the session is not paused")
)

// Timer is the session state machine. The database is the source of truth:
// every change is written there first, and the in-memory session is the row
// as read back. Timer is safe for concurrent use.
type Timer struct {
	store *store.Store
	clock func() time.Time
	emit  func(effects.Event)

	mu   sync.Mutex
	cur  *store.Session // the running session, or nil
	subs map[chan api.State]struct{}
}

// NewTimer loads the running session from st. A session whose time ran out
// while no daemon was watching it is cancelled, because nobody saw it end.
// emit receives every state change, for side effects; it must not block.
func NewTimer(st *store.Store, clock func() time.Time, emit func(effects.Event)) (*Timer, error) {
	t := &Timer{store: st, clock: clock, emit: emit, subs: map[chan api.State]struct{}{}}
	cur, err := st.Running()
	if err != nil {
		return nil, err
	}
	t.cur = cur
	if cur != nil && cur.Remaining(t.now()) <= 0 {
		if _, err := t.finish(store.Cancelled, t.now(), effects.Stopped); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// now is the current wall-clock time in whole seconds, matching what the
// database stores. Truncate also drops Go's monotonic clock reading, which
// stops during suspend, so time asleep counts as elapsed.
func (t *Timer) now() time.Time { return t.clock().UTC().Truncate(time.Second) }

// State returns a snapshot of the timer.
func (t *Timer) State() (api.State, error) {
	return t.do(func() (api.State, error) { return t.state(t.cur, ""), nil })
}

// Session converts a stored session for the API.
func (t *Timer) Session(s *store.Session) *api.Session {
	return &api.Session{
		ID:               s.ID,
		Start:            s.Start,
		End:              s.End,
		DurationSeconds:  int(s.Duration / time.Second),
		Status:           s.Status,
		Tags:             s.Tags,
		Paused:           s.PausedAt != nil,
		RemainingSeconds: int(s.Remaining(t.now()) / time.Second),
	}
}

// state builds a State for s; the timer is idle unless s is still running.
func (t *Timer) state(s *store.Session, event string) api.State {
	st := api.State{Status: api.Idle, Event: event}
	if s == nil {
		return st
	}
	st.Session = t.Session(s)
	if s.Status == store.Running {
		st.Status = api.Running
		if s.PausedAt != nil {
			st.Status = api.Paused
		}
	}
	return st
}

// publish sends a state to every subscriber. The caller holds t.mu.
func (t *Timer) publish(st api.State) {
	for ch := range t.subs {
		// Each subscriber buffers one state; a slow one loses the older
		// state, never the newest.
		select {
		case <-ch:
		default:
		}
		ch <- st
	}
}

// save writes s, then tells subscribers and effects about the event. The
// caller holds t.mu.
func (t *Timer) save(s *store.Session, event string) (api.State, error) {
	s, err := t.store.Update(s)
	if err != nil {
		return api.State{}, err
	}
	t.cur = s
	if s.Status != store.Running {
		t.cur = nil
	}
	return t.changed(s, event), nil
}

func (t *Timer) changed(s *store.Session, event string) api.State {
	st := t.state(s, event)
	t.publish(st)
	t.emit(effects.Event{
		Kind:      event,
		SessionID: s.ID,
		Duration:  s.Duration,
		Remaining: s.Remaining(t.now()),
		Tags:      s.Tags,
	})
	return st
}

// finish ends the running session. An open pause ends with it, so the
// stored pause total stays correct. The caller holds t.mu.
func (t *Timer) finish(status string, end time.Time, event string) (api.State, error) {
	s := *t.cur
	// If the wall clock stepped back, end no earlier than anything stored.
	end = maxTime(end, s.Start)
	if s.PausedAt != nil {
		end = maxTime(end, *s.PausedAt)
		s.Paused += end.Sub(*s.PausedAt)
		s.PausedAt = nil
	}
	s.Status, s.End = status, &end
	return t.save(&s, event)
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// expire completes the running session if its time is up. Every request
// calls it first, so a stop in the session's last second can't race the
// ticker. The caller holds t.mu.
func (t *Timer) expire() error {
	if t.cur == nil || t.cur.PausedAt != nil || t.cur.Remaining(t.now()) > 0 {
		return nil
	}
	// After a suspend the tick comes late; record when the session really
	// ran out.
	_, err := t.finish(store.Completed, t.cur.Due(), effects.Completed)
	return err
}

// do runs one request against the current state.
func (t *Timer) do(f func() (api.State, error)) (api.State, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.expire(); err != nil {
		return api.State{}, err
	}
	return f()
}

// Start begins a session.
func (t *Timer) Start(d time.Duration, tags []string) (api.State, error) {
	return t.do(func() (api.State, error) {
		if t.cur != nil {
			return api.State{}, errRunning
		}
		s, err := t.store.Start(t.now(), d, tags)
		if errors.Is(err, store.ErrRunning) {
			return api.State{}, errRunning
		}
		if err != nil {
			return api.State{}, err
		}
		t.cur = s
		return t.changed(s, effects.Started), nil
	})
}

// Pause pauses the running session.
func (t *Timer) Pause() (api.State, error) { return t.do(t.pause) }

func (t *Timer) pause() (api.State, error) {
	switch {
	case t.cur == nil:
		return api.State{}, errIdle
	case t.cur.PausedAt != nil:
		return api.State{}, errPaused
	}
	s, now := *t.cur, t.now()
	s.PausedAt = &now
	return t.save(&s, effects.Paused)
}

// Resume continues a paused session.
func (t *Timer) Resume() (api.State, error) { return t.do(t.resume) }

func (t *Timer) resume() (api.State, error) {
	switch {
	case t.cur == nil:
		return api.State{}, errIdle
	case t.cur.PausedAt == nil:
		return api.State{}, errActive
	}
	s := *t.cur
	// max guards against the wall clock stepping backwards.
	s.Paused += max(t.now().Sub(*s.PausedAt), 0)
	s.PausedAt = nil
	return t.save(&s, effects.Resumed)
}

// Toggle pauses a running session or resumes a paused one.
func (t *Timer) Toggle() (api.State, error) {
	return t.do(func() (api.State, error) {
		if t.cur != nil && t.cur.PausedAt != nil {
			return t.resume()
		}
		return t.pause()
	})
}

// Stop cancels the running session.
func (t *Timer) Stop() (api.State, error) {
	return t.do(func() (api.State, error) {
		if t.cur == nil {
			return api.State{}, errIdle
		}
		return t.finish(store.Cancelled, t.now(), effects.Stopped)
	})
}

// Tick completes the running session if its time is up, and otherwise sends
// subscribers a fresh snapshot while the clock runs. The daemon calls it
// every second.
func (t *Timer) Tick() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.expire(); err != nil {
		return err
	}
	if t.cur != nil && t.cur.PausedAt == nil {
		t.publish(t.state(t.cur, ""))
	}
	return nil
}

// Subscribe returns a channel that receives the current state and then every
// change, until cancel is called.
func (t *Timer) Subscribe() (states <-chan api.State, cancel func()) {
	ch := make(chan api.State, 1)
	t.mu.Lock()
	if err := t.expire(); err != nil {
		log.Printf("expire: %v", err)
	}
	ch <- t.state(t.cur, "")
	t.subs[ch] = struct{}{}
	t.mu.Unlock()
	return ch, func() {
		t.mu.Lock()
		delete(t.subs, ch)
		t.mu.Unlock()
	}
}
