//go:build !linux

package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/farravid/farranest/internal/agentproto"
)

type lookSystem struct{}

var errLookLinux = errors.New("Linux only")

func (l *Look) processes(context.Context) (*agentproto.LookProcesses, error) {
	return nil, errLookLinux
}
func (l *Look) disk(context.Context) (*agentproto.LookDisk, error) { return nil, errLookLinux }
func (l *Look) usage(context.Context, string) (*agentproto.LookUsage, error) {
	return nil, errLookLinux
}
func (l *Look) units(context.Context, agentproto.LookUnitsArgs) (*agentproto.LookUnits, error) {
	return nil, errLookLinux
}
func (l *Look) unit(context.Context, string) (*agentproto.LookUnit, error) { return nil, errLookLinux }
func (l *Look) ports(context.Context) (*agentproto.LookPorts, error)       { return nil, errLookLinux }
func (l *Look) networkMounts() []string                                    { return nil }

func openReal(root, p string) (*os.File, error) {
	p = filepath.Join(root, p)
	if real, err := filepath.EvalSymlinks(p); err != nil || real != p {
		return nil, errors.New("there is a link in the path")
	}
	return os.Open(p)
}

func reopen(h *os.File) (*os.File, error) { return os.Open(h.Name()) }
