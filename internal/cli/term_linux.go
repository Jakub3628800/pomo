package cli

import (
	"os"
	"syscall"
	"unsafe"
)

// The standard library has no terminal package, and golang.org/x/term would be
// a dependency for three ioctls, so they are done here directly.

func ioctl(fd uintptr, req uintptr, arg unsafe.Pointer) error {
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg)); errno != 0 {
		return errno
	}
	return nil
}

// isTerminal reports whether v is an *os.File open on a terminal.
func isTerminal(v any) bool {
	f, ok := v.(*os.File)
	var t syscall.Termios
	return ok && ioctl(f.Fd(), syscall.TCGETS, unsafe.Pointer(&t)) == nil
}

// termCols returns the width of the terminal v, or 0 if unknown.
func termCols(v any) int {
	f, ok := v.(*os.File)
	var ws struct{ Row, Col, X, Y uint16 }
	if !ok || ioctl(f.Fd(), syscall.TIOCGWINSZ, unsafe.Pointer(&ws)) != nil {
		return 0
	}
	return int(ws.Col)
}

// rawInput turns off echo and line buffering on f so that single key presses
// can be read, keeping signals (Ctrl-C) working. It returns functions that
// apply raw mode again (after the shell took the terminal back) and restore
// the settings f had at first.
func rawInput(f *os.File) (raw, restore func(), err error) {
	var old syscall.Termios
	if err := ioctl(f.Fd(), syscall.TCGETS, unsafe.Pointer(&old)); err != nil {
		return nil, nil, err
	}
	t := old
	t.Lflag &^= syscall.ECHO | syscall.ICANON
	t.Cc[syscall.VMIN] = 1
	t.Cc[syscall.VTIME] = 0
	raw = func() { ioctl(f.Fd(), syscall.TCSETS, unsafe.Pointer(&t)) }
	restore = func() { ioctl(f.Fd(), syscall.TCSETS, unsafe.Pointer(&old)) }
	if err := ioctl(f.Fd(), syscall.TCSETS, unsafe.Pointer(&t)); err != nil {
		return nil, nil, err
	}
	return raw, restore, nil
}
