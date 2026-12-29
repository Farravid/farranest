package main

import (
	"context"
	"log/slog"
	"slices"

	"github.com/farravid/farranest/internal/appedit"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/updates"
	"github.com/farravid/farranest/internal/uptime"
)

// newEdits wires the changes of the apps' files (internal/appedit).
func newEdits(readOnly bool, fl *fleet.Fleet, engine *uptime.Engine, upds *updates.Manager, auditLog *audit.Log, disp *notify.Dispatcher, log *slog.Logger) *appedit.Manager {
	return &appedit.Manager{
		DB: fl.DB, Fleet: fl, Audit: auditLog, ReadOnly: readOnly, Turns: upds, Updating: upds.Busy, Forget: fl.ForgetRestarts, Notify: disp.Send, Log: log, Times: appedit.DefaultTimes,
		Git: func() appedit.Git {
			g, _ := upds.GitOps().(appedit.Git)
			return g
		},
		Monitors: func(container string) []int64 {
			c, err := fl.Container(container)
			if err != nil {
				return nil
			}
			var out []int64
			for _, v := range engine.Views() {
				mine := c.MonitorID != nil && *c.MonitorID == v.ID || c.ServiceID != nil && v.ServiceID != nil && *c.ServiceID == *v.ServiceID
				if mine && v.Type != "push" && !v.Inactive() && !slices.Contains(out, v.ID) {
					out = append(out, v.ID)
				}
			}
			return out
		},
		Probe: func(ctx context.Context, id int64) (bool, string) {
			cfg, _, found := engine.Snapshot(id)
			if !found {
				return true, ""
			}
			obs := engine.Probe(ctx, cfg)
			if obs.Outcome == uptime.OutcomeFail {
				return false, obs.Message
			}
			return true, ""
		},
		Recheck: func(ctx context.Context, id int64) { go engine.CheckNow(ctx, id) },
	}
}
