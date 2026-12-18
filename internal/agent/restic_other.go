//go:build !linux

package agent

import (
	"context"
	"log/slog"
)

// resticPlatform: restic runs as a one-off systemd unit, Linux only.
func resticPlatform(*Restic) bool { return false }

func sweepTransient(context.Context, *slog.Logger) {}
