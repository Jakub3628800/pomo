// Package config defines pomo's settings, their defaults and validation.
package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Setting describes one configuration key.
type Setting struct {
	Key         string
	Default     string
	Description string
	// Parse validates a value and returns its normalized form.
	Parse func(string) (string, error)
}

// Settings lists every supported key, sorted by key.
var Settings = []Setting{
	{"default_duration_minutes", "25", "Session length when --duration is not given.", parseMinutes},
	{"music_control_enabled", "false", "Run playerctl play/pause/stop with the session.", parseBool},
	{"notifications_enabled", "true", "Send desktop notifications with notify-send.", parseBool},
}

// Lookup returns the setting for key.
func Lookup(key string) (Setting, error) {
	for _, s := range Settings {
		if s.Key == key {
			return s, nil
		}
	}
	return Setting{}, fmt.Errorf("unknown config key %q", key)
}

// Values holds every setting, with defaults filled in.
type Values map[string]string

// Resolve fills defaults for keys missing from stored and drops unknown keys.
// Stored values that no longer validate fall back to the default.
func Resolve(stored map[string]string) Values {
	v := Values{}
	for _, s := range Settings {
		v[s.Key] = s.Default
		if raw, ok := stored[s.Key]; ok {
			if norm, err := s.Parse(raw); err == nil {
				v[s.Key] = norm
			}
		}
	}
	return v
}

// Bool returns a boolean setting.
func (v Values) Bool(key string) bool { return v[key] == "true" }

// Int returns an integer setting.
func (v Values) Int(key string) int {
	n, _ := strconv.Atoi(v[key])
	return n
}

// DefaultDuration is the configured session length.
func (v Values) DefaultDuration() time.Duration {
	return time.Duration(v.Int("default_duration_minutes")) * time.Minute
}

// MaxMinutes is the longest allowed session, one day.
const MaxMinutes = 1440

// ParseMinutes validates a session length in whole minutes.
func ParseMinutes(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("duration must be a whole number of minutes, got %q", s)
	}
	return n, CheckMinutes(n)
}

// CheckMinutes checks that a session length is in range.
func CheckMinutes(n int) error {
	if n < 1 || n > MaxMinutes {
		return fmt.Errorf("duration must be between 1 and %d minutes", MaxMinutes)
	}
	return nil
}

func parseMinutes(s string) (string, error) {
	n, err := ParseMinutes(s)
	return strconv.Itoa(n), err
}

// Tag limits keep listings and status lines readable.
const (
	MaxTagLength = 64
	MaxTags      = 10
)

// CheckTags validates session tags. Tags are stored comma-separated, and
// control characters would garble listings. Callers trim spaces first.
func CheckTags(tags []string) error {
	if len(tags) > MaxTags {
		return fmt.Errorf("at most %d tags are allowed", MaxTags)
	}
	for _, tag := range tags {
		switch {
		case tag == "" || tag != strings.TrimSpace(tag):
			return fmt.Errorf("tag %q must be non-empty without surrounding spaces", tag)
		case len(tag) > MaxTagLength:
			return fmt.Errorf("tag %q is longer than %d bytes", tag, MaxTagLength)
		case strings.ContainsFunc(tag, func(r rune) bool { return r == ',' || unicode.IsControl(r) }):
			return fmt.Errorf("tag %q must not contain commas or control characters", tag)
		}
	}
	return nil
}

func parseBool(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes", "on":
		return "true", nil
	case "false", "0", "no", "off":
		return "false", nil
	}
	return "", fmt.Errorf("value must be true or false, got %q", s)
}
