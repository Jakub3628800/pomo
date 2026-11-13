package config

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for _, c := range []struct {
		key, in, want string
		ok            bool
	}{
		{"default_duration_minutes", " 007 ", "7", true},
		{"default_duration_minutes", "1440", "1440", true},
		{"default_duration_minutes", "0", "", false},
		{"default_duration_minutes", "1441", "", false},
		{"default_duration_minutes", "1.5", "", false},
		{"default_duration_minutes", "²", "", false},
		{"notifications_enabled", "ON", "true", true},
		{"notifications_enabled", "0", "false", true},
		{"notifications_enabled", "maybe", "", false},
	} {
		s, err := Lookup(c.key)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.Parse(c.in)
		if (err == nil) != c.ok || c.ok && got != c.want {
			t.Errorf("%s %q = %q, %v", c.key, c.in, got, err)
		}
	}
}

func TestResolve(t *testing.T) {
	v := Resolve(map[string]string{"default_duration_minutes": "garbage", "notifications_enabled": "no", "old": "x"})
	if v["default_duration_minutes"] != "25" || v.Bool("notifications_enabled") || len(v) != len(Settings) {
		t.Fatalf("Resolve = %v", v)
	}
}

func TestCheckTags(t *testing.T) {
	long := strings.Repeat("x", MaxTagLength+1)
	for tag, ok := range map[string]bool{"deep work": true, "čeština": true, "": false, " ": false, " a": false,
		"a,b": false, "a\nb": false, long: false} {
		if err := CheckTags([]string{tag}); (err == nil) != ok {
			t.Errorf("CheckTags(%q) = %v", tag, err)
		}
	}
	if err := CheckTags(make([]string, MaxTags+1)); err == nil {
		t.Error("CheckTags accepted too many tags")
	}
}
