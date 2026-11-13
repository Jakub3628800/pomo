package paths

import "testing"

func env(m map[string]string) Getenv { return func(k string) string { return m[k] } }

func TestPaths(t *testing.T) {
	e := env(map[string]string{"HOME": "/h", "XDG_RUNTIME_DIR": "/run/user/1", "XDG_DATA_HOME": "relative"})
	if got := DB(e); got != "/h/.local/share/pomo/sessions.db" {
		t.Errorf("DB = %q", got) // relative XDG paths are ignored, per the spec
	}
	if got, _ := Socket(e); got != "/run/user/1/pomo.sock" {
		t.Errorf("Socket = %q", got)
	}
	if got := Hook(e); got != "/h/.config/pomo/hook" {
		t.Errorf("Hook = %q", got)
	}
	e = env(map[string]string{"POMO_DB_PATH": "x.db", "POMO_SOCKET": "/s", "XDG_CONFIG_HOME": "/c"})
	if got := DB(e); got != "x.db" {
		t.Errorf("DB = %q", got)
	}
	if got, _ := Socket(e); got != "/s" {
		t.Errorf("Socket = %q", got)
	}
	if got := Hook(e); got != "/c/pomo/hook" {
		t.Errorf("Hook = %q", got)
	}
	if _, err := Socket(env(nil)); err == nil {
		t.Error("Socket without XDG_RUNTIME_DIR succeeded")
	}
}
