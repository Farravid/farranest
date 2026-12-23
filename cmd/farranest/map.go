package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentes"
	"github.com/farravid/farranest/internal/archify"
	"github.com/farravid/farranest/internal/config"
	"github.com/farravid/farranest/internal/diagrams"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/homelab"
	"github.com/farravid/farranest/internal/schedule"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

// newMap wires the homelab map's diagrams (internal/diagrams): drawn from
// the homelab graph by rules, or by the diagrams agent when it has a model,
// and rendered by the optional farranest-archify container.
func newMap(cfg *config.Config, st *store.Store, set *settings.Service, agents *agentes.Runner, hl *homelab.Service, fl *fleet.Fleet, log *slog.Logger) *diagrams.Service {
	m := &diagrams.Service{
		Store:    diagrams.Store{S: st},
		Renderer: archify.New(cfg.ArchifySocket),
		Graph:    hl.Graph,
		Jobs:     func(ctx context.Context) ([]diagrams.Job, []diagrams.BackupStore) { return mapJobs(ctx, fl) },
		Lang:     func() string { return set.Get().General.Lang() },
		Agents:   agents,
		AIOn: func() bool {
			e := agents.Endpoint("diagrams")
			return e.Enabled && e.Model != ""
		},
		Daily: func() schedule.Daily {
			return agents.Store.Daily("diagrams", schedule.Location(set.Get().General.Timezone))
		},
		Log: log,
	}
	if cfg.Demo {
		// The demo's homelab changes on its own: show a redraw soon.
		m.Settle, m.Tick = 30*time.Second, 10*time.Second
	}
	return m
}

// mapJobs are the backups and tasks of every machine and the backup stores,
// as the map's facts take them: for a Farranest backup plan, also what it
// saves, its repository and what it keeps.
func mapJobs(ctx context.Context, fl *fleet.Fleet) ([]diagrams.Job, []diagrams.BackupStore) {
	plans := map[string]fleet.Task{}
	if ts, err := fl.Tasks(ctx, 0); err == nil {
		for _, t := range ts {
			if t.Plan != nil {
				plans[fmt.Sprintf("%d/%s", t.MachineID, t.Name)] = t
			}
		}
	}
	repos := map[int64]string{}
	if rs, err := fl.Repos(ctx); err == nil {
		for _, r := range rs {
			repos[r.ID] = repoDest(r.URL)
		}
	}
	var jobs []diagrams.Job
	for _, j := range fl.Jobs("") {
		if j.Kind != "backup" && j.Kind != "task" {
			continue
		}
		dj := diagrams.Job{Machine: j.MachineName, Name: j.Title, Kind: j.Kind, Tool: j.Tool, Schedule: j.Schedule}
		if dj.Name == "" {
			dj.Name = j.JobID
		}
		if t, ok := plans[fmt.Sprintf("%d/%s", j.MachineID, j.Task)]; ok && j.Task != "" {
			p := t.Plan
			dj.Paths = append(append([]string{}, p.Paths...), p.SQLite...)
			to := []string{repos[p.Repo]}
			for _, c := range p.CopyTo {
				to = append(to, repos[c.Repo])
			}
			dj.To = strings.Join(to, ", ")
			var keep []string
			for _, k := range []struct {
				n    int
				what string
			}{{p.Keep.Daily, "daily"}, {p.Keep.Weekly, "weekly"}, {p.Keep.Monthly, "monthly"}, {p.Keep.Yearly, "yearly"}} {
				if k.n > 0 {
					keep = append(keep, fmt.Sprintf("%d %s", k.n, k.what))
				}
			}
			dj.Keep = strings.Join(keep, ", ")
		}
		jobs = append(jobs, dj)
	}
	var stores []diagrams.BackupStore
	for _, s := range fl.Backups().Stores {
		ds := diagrams.BackupStore{Machine: s.MachineName, Kind: s.Kind, Name: s.Name}
		for _, g := range s.Groups {
			ds.Keeps = append(ds.Keeps, strings.TrimPrefix(g.NS+"/", "/")+g.Type+"/"+g.ID)
		}
		stores = append(stores, ds)
	}
	return jobs, stores
}

// repoDest is where a restic repository is, without the user of an sftp
// one: "rclone:offsite:backups/photos", "sftp:nas.home.arpa:/restic",
// "/mnt/usb/restic".
func repoDest(url string) string {
	if rest, ok := strings.CutPrefix(url, "sftp:"); ok {
		if _, host, ok := strings.Cut(rest, "@"); ok {
			return "sftp:" + host
		}
	}
	return url
}
