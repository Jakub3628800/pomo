package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Jakub3628800/pomo/internal/api"
	"github.com/Jakub3628800/pomo/internal/config"
	"github.com/Jakub3628800/pomo/internal/effects"
	"github.com/Jakub3628800/pomo/internal/store"
)

// Options configure a daemon.
type Options struct {
	DB     string // database path
	Socket string // unix socket path
	Hook   string // executable run on every event, if it exists
	// Clock returns the current time; nil means time.Now.
	Clock func() time.Time
	// Ticks drives the timer; nil means a ticker aligned to wall-clock
	// seconds. Tests send on it after moving their clock.
	Ticks <-chan time.Time
}

// Run serves the daemon until ctx is cancelled. A running session stays in
// the database, so the next daemon resumes it.
func Run(ctx context.Context, opts Options) error {
	// Everything the daemon creates is private: the socket, the database and
	// its journal. Hooks inherit this umask.
	syscall.Umask(0o077)
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if err := os.MkdirAll(filepath.Dir(opts.DB), 0o700); err != nil {
		return err
	}
	unlock, err := lock(opts.DB + ".lock")
	if err != nil {
		return err
	}
	defer unlock()

	st, err := store.Open(opts.DB)
	if err != nil {
		return err
	}
	defer st.Close()
	settings := func() config.Values {
		stored, err := st.Settings()
		if err != nil {
			log.Printf("read settings: %v", err)
		}
		return config.Resolve(stored)
	}
	dispatcher := effects.NewDispatcher(
		&effects.Notifier{Enabled: func() bool { return settings().Bool("notifications_enabled") }},
		effects.Music{Enabled: func() bool { return settings().Bool("music_control_enabled") }},
		effects.Hook{Path: opts.Hook},
	)
	defer dispatcher.Close()

	timer, err := NewTimer(st, opts.Clock, dispatcher.Dispatch)
	if err != nil {
		return err
	}
	ln, err := listen(opts.Socket)
	if err != nil {
		return err
	}
	// Closing the listener removes the socket file.

	// Event streams never end on their own, so they watch streamCtx, which
	// is cancelled before the server waits for open requests.
	streamCtx, stopStreams := context.WithCancel(context.Background())
	defer stopStreams()
	srv := &http.Server{Handler: newHandler(timer, st, settings, streamCtx), ReadHeaderTimeout: 10 * time.Second}
	srv.RegisterOnShutdown(stopStreams)
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	log.Printf("listening on %s", opts.Socket)

	ticks := opts.Ticks
	if ticks == nil {
		ticker := newSecondTicker(opts.Clock)
		defer ticker.Stop()
		ticks = ticker.C
	}
	for {
		select {
		case <-ticks:
			if err := timer.Tick(); err != nil {
				log.Printf("tick: %v", err)
			}
		case err := <-errc:
			return err
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := srv.Shutdown(shutdownCtx); err != nil {
				// A request is stuck; cut it off.
				log.Printf("shutdown: %v", err)
				srv.Close()
			}
			return nil
		}
	}
}

