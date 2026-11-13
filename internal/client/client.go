// Package client talks to the pomo daemon.
package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Jakub3628800/pomo/internal/api"
)

// ErrUnreachable means no daemon answered on the socket.
var ErrUnreachable = errors.New("the pomo daemon is not running")

// ErrClosed means the daemon ended an event stream, as when it stops.
var ErrClosed = errors.New("the daemon closed the connection")

// requestTimeout bounds every request but event streams, so a stuck daemon
// can't hang a key binding.
const requestTimeout = 10 * time.Second

// Error is a request the daemon refused.
type Error struct {
	Status  int // HTTP status code
	Message string
}

func (e *Error) Error() string { return e.Message }

// IsConflict reports whether err is a refusal because of the timer's state,
// such as starting while a session runs.
func IsConflict(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusConflict
}

// Client is a connection to a daemon on a unix socket.
type Client struct {
	socket string
	http   *http.Client
}

// New returns a client for the daemon listening on socket.
func New(socket string) *Client {
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}
	return &Client{socket: socket, http: &http.Client{Transport: &http.Transport{DialContext: dial}}}
}

// do sends a request and decodes the JSON reply into out, if not nil.
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body bytes.Buffer
	if in != nil {
		if err := json.NewEncoder(&body).Encode(in); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	// The host is ignored; the transport always dials the socket.
	req, err := http.NewRequestWithContext(ctx, method, "http://pomo"+path, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return c.unreachable(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var e api.Error
		if json.NewDecoder(resp.Body).Decode(&e) != nil || e.Error == "" {
			e.Error = "daemon replied " + resp.Status
		}
		return &Error{Status: resp.StatusCode, Message: e.Error}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *Client) unreachable(err error) error {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return fmt.Errorf("%w (no answer on %s)", ErrUnreachable, c.socket)
	}
	return err
}

// State returns the timer state.
func (c *Client) State(ctx context.Context) (api.State, error) {
	var s api.State
	return s, c.do(ctx, "GET", "/state", nil, &s)
}

// Version returns the daemon's version.
func (c *Client) Version(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "http://pomo/state", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", c.unreachable(err)
	}
	resp.Body.Close()
	return resp.Header.Get(api.VersionHeader), nil
}

// Start starts a session.
func (c *Client) Start(ctx context.Context, req api.StartRequest) (api.State, error) {
	var s api.State
	return s, c.do(ctx, "POST", "/start", req, &s)
}

// Action posts one of pause, resume, toggle or stop.
func (c *Client) Action(ctx context.Context, action string) (api.State, error) {
	var s api.State
	return s, c.do(ctx, "POST", "/"+action, nil, &s)
}

// Sessions lists the sessions that started in [from, to).
func (c *Client) Sessions(ctx context.Context, from, to time.Time) ([]api.Session, error) {
	q := url.Values{"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}}
	var out []api.Session
	return out, c.do(ctx, "GET", "/sessions?"+q.Encode(), nil, &out)
}

// Config returns every setting.
func (c *Client) Config(ctx context.Context) ([]api.Setting, error) {
	var out []api.Setting
	return out, c.do(ctx, "GET", "/config", nil, &out)
}

// SetConfig changes a setting and returns it as stored.
func (c *Client) SetConfig(ctx context.Context, key, value string) (api.Setting, error) {
	var out api.Setting
	return out, c.do(ctx, "PUT", "/config/"+url.PathEscape(key), api.SetRequest{Value: value}, &out)
}

// Events calls f with the current state and then every change, until ctx is
// cancelled, f returns false, or the connection ends.
func (c *Client) Events(ctx context.Context, f func(api.State) bool) error {
	req, err := http.NewRequestWithContext(ctx, "GET", "http://pomo/events", nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return c.unreachable(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("daemon replied %s", resp.Status)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue // blank separators and keepalive comments
		}
		var s api.State
		if err := json.Unmarshal([]byte(data), &s); err != nil {
			return fmt.Errorf("bad event from daemon: %w", err)
		}
		if !f(s) {
			return nil
		}
	}
	if err := sc.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	if ctx.Err() != nil {
		return nil
	}
	return ErrClosed
}
