package fleet

import (
	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/uptime"
)

// ScrapeMachine is one machine as the Prometheus endpoint publishes it.
type ScrapeMachine struct {
	ID     int64
	Name   string
	Status string // up | degraded | down | off
	// Reporting: the agent is talking now (the raw state is up).
	Reporting bool
	// Metrics, Containers and Smart are empty unless the machine is
	// reporting and its monitor isn't paused, so a reading from before it
	// went quiet is never published as current. Smart also leaves out disks
	// without a reading in SmartStale.
	Metrics    *agentproto.Metrics
	Containers map[string]int // by Docker state
	Smart      []SmartSummary
	// Packages is nil when the agent never reported them.
	Packages *ScrapePackages
	Backups  []ScrapeBackup
}

type ScrapePackages struct {
	Pending, Security int
	RebootRequired    bool
}

// ScrapeBackup is one backup job: Last is its newest finished run and LastOK
// the newest that ended well (nil: none in the 90 days the hub remembers).
type ScrapeBackup struct {
	ID           int64
	Plan         string
	Last, LastOK *agentproto.JobRun
}

// Scrape reads every approved machine for the Prometheus endpoint from the
// monitor views the caller already has: Machines() asks the engine for them
// once per machine, which a scrape every few seconds must not do.
func (f *Fleet) Scrape(views []uptime.View) []ScrapeMachine {
	byID := make(map[int64]uptime.View, len(views))
	firing := map[int64]int{}
	smart := map[int64]map[string]uptime.View{}
	for _, v := range views {
		byID[v.ID] = v
		if v.MachineID == 0 {
			continue
		}
		if (v.Type == "threshold" || v.Type == "smart") && !v.Paused && v.Status.Bad() {
			firing[v.MachineID]++
		}
		if v.Type == "smart" {
			if smart[v.MachineID] == nil {
				smart[v.MachineID] = map[string]uptime.View{}
			}
			smart[v.MachineID][v.Target] = v
		}
	}
	now := f.clock()
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []ScrapeMachine{}
	for _, m := range f.sortedLocked() {
		raw := f.rawLocked(m, now)
		// Status follows visibleStatus; whether the readings are current
		// follows the raw state: an agent that went quiet is "degraded" until
		// the monitor confirms it down, but its last report is old by then.
		status := raw
		switch {
		case raw == "down" && byID[m.monitorID].Status != uptime.StatusDown:
			status = "degraded"
		case raw == "up" && firing[m.id] > 0:
			status = "degraded"
		}
		s := ScrapeMachine{ID: m.id, Name: m.name, Status: status, Reporting: raw == "up", Containers: map[string]int{}}
		if s.Reporting && !byID[m.monitorID].Paused {
			s.Metrics = m.latest
			for _, c := range m.containers {
				s.Containers[c.State]++
			}
			var fresh []smartDisk
			for _, d := range m.smart {
				if now.Sub(d.updated) <= SmartStale {
					fresh = append(fresh, d)
				}
			}
			s.Smart = smartSummaries(fresh, smart[m.id])
		}
		if p := m.pkgs; p != nil {
			s.Packages = &ScrapePackages{Pending: len(p.Pending), RebootRequired: p.RebootRequired}
			for _, x := range p.Pending {
				if x.Security {
					s.Packages.Security++
				}
			}
		}
		for _, j := range m.jobs {
			if j.Kind != "backup" || j.gone(m) {
				continue
			}
			b := ScrapeBackup{ID: j.dbID, Plan: jobLabel(j.Job)}
			for i := len(j.Runs) - 1; i >= 0; i-- {
				r := j.Runs[i]
				if r.End == 0 {
					continue
				}
				if b.Last == nil {
					b.Last = &r
				}
				if r.Result == "ok" || r.Result == "warning" {
					b.LastOK = &r
					break
				}
			}
			s.Backups = append(s.Backups, b)
		}
		out = append(out, s)
	}
	return out
}
