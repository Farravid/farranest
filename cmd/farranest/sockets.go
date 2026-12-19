package main

import (
	"context"
	"log/slog"
	"time"
)

// listenRetry opens a local socket and, if that fails, keeps trying in the
// background with a growing wait. Its folder can be unusable when the hub
// starts: Docker creates /run/farranest owned by root until
// install.sh --local sets it up. Once it is fixed the socket opens without a
// restart. hint says how to fix it.
func listenRetry(ctx context.Context, log *slog.Logger, what, path, hint string, listen func() error, first, most time.Duration) {
	err := listen()
	if err == nil {
		return
	}
	log.Warn(what+" socket not available; retrying in the background. "+hint, "path", path, "err", err, "retry", first)
	go func() {
		wait := first
		for tries := 1; ; tries++ {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			err := listen()
			if err == nil {
				log.Info(what+" socket open", "path", path, "attempts", tries+1)
				return
			}
			wait = min(wait*2, most)
			log.Debug(what+" socket still not available", "path", path, "err", err, "retry", wait)
		}
	}()
}
