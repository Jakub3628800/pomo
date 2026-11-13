package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/Jakub3628800/pomo/internal/api"
	"github.com/Jakub3628800/pomo/internal/effects"
)

var clock = effects.Clock

// barWidth picks a progress bar width for a terminal cols wide.
func barWidth(cols int) int {
	switch {
	case cols <= 0 || cols > 60:
		return 50
	case cols < 20:
		return 10
	}
	return cols - 10
}

// bar draws a progress bar width cells wide for done out of total.
func bar(done, total time.Duration, width int) string {
	filled := width
	if total > 0 && done < total {
		filled = int(int64(max(done, 0)) * int64(width) / int64(total))
	}
	return "[" + strings.Repeat("#", filled) + strings.Repeat("-", width-filled) + "]"
}

// label describes the state next to the clock.
func label(s api.State) string {
	switch {
	case s.Status == api.Paused:
		return " paused"
	case s.Status == api.Idle && s.Event == effects.Completed:
		return " completed"
	case s.Status == api.Idle:
		return " stopped"
	}
	return ""
}

// frame draws the attached view of s for a terminal cols wide. Once the
// session has ended, the key help goes away.
func frame(s api.State, cols int) string {
	if s.Session == nil {
		return ""
	}
	remaining, total := s.Session.Remaining(), s.Session.Duration()
	var tags string
	if len(s.Session.Tags) > 0 {
		tags = "  " + strings.Join(s.Session.Tags, ", ")
	}
	help := "\n  p/space pause   s stop   q detach\n"
	if s.Status == api.Idle {
		help = ""
	}
	return fmt.Sprintf("\x1b[H\x1b[2J\n  %s%s%s\n  %s\n%s",
		clock(remaining), label(s), tags, bar(total-remaining, total, barWidth(cols)), help)
}
