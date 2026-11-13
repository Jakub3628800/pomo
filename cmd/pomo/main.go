// Command pomo is a Pomodoro timer: a daemon that owns the timer and a
// command-line client to control and follow it.
package main

import (
	"os"

	"github.com/Jakub3628800/pomo/internal/cli"
)

func main() { os.Exit(cli.Main()) }
