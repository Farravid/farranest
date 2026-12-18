package agent

import (
	"context"
	"errors"

	"github.com/farravid/farranest/internal/agentproto"
)

// Units is systemd on Linux; nothing elsewhere.
type Units interface {
	List(ctx context.Context) ([]agentproto.Unit, error)
	Restart(ctx context.Context, unit string) error
	Logs(ctx context.Context, unit string, lines int, follow bool, fn func(agentproto.LogLine)) error
}

// ErrNotRestartable: the unit is not in units.restartable of agent.yml.
var ErrNotRestartable = errors.New("esta unidad no está en units.restartable de agent.yml")
