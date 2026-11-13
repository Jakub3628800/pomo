// Package api defines the JSON messages exchanged between the pomo daemon and
// its clients over HTTP.
//
// Endpoints:
//
//	GET  /state              State
//	GET  /events             server-sent events, each data line a State: the
//	                         current one, every change, and every second
//	                         while a session runs
//	POST /start              StartRequest -> State
//	POST /pause              State
//	POST /resume             State
//	POST /toggle             State (pause if running, resume if paused)
//	POST /stop               State
//	GET  /sessions?from=T&to=T   []Session started in [from, to), RFC 3339
//	GET  /config             []Setting
//	PUT  /config/{key}       SetRequest -> Setting
//
// Failures use a 4xx or 5xx status with an Error body: 400 for invalid
// input, 404 for unknown config keys, 409 when the request does not fit the
// timer's state (such as pausing when nothing runs).
package api

import (
	"runtime/debug"
	"time"
)

// VersionHeader carries the daemon's version on every response.
const VersionHeader = "Pomo-Version"

// Version is this binary's module version, as set by go install.
func Version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}

// Timer statuses in State.Status.
const (
	Idle    = "idle"
	Running = "running"
	Paused  = "paused"
)

// Session is a recorded session.
type Session struct {
	ID              int64      `json:"id"`
	Start           time.Time  `json:"start"`
	End             *time.Time `json:"end,omitempty"`
	DurationSeconds int        `json:"duration_seconds"`
	Status          string     `json:"status"` // running, completed or cancelled
	Tags            []string   `json:"tags"`
	Paused          bool       `json:"paused"`
	// RemainingSeconds is the time left when the message was sent.
	RemainingSeconds int `json:"remaining_seconds"`
}

// Remaining returns the time left as a duration.
func (s *Session) Remaining() time.Duration { return time.Duration(s.RemainingSeconds) * time.Second }

// Duration returns the session length as a duration.
func (s *Session) Duration() time.Duration {
	return time.Duration(s.DurationSeconds) * time.Second
}

// State is the timer state.
type State struct {
	Status string `json:"status"` // idle, running or paused
	// Session is the current session. In a State sent because a session
	// ended, it is that ended session, while Status is already idle.
	Session *Session `json:"session,omitempty"`
	// Event names the change that produced this State (started, paused,
	// resumed, stopped, completed); it is empty in snapshots.
	Event string `json:"event,omitempty"`
}

// StartRequest starts a session. A zero DurationMinutes uses the configured
// default.
type StartRequest struct {
	DurationMinutes int      `json:"duration_minutes,omitempty"`
	Tags            []string `json:"tags,omitempty"`
}

// Setting is one configuration value.
type Setting struct {
	Key         string `json:"key"`
	Value       string `json:"value"`
	Default     string `json:"default"`
	Description string `json:"description"`
}

// SetRequest changes a setting.
type SetRequest struct {
	Value string `json:"value"`
}

// Error is the body of a failed request.
type Error struct {
	Error string `json:"error"`
}
