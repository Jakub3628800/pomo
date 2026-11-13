// Package paths finds pomo's files, following the XDG base directory spec.
package paths

import (
	"errors"
	"os"
	"path/filepath"
)

// Getenv looks up an environment variable; tests pass their own.
type Getenv func(string) string

// base returns $env if it is an absolute path, else ~/fallback.
func base(getenv Getenv, env, fallback string) string {
	if dir := getenv(env); filepath.IsAbs(dir) {
		return dir
	}
	home := getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return filepath.Join(home, fallback)
}

// DB is the database: $POMO_DB_PATH, else $XDG_DATA_HOME/pomo/sessions.db.
func DB(getenv Getenv) string {
	if p := getenv("POMO_DB_PATH"); p != "" {
		return p
	}
	return filepath.Join(base(getenv, "XDG_DATA_HOME", ".local/share"), "pomo", "sessions.db")
}

// Socket is the daemon socket: $POMO_SOCKET, else $XDG_RUNTIME_DIR/pomo.sock.
// There is no fallback in a shared directory such as /tmp, where another
// user could take the name first.
func Socket(getenv Getenv) (string, error) {
	if p := getenv("POMO_SOCKET"); p != "" {
		return p, nil
	}
	if dir := getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(dir) {
		return filepath.Join(dir, "pomo.sock"), nil
	}
	return "", errors.New("set XDG_RUNTIME_DIR or POMO_SOCKET to locate the daemon socket")
}

// Hook is the user hook: $XDG_CONFIG_HOME/pomo/hook.
func Hook(getenv Getenv) string {
	return filepath.Join(base(getenv, "XDG_CONFIG_HOME", ".config"), "pomo", "hook")
}
