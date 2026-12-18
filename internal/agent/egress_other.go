//go:build !linux

package agent

import (
	"context"

	"github.com/farravid/farranest/internal/agentproto"
)

// EgressWatcher only exists on Linux; elsewhere it reports nothing.
type EgressWatcher struct{}

func NewEgressWatcher() *EgressWatcher            { return &EgressWatcher{} }
func (w *EgressWatcher) Run(ctx context.Context)  { <-ctx.Done() }
func (w *EgressWatcher) Take() *agentproto.Egress { return nil }
