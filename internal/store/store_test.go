package store

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "data", "sessions.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

var t0 = time.Date(2026, 3, 29, 0, 30, 0, 0, time.UTC)

func TestOpenIsIdempotent(t *testing.T) {
	s, path := open(t)
	if _, err := s.Start(t0, time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if cur, err := s2.Running(); err != nil || cur == nil {
		t.Fatalf("Running after reopen = %v, %v", cur, err)
	}
}

func TestOpenRejectsNewerSchema(t *testing.T) {
	s, path := open(t)
	if _, err := s.db.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := Open(path); err == nil {
		t.Fatal("Open accepted a newer schema")
	}
}

func TestOneRunningSession(t *testing.T) {
	s, _ := open(t)
	if _, err := s.Start(t0, time.Minute, []string{"a", "b c"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Start(t0, time.Minute, nil); err != ErrRunning {
		t.Fatalf("second Start = %v, want ErrRunning", err)
	}
	cur, err := s.Running()
	if err != nil {
		t.Fatal(err)
	}
	want := &Session{ID: 1, Start: t0, Duration: time.Minute, Status: Running, Tags: []string{"a", "b c"}}
	if !reflect.DeepEqual(cur, want) {
		t.Fatalf("Running = %+v, want %+v", cur, want)
	}
}

func TestConstraints(t *testing.T) {
	s, _ := open(t)
	cur, err := s.Start(t0, time.Minute, nil)
	if err != nil {
		t.Fatal(err)
	}
	bad := *cur
	bad.Status = Completed // finished without an end time
	if _, err := s.Update(&bad); err == nil {
		t.Error("Update accepted a finished session without end_time")
	}
	end := t0.Add(time.Minute)
	bad = *cur
	bad.Status, bad.End, bad.PausedAt = Completed, &end, &end // finished but paused
	if _, err := s.Update(&bad); err == nil {
		t.Error("Update accepted a finished session that is paused")
	}
	done := *cur
	done.Status, done.End = Completed, &end
	if _, err := s.Update(&done); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(&done); err == nil {
		t.Error("Update changed a session that is no longer running")
	}
}

func TestSessionArithmetic(t *testing.T) {
	paused := t0.Add(10 * time.Minute)
	s := Session{Start: t0, Duration: 25 * time.Minute, Paused: 5 * time.Minute}
	now := t0.Add(20 * time.Minute)
	if got := s.Remaining(now); got != 10*time.Minute {
		t.Errorf("Remaining = %v, want 10m", got)
	}
	if got := s.Due(); !got.Equal(t0.Add(30 * time.Minute)) {
		t.Errorf("Due = %v", got)
	}
	s.PausedAt = &paused
	if got := s.Remaining(now); got != 20*time.Minute {
		t.Errorf("Remaining while paused = %v, want 20m", got)
	}
	if got := s.Remaining(t0.Add(time.Hour * 5)); got != 20*time.Minute {
		t.Errorf("Remaining while paused for long = %v, want 20m", got)
	}
	s.PausedAt = nil
	if got := s.Remaining(t0.Add(time.Hour)); got != 0 {
		t.Errorf("Remaining after the end = %v, want 0", got)
	}
}

func TestListRange(t *testing.T) {
	s, _ := open(t)
	for i, start := range []time.Time{t0, t0.Add(24 * time.Hour), t0.Add(48 * time.Hour)} {
		cur, err := s.Start(start, time.Minute, nil)
		if err != nil {
			t.Fatal(err)
		}
		end := start.Add(time.Minute)
		cur.Status, cur.End = Completed, &end
		if _, err := s.Update(cur); err != nil {
			t.Fatalf("session %d: %v", i, err)
		}
	}
	got, err := s.List(t0, t0.Add(48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != 2 || got[1].ID != 1 {
		t.Fatalf("List = %+v, want sessions 2 and 1, newest first", got)
	}
}

func TestSettings(t *testing.T) {
	s, _ := open(t)
	for _, v := range []string{"30", "45"} {
		if err := s.SetSetting("default_duration_minutes", v); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Settings()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, map[string]string{"default_duration_minutes": "45"}) {
		t.Fatalf("Settings = %v", got)
	}
}
