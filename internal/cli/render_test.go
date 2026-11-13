package cli

import (
	"testing"
	"time"

	"github.com/Jakub3628800/pomo/internal/api"
)

func TestFrame(t *testing.T) {
	s := api.State{Status: api.Paused, Session: &api.Session{DurationSeconds: 100, RemainingSeconds: 75, Tags: []string{"a"}}}
	want := "\x1b[H\x1b[2J\n  01:15 paused  a\n  [#####---------------]\n\n  p/space pause   s stop   q detach\n"
	if got := frame(s, 30); got != want {
		t.Errorf("frame = %q\nwant    %q", got, want)
	}
}

func TestClockAndBar(t *testing.T) {
	if got := clock(100 * time.Minute); got != "100:00" {
		t.Errorf("clock = %q", got)
	}
	for cols, want := range map[int]int{0: 50, 10: 10, 30: 20, 200: 50} {
		if got := barWidth(cols); got != want {
			t.Errorf("barWidth(%d) = %d, want %d", cols, got, want)
		}
	}
	if got := bar(2*time.Minute, time.Minute, 4); got != "[####]" {
		t.Errorf("overfull bar = %q", got)
	}
}
