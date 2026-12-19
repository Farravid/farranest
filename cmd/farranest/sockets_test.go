package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

// The folder of the sockets becomes usable after the hub started: the
// socket opens without a restart.
func TestListenRetry(t *testing.T) {
	var mu sync.Mutex
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&lockedWriter{w: &buf, mu: &mu}, nil))
	calls := 0
	done := make(chan struct{})
	listen := func() error {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls < 4 {
			return errors.New("bind: permission denied")
		}
		close(done)
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	listenRetry(ctx, log, "local agent", "/run/x/agent.sock", "Run install.sh --local.", listen, time.Millisecond, 4*time.Millisecond)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the socket never opened")
	}
	time.Sleep(20 * time.Millisecond) // the success line is logged after listen returns
	mu.Lock()
	defer mu.Unlock()
	if calls != 4 {
		t.Errorf("listen called %d times, want 4 (it stops once open)", calls)
	}
	out := buf.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "retrying in the background. Run install.sh --local.") || !strings.Contains(out, "socket open") {
		t.Errorf("log:\n%s", out)
	}
}

// Stopping the hub stops the retries.
func TestListenRetryStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	calls := 0
	listenRetry(ctx, slog.New(slog.DiscardHandler), "x", "x.sock", "", func() error {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return errors.New("no")
	}, time.Millisecond, time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	cancel()
	time.Sleep(10 * time.Millisecond)
	mu.Lock()
	n := calls
	mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if calls > n+1 {
		t.Errorf("still retrying after the context ended: %d → %d calls", n, calls)
	}
}

type lockedWriter struct {
	w  *bytes.Buffer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
