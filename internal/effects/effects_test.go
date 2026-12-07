package effects

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDispatcherKeepsOrder(t *testing.T) {
	var mu sync.Mutex
	var got []string
	slow := handlerFunc(func(ctx context.Context, e Event) error {
		if e.Kind == Paused {
			time.Sleep(50 * time.Millisecond) // a slow pause must not be overtaken
		}
		mu.Lock()
		got = append(got, e.Kind)
		mu.Unlock()
		return nil
	})
	d := NewDispatcher(slow)
	for _, k := range []string{Started, Paused, Resumed, Stopped} {
		d.Dispatch(Event{Kind: k})
	}
	d.Close()
	if want := []string{Started, Paused, Resumed, Stopped}; !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

type handlerFunc func(ctx context.Context, e Event) error

func (f handlerFunc) Handle(ctx context.Context, e Event) error { return f(ctx, e) }

func TestHookMissingIsFine(t *testing.T) {
	h := Hook{Path: filepath.Join(t.TempDir(), "hook")}
	if err := h.Handle(context.Background(), Event{Kind: Started}); err != nil {
		t.Fatal(err)
	}
}

func TestHookFailureIsReported(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hook")
	os.WriteFile(path, []byte("#!/bin/sh\nexit 3\n"), 0o755)
	err := Hook{Path: path}.Handle(context.Background(), Event{Kind: Started})
	if err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("err = %v", err)
	}
}

// A hung hook is killed with its whole process group when the timeout ends.
func TestHookTimeoutKillsProcessGroup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hook")
	os.WriteFile(path, []byte("#!/bin/sh\nsleep 60 &\nsleep 60\n"), 0o755)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := (Hook{Path: path}).Handle(ctx, Event{Kind: Started}); err == nil {
		t.Fatal("hung hook succeeded")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("hook took %v to give up", d)
	}
}

// A hook may leave a child running in the background without being held up.
func TestHookBackgroundChild(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hook")
	os.WriteFile(path, []byte("#!/bin/sh\nsleep 3 &\n"), 0o755)
	start := time.Now()
	if err := (Hook{Path: path}).Handle(context.Background(), Event{Kind: Started}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("hook took %v", d)
	}
}

func TestHookNotExecutableIsSkipped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hook")
	os.WriteFile(path, []byte("#!/bin/sh\nexit 1\n"), 0o644)
	if err := (Hook{Path: path}).Handle(context.Background(), Event{Kind: Started}); err != nil {
		t.Fatal(err)
	}
}

// One stuck handler does not hold up the others.
func TestDispatcherIsolatesHandlers(t *testing.T) {
	release := make(chan struct{})
	done := make(chan string, 4)
	stuck := handlerFunc(func(ctx context.Context, e Event) error { <-release; return nil })
	fast := handlerFunc(func(ctx context.Context, e Event) error { done <- e.Kind; return nil })
	d := NewDispatcher(stuck, fast)
	d.Dispatch(Event{Kind: Started})
	d.Dispatch(Event{Kind: Paused})
	for _, want := range []string{Started, Paused} {
		select {
		case got := <-done:
			if got != want {
				t.Fatalf("got %s, want %s", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("fast handler was held up")
		}
	}
	close(release)
	d.Close()
	d.Dispatch(Event{Kind: Stopped}) // after Close: dropped, no panic
}

func TestRanOut(t *testing.T) {
	for _, c := range []struct {
		e    Event
		want bool
	}{
		{Event{Kind: Started, Remaining: time.Minute}, false},
		{Event{Kind: Paused, Remaining: time.Minute}, false},
		{Event{Kind: Resumed, Remaining: time.Minute}, false},
		{Event{Kind: Stopped, Remaining: time.Second}, false},
		{Event{Kind: Stopped}, true},
		{Event{Kind: Completed}, true},
	} {
		if got := ranOut(c.e); got != c.want {
			t.Errorf("ranOut(%v, %v) = %v", c.e.Kind, c.e.Remaining, got)
		}
	}
}

func TestMessage(t *testing.T) {
	for _, c := range []struct {
		e             Event
		summary, body string
	}{
		{Event{Kind: Stopped, Duration: 25 * time.Minute}, "Pomodoro ran out", "25 min · ended while pomo was not running"},
		{Event{Kind: Completed, Duration: 25 * time.Minute, Tags: []string{"a", "b"}}, "Pomodoro done", "25 min · a, b"},
		{Event{Kind: Completed, Duration: 50 * time.Minute}, "Pomodoro done", "50 min"},
	} {
		if s, b := message(c.e); s != c.summary || b != c.body {
			t.Errorf("message(%v) = %q, %q", c.e.Kind, s, b)
		}
	}
}
