package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Jakub3628800/pomo/internal/api"
	"github.com/Jakub3628800/pomo/internal/client"
)

// An idle stream outlives the write timeout: only writes have a deadline,
// not the wait between them.
func TestIdleStreamSurvives(t *testing.T) {
	keepaliveInterval, writeTimeout = 100*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { keepaliveInterval, writeTimeout = 15*time.Second, 10*time.Second })
	dir, err := os.MkdirTemp("", "pomo") // short: socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{DB: filepath.Join(dir, "db"), Socket: socket, Ticks: make(chan time.Time)})
	}()
	for i := 0; ; i++ {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if i == 500 {
			t.Fatal("daemon did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	streamCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err = client.New(socket).Events(streamCtx, func(api.State) bool { return true })
	if err != nil {
		t.Fatalf("idle stream ended early: %v", err)
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
