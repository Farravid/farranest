package main

import (
	"log/slog"

	"github.com/farravid/farranest/internal/agentes"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/config"
	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/homelab"
	"github.com/farravid/farranest/internal/memory"
	"github.com/farravid/farranest/internal/network"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/outside"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/proxmox"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
)

// deps is what the new* functions wire their services with.
type deps struct {
	cfg    *config.Config
	st     *store.Store
	set    *settings.Service
	agents *agentes.Runner
	prof   *perfiles.Store
	mem    *memory.Memory
	out    *outbound.Registry
	fl     *fleet.Fleet
	disc   *discovery.Runner
	engine *uptime.Engine
	px     *proxmox.Service
	doer   caller.Doer
	hub    *events.Hub
	disp   *notify.Dispatcher
	audit  *audit.Log
	rev    *review.Store
	marks  *handsoff.Marks
	log    *slog.Logger

	// serve makes these after the first services: each is nil until then.
	netw    *network.Service
	tools   *outside.Service
	homelab *homelab.Service
	pl      *pilot.Pilot
}
