// Package store keeps pomo's sessions and settings in SQLite.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mattn/go-sqlite3"
)

// Session statuses.
const (
	Running   = "running"
	Completed = "completed"
	Cancelled = "cancelled"
)

// ErrRunning is returned when a session is started while another one runs.
var ErrRunning = errors.New("a session is already running")

// Session is one row of the sessions table. Times have whole seconds.
type Session struct {
	ID       int64
	Start    time.Time
	End      *time.Time
	Duration time.Duration
	Status   string
	Tags     []string
	PausedAt *time.Time
	Paused   time.Duration // total length of finished pauses
}

// Elapsed is the running time of s at now, excluding pauses. The clock
// stops while s is paused and when it ends.
func (s *Session) Elapsed(now time.Time) time.Duration {
	switch {
	case s.End != nil:
		now = *s.End
	case s.PausedAt != nil:
		now = *s.PausedAt
	}
	return max(now.Sub(s.Start)-s.Paused, 0)
}

// Remaining is the time left in s at now; it is never negative.
func (s *Session) Remaining(now time.Time) time.Duration {
	return max(s.Duration-s.Elapsed(now), 0)
}

// Due is when s runs out if it is not paused again.
func (s *Session) Due() time.Time {
	return s.Start.Add(s.Paused + s.Duration)
}

// Store is an open pomo database.
type Store struct {
	db *sql.DB
}

// Open opens or creates the database at path and brings its schema up to date.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite3", uri(path)+"?_busy_timeout=5000&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	// One connection: writes are rare, and it rules out lock upgrades.
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

// uri makes an SQLite URI for path. %, ? and # in the path are escaped, as
// they would otherwise start an escape, the query or a fragment.
func uri(path string) string {
	return "file:" + strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path)
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// migrations[i] moves the schema from user_version i to i+1. Append only.
var migrations = []string{
	`CREATE TABLE sessions (
	id               INTEGER PRIMARY KEY,
	start_time       TEXT    NOT NULL,
	end_time         TEXT,
	duration_seconds INTEGER NOT NULL CHECK (duration_seconds > 0),
	status           TEXT    NOT NULL CHECK (status IN ('running', 'completed', 'cancelled')),
	tags             TEXT    NOT NULL DEFAULT '',
	paused_at        TEXT,
	paused_seconds   INTEGER NOT NULL DEFAULT 0 CHECK (paused_seconds >= 0),
	CHECK ((status = 'running') = (end_time IS NULL)),
	CHECK (paused_at IS NULL OR status = 'running')
);
CREATE UNIQUE INDEX sessions_one_running ON sessions(status) WHERE status = 'running';
CREATE INDEX sessions_start ON sessions(start_time);
CREATE TABLE config (key TEXT PRIMARY KEY, value TEXT NOT NULL);`,
}

func (s *Store) migrate() error {
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > len(migrations) {
		return fmt.Errorf("schema version %d is newer than this pomo supports (%d)", version, len(migrations))
	}
	for ; version < len(migrations); version++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[version]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", version+1, err)
		}
		// PRAGMA takes no bound parameters; the value is an integer.
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", version+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Timestamps are stored as fixed-width UTC RFC 3339 strings, so that string
// order is time order.
const timeLayout = "2006-01-02T15:04:05Z"

func formatTime(t time.Time) string { return t.UTC().Format(timeLayout) }

func parseTime(v string) (time.Time, error) { return time.Parse(timeLayout, v) }

func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return formatTime(*t)
}

const sessionColumns = `id, start_time, end_time, duration_seconds, status, tags, paused_at, paused_seconds`

type scanner interface{ Scan(...any) error }

func scanSession(row scanner) (*Session, error) {
	var (
		s                   Session
		start, tags         string
		end, pausedAt       sql.NullString
		duration, pausedSec int64
	)
	if err := row.Scan(&s.ID, &start, &end, &duration, &s.Status, &tags, &pausedAt, &pausedSec); err != nil {
		return nil, err
	}
	var err error
	if s.Start, err = parseTime(start); err != nil {
		return nil, err
	}
	if s.End, err = parseNullTime(end); err != nil {
		return nil, err
	}
	if s.PausedAt, err = parseNullTime(pausedAt); err != nil {
		return nil, err
	}
	s.Duration = time.Duration(duration) * time.Second
	s.Paused = time.Duration(pausedSec) * time.Second
	s.Tags = []string{}
	if tags != "" {
		s.Tags = strings.Split(tags, ",")
	}
	return &s, nil
}

func parseNullTime(v sql.NullString) (*time.Time, error) {
	if !v.Valid {
		return nil, nil
	}
	t, err := parseTime(v.String)
	return &t, err
}

// Running returns the running session, or nil if there is none.
func (s *Store) Running() (*Session, error) {
	sess, err := scanSession(s.db.QueryRow(`SELECT ` + sessionColumns + ` FROM sessions WHERE status = 'running'`))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return sess, err
}

// Get returns the session with the given id.
func (s *Store) Get(id int64) (*Session, error) {
	return scanSession(s.db.QueryRow(`SELECT `+sessionColumns+` FROM sessions WHERE id = ?`, id))
}

// Start records a new running session. It fails with ErrRunning if one exists.
func (s *Store) Start(start time.Time, duration time.Duration, tags []string) (*Session, error) {
	res, err := s.db.Exec(`INSERT INTO sessions (start_time, duration_seconds, status, tags)
VALUES (?, ?, 'running', ?)`, formatTime(start), int64(duration/time.Second), strings.Join(tags, ","))
	var serr sqlite3.Error
	if errors.As(err, &serr) && serr.ExtendedCode == sqlite3.ErrConstraintUnique {
		return nil, ErrRunning // the sessions_one_running index
	}
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return s.Get(id)
}

// Update writes the mutable fields of a running session (status, end, pause
// state) and returns the row as stored.
func (s *Store) Update(sess *Session) (*Session, error) {
	res, err := s.db.Exec(`UPDATE sessions
SET status = ?, end_time = ?, paused_at = ?, paused_seconds = ?
WHERE id = ? AND status = 'running'`,
		sess.Status, nullTime(sess.End), nullTime(sess.PausedAt), int64(sess.Paused/time.Second), sess.ID)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if n == 0 {
		return nil, fmt.Errorf("session %d is not running", sess.ID)
	}
	return s.Get(sess.ID)
}

// List returns the sessions that started in [from, to), newest first.
func (s *Store) List(from, to time.Time) ([]*Session, error) {
	rows, err := s.db.Query(`SELECT `+sessionColumns+` FROM sessions
WHERE start_time >= ? AND start_time < ? ORDER BY start_time DESC, id DESC`,
		formatTime(from), formatTime(to))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []*Session{}
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, sess)
	}
	return sessions, rows.Err()
}
