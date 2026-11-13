package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/Jakub3628800/pomo/internal/api"
)

// attach shows the running session until it ends or the user detaches.
// Keys: p or space toggles pause, s stops the session, q or Ctrl-D detach,
// and so does Ctrl-C. The session keeps running after a detach. Esc is not a
// key, because arrow keys start with it.
func (a *App) attach(ctx context.Context) error {
	in, ok := a.Stdin.(*os.File)
	if !ok || !isTerminal(in) || !isTerminal(a.Stdout) {
		return errors.New("following a session needs a terminal")
	}
	raw, restore, err := rawInput(in)
	if err != nil {
		return err
	}
	defer restore()

	// Ctrl-Z gives the shell its terminal settings back; fg takes them again.
	// SIGQUIT (Ctrl-\) detaches cleanly instead of dumping goroutines.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGWINCH, syscall.SIGTSTP, syscall.SIGCONT, syscall.SIGQUIT)
	defer signal.Stop(sigs)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	states := make(chan api.State, 1)
	streamErr := make(chan error, 1)
	go func() {
		streamErr <- a.client.Events(ctx, func(s api.State) bool {
			// Keep only the newest state if drawing falls behind.
			select {
			case <-states:
			default:
			}
			states <- s
			return true
		})
	}()
	keys := make(chan byte)
	go readKeys(in, keys)

	var (
		id   int64 // the followed session
		last api.State
	)
	draw := func() {
		if id != 0 {
			fmt.Fprint(a.Stdout, frame(last, termCols(a.Stdout)))
		}
	}
	for {
		select {
		case <-ctx.Done():
			return a.detach()
		case err := <-streamErr:
			if err == nil { // cancelled by a signal
				return a.detach()
			}
			fmt.Fprintln(a.Stdout)
			return err
		case sig := <-sigs:
			switch sig {
			case syscall.SIGTSTP:
				restore()
				syscall.Kill(0, syscall.SIGSTOP)
			case syscall.SIGCONT:
				raw()
				draw()
			case syscall.SIGQUIT:
				return a.detach()
			default:
				draw()
			}
		case key, ok := <-keys:
			switch {
			case !ok:
				keys = nil // stdin closed; keep showing the session
			case key == 'p' || key == ' ':
				// The result arrives on the stream. An error here, such as
				// a session that just ended, is shown by the stream too.
				a.client.Action(ctx, "toggle")
			case key == 's':
				a.client.Action(ctx, "stop")
			case key == 'q' || key == 0x04: // q, Ctrl-D
				return a.detach()
			}
		case s := <-states:
			switch {
			case id == 0 && s.Session == nil:
				return errors.New("no session is running")
			case id == 0:
				id = s.Session.ID
			case s.Session == nil || s.Session.ID != id:
				// The session ended while the stream was not looking.
				fmt.Fprintln(a.Stdout, "\nThe session ended.")
				return nil
			}
			last = s
			draw()
			if s.Status == api.Idle {
				return nil
			}
		}
	}
}

func (a *App) detach() error {
	fmt.Fprintln(a.Stdout, "\nDetached; the session keeps running. Run 'pomo attach' to return.")
	return nil
}

// readKeys sends each byte read from r until reading fails.
func readKeys(r io.Reader, keys chan<- byte) {
	defer close(keys)
	buf := make([]byte, 1)
	for {
		n, err := r.Read(buf)
		if err != nil {
			return
		}
		if n == 1 {
			keys <- buf[0]
		}
	}
}
