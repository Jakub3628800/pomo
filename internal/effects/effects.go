// Package effects runs the side effects of session events: desktop
// notifications, media player control and a user hook.
package effects

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Event kinds.
const (
	Started   = "started"
	Paused    = "paused"
	Resumed   = "resumed"
	Stopped   = "stopped"
	Completed = "completed"
)

// Event is a session state change.
type Event struct {
	Kind      string
	SessionID int64
	Duration  time.Duration
	Remaining time.Duration
	Tags      []string
}

// Handler reacts to an event.
type Handler interface {
	Handle(ctx context.Context, e Event) error
}

// handlerTimeout bounds each handler call; a hung command is killed.
const handlerTimeout = 30 * time.Second

// Dispatcher runs handlers in the background. Each handler has its own queue
// and sees events one at a time, in order, so a quick pause and resume can't
// reach the media player as resume then pause. Handlers don't wait for each
// other, so a hung notification server can't delay the hook.
type Dispatcher struct {
	mu     sync.Mutex
	closed bool
	queues []chan Event
	wg     sync.WaitGroup
}

// NewDispatcher starts a dispatcher. Call Close to stop it.
func NewDispatcher(handlers ...Handler) *Dispatcher {
	d := &Dispatcher{}
	for _, h := range handlers {
		q := make(chan Event, 64)
		d.queues = append(d.queues, q)
		d.wg.Go(func() {
			for e := range q {
				ctx, cancel := context.WithTimeout(context.Background(), handlerTimeout)
				if err := h.Handle(ctx, e); err != nil {
					log.Printf("%s: %v", e.Kind, err)
				}
				cancel()
			}
		})
	}
	return d
}

// Dispatch queues an event without blocking. A handler whose queue is full
// misses the event, which is logged; the timer is never held up. Events
// after Close are dropped.
func (d *Dispatcher) Dispatch(e Event) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	for _, q := range d.queues {
		select {
		case q <- e:
		default:
			log.Printf("effects queue full, dropping %s event", e.Kind)
		}
	}
}

// Close handles the queued events and stops the dispatcher.
func (d *Dispatcher) Close() {
	d.mu.Lock()
	if !d.closed {
		d.closed = true
		for _, q := range d.queues {
			close(q)
		}
	}
	d.mu.Unlock()
	d.wg.Wait()
}

// command prepares name to run in its own process group, which is killed
// with it on timeout, so lingering children go too.
func command(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	return cmd
}

// output runs a command and returns its standard output; the error includes
// standard error.
func output(ctx context.Context, name string, args ...string) (string, error) {
	cmd := command(ctx, name, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// Hook runs the user's executable at Path on every event, if it exists and
// is executable. Its output is logged by the daemon (to the journal). The
// event is passed in the environment:
//
//	POMO_EVENT              started, paused, resumed, stopped or completed
//	POMO_SESSION_ID         session id
//	POMO_DURATION_SECONDS   session length
//	POMO_REMAINING_SECONDS  time left
//	POMO_TAGS               comma-separated tags
type Hook struct{ Path string }

// Handle implements Handler.
func (h Hook) Handle(ctx context.Context, e Event) error {
	if info, err := os.Stat(h.Path); err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return nil
	}
	cmd := command(ctx, h.Path)
	cmd.Env = append(os.Environ(),
		"POMO_EVENT="+e.Kind,
		"POMO_SESSION_ID="+strconv.FormatInt(e.SessionID, 10),
		"POMO_DURATION_SECONDS="+strconv.Itoa(int(e.Duration/time.Second)),
		"POMO_REMAINING_SECONDS="+strconv.Itoa(int(e.Remaining/time.Second)),
		"POMO_TAGS="+strings.Join(e.Tags, ","),
	)
	// The daemon logs the output itself, because journald can't always tell
	// which unit a short-lived process belonged to. The pipe is drained in
	// the background, so a child the hook leaves running (such as a sound
	// player) doesn't hold the hook up; only the hook itself is waited for.
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd.Stdout, cmd.Stderr = w, w
	err = cmd.Start()
	w.Close()
	if err != nil {
		r.Close()
		return fmt.Errorf("hook: %w", err)
	}
	go func() {
		defer r.Close()
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			log.Printf("hook: %s", sc.Text())
		}
	}()
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("hook: %w", err)
	}
	return nil
}

// Clock formats d as MM:SS; long sessions show more minute digits.
func Clock(d time.Duration) string {
	s := int(d / time.Second)
	return fmt.Sprintf("%02d:%02d", s/60, s%60)
}