// listen opens the unix socket. Another daemon may already listen there
// while using a different database, so a socket that answers is left alone;
// one that doesn't is stale and replaced. Anything but a socket is an error.
func listen(path string) (net.Listener, error) {
	if c, err := net.Dial("unix", path); err == nil {
		c.Close()
		return nil, fmt.Errorf("another pomo daemon is listening on %s", path)
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode().Type() != os.ModeSocket {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	return net.Listen("unix", path)
}

// lock takes an exclusive lock on path for the daemon's lifetime, so two
// daemons never share a database or fight over the socket.
func lock(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("another pomo daemon is using %s", path)
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}

// secondTicker ticks just after each wall-clock second, so the countdown
// shown by clients never skips or repeats a second.
type secondTicker struct {
	C    <-chan time.Time
	stop chan struct{}
}

func newSecondTicker(clock func() time.Time) *secondTicker {
	c, stop := make(chan time.Time, 1), make(chan struct{})
	go func() {
		for {
			now := clock()
			// Sleep to 10ms past the next second boundary. Waking at most
			// a second late also keeps it on time after a suspend.
			wait := now.Truncate(time.Second).Add(time.Second + 10*time.Millisecond).Sub(now)
			select {
			case <-time.After(wait):
			case <-stop:
				return
			}
			select {
			case c <- clock():
			default:
			}
		}
	}()
	return &secondTicker{C: c, stop: stop}
}

func (t *secondTicker) Stop() { close(t.stop) }

func newHandler(timer *Timer, st *store.Store, settings func() config.Values, streamCtx context.Context) http.Handler {
	mux := http.NewServeMux()
	// Clients compare versions to spot a daemon left running after an upgrade.
	withVersion := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(api.VersionHeader, api.Version())
			h.ServeHTTP(w, r)
		})
	}
	action := func(f func() (api.State, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			state, err := f()
			reply(w, state, err)
		}
	}
	mux.HandleFunc("GET /state", action(timer.State))
	mux.HandleFunc("POST /start", func(w http.ResponseWriter, r *http.Request) {
		var req api.StartRequest
		if err := decode(r, &req); err != nil {
			reply(w, nil, err)
			return
		}
		d := settings().DefaultDuration()
		if req.DurationMinutes != 0 {
			if err := config.CheckMinutes(req.DurationMinutes); err != nil {
				reply(w, nil, badRequest(err))
				return
			}
			d = time.Duration(req.DurationMinutes) * time.Minute
		}
		if err := config.CheckTags(req.Tags); err != nil {
			reply(w, nil, badRequest(err))
			return
		}
		state, err := timer.Start(d, req.Tags)
		reply(w, state, err)
	})
	mux.HandleFunc("POST /pause", action(timer.Pause))
	mux.HandleFunc("POST /resume", action(timer.Resume))
	mux.HandleFunc("POST /toggle", action(timer.Toggle))
	mux.HandleFunc("POST /stop", action(timer.Stop))
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		stream(w, r, timer, streamCtx)
	})
	mux.HandleFunc("GET /sessions", func(w http.ResponseWriter, r *http.Request) {
		var bounds [2]time.Time
		for i, name := range []string{"from", "to"} {
			v := r.URL.Query().Get(name)
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				reply(w, nil, badRequest(fmt.Errorf("%s must be an RFC 3339 time, got %q", name, v)))
				return
			}
			bounds[i] = t
		}
		sessions, err := st.List(bounds[0], bounds[1])
		if err != nil {
			reply(w, nil, err)
			return
		}
		out := make([]*api.Session, len(sessions))
		for i, s := range sessions {
			out[i] = timer.Session(s)
		}
		reply(w, out, nil)
	})
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, r *http.Request) {
		values := settings()
		out := []api.Setting{}
		for _, s := range config.Settings {
			out = append(out, api.Setting{Key: s.Key, Value: values[s.Key], Default: s.Default, Description: s.Description})
		}
		reply(w, out, nil)
	})
	mux.HandleFunc("PUT /config/{key}", func(w http.ResponseWriter, r *http.Request) {
		s, err := config.Lookup(r.PathValue("key"))
		if err != nil {
			reply(w, nil, &statusError{http.StatusNotFound, err})
			return
		}
		var req api.SetRequest
		if err := decode(r, &req); err != nil {
			reply(w, nil, err)
			return
		}
		value, err := s.Parse(req.Value)
		if err != nil {
			reply(w, nil, badRequest(err))
			return
		}
		if err := st.SetSetting(s.Key, value); err != nil {
			reply(w, nil, err)
			return
		}
		reply(w, api.Setting{Key: s.Key, Value: value, Default: s.Default, Description: s.Description}, nil)
	})
	return withVersion(mux)
}

// Event stream timing; tests shorten these.
var (
	keepaliveInterval = 15 * time.Second
	writeTimeout      = 10 * time.Second
)

// stream sends the timer state as server-sent events. A comment line every
// 15 seconds keeps idle connections checked.
func stream(w http.ResponseWriter, r *http.Request, timer *Timer, streamCtx context.Context) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	rc := http.NewResponseController(w)
	states, cancel := timer.Subscribe()
	defer cancel()
	keepalive := time.NewTicker(keepaliveInterval)
	defer keepalive.Stop()
	for {
		var msg string
		select {
		case state := <-states:
			data, _ := json.Marshal(state)
			msg = fmt.Sprintf("data: %s\n\n", data)
		case <-keepalive.C:
			msg = ": keepalive\n\n"
		case <-r.Context().Done():
			return
		case <-streamCtx.Done():
			return
		}
		// A client that stopped reading (a suspended `pomo attach`) is
		// dropped rather than left to block shutdown. The deadline is set
		// per write: between writes an idle stream may wait much longer.
		rc.SetWriteDeadline(time.Now().Add(writeTimeout))
		if _, err := io.WriteString(w, msg); err != nil {
			return
		}
		if err := rc.Flush(); err != nil {
			return
		}
	}
}

type statusError struct {
	code int
	err  error
}

func (e *statusError) Error() string { return e.err.Error() }
func (e *statusError) Unwrap() error { return e.err }

func badRequest(err error) error { return &statusError{http.StatusBadRequest, err} }

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<16))
	// An empty body means all defaults. Unknown fields are ignored, so that
	// clients a version apart still work.
	if err := dec.Decode(v); err != nil && err != io.EOF {
		return badRequest(fmt.Errorf("invalid request body: %w", err))
	}
	return nil
}

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		code := http.StatusInternalServerError
		var se *statusError
		switch {
		case errors.As(err, &se):
			code = se.code
		case errors.Is(err, ErrConflict):
			code = http.StatusConflict
		default:
			log.Printf("error: %v", err)
		}
		w.WriteHeader(code)
		v = api.Error{Error: err.Error()}
	}
	json.NewEncoder(w).Encode(v)
}
