package main

import (
	"log/slog"
	"time"

	"github.com/farravid/farranest/internal/agentes"
	"github.com/farravid/farranest/internal/archify"
	"github.com/farravid/farranest/internal/config"
	"github.com/farravid/farranest/internal/diagrams"
	"github.com/farravid/farranest/internal/homelab"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

// newMap wires the homelab map's diagrams (internal/diagrams): drawn from
// the homelab graph by rules, or by the diagrams agent when it has a model,
// and rendered by the optional farranest-archify container.
func newMap(cfg *config.Config, st *store.Store, set *settings.Service, agents *agentes.Runner, hl *homelab.Service, log *slog.Logger) *diagrams.Service {
	m := &diagrams.Service{
		Store:    diagrams.Store{S: st},
		Renderer: archify.New(cfg.ArchifySocket),
		Graph:    hl.Graph,
		Lang:     func() string { return set.Get().General.Lang() },
		Agents:   agents,
		AIOn: func() bool {
			e := agents.Endpoint("diagrams")
			return e.Enabled && e.Model != ""
		},
		Log: log,
	}
	if cfg.Demo {
		// The demo's homelab changes on its own: show a redraw soon.
		m.Settle, m.Tick = 30*time.Second, 10*time.Second
	}
	return m
}
