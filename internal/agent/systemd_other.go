//go:build !linux

package agent

import (
	"context"
	"errors"

	"github.com/farravid/farranest/internal/agentproto"
)

type noUnits struct{}

func NewSystemd(*Config) Units { return noUnits{} }

var errNoSystemd = errors.New("this machine does not use systemd")

func (noUnits) List(context.Context) ([]agentproto.Unit, error) { return []agentproto.Unit{}, nil }
func (noUnits) Restart(context.Context, string) error           { return errNoSystemd }
func (noUnits) Logs(context.Context, string, int, bool, func(agentproto.LogLine)) error {
	return errNoSystemd
}
