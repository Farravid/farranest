package fleet

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/uptime"
)

// Each Linux machine gets one "units" monitor: down while a systemd unit is
// failed. Units that are backup, update or task jobs are left out, their own
// job monitor already tells.

func (f *Fleet) ensureUnitsMonitor(ctx context.Context, id int64) {
	f.mu.Lock()
	m := f.ms[id]
	if m == nil {
		f.mu.Unlock()
		return
	}
	name := m.name
	f.mu.Unlock()
	for _, v := range f.Engine.Views() {
		if v.Type == "units" && v.MachineID == id {
			return
		}
	}
	if review.Ignored(ctx, f.DB, "units", strconv.FormatInt(id, 10)) {
		return
	}
	parent := f.ensureMonitor(ctx, id)
	if parent == 0 {
		return
	}
	_, err := f.Engine.Create(ctx, uptime.Config{
		Name: name + " · systemd units", Type: "units", Target: strconv.FormatInt(id, 10), MachineID: id,
		// A failed unit stays failed until someone restarts it: two readings a
		// minute apart are enough to tell it from one restarting on its own.
		Interval: 60, Retries: 2, RetryInterval: 60, Notify: true, System: true, ParentIDs: []int64{parent},
	})
	if err != nil {
		f.Log.Warn("units monitor", "err", err)
	}
}

func (f *Fleet) probeUnits(cfg uptime.Config) uptime.Observation {
	now := f.clock()
	f.mu.Lock()
	m := f.ms[cfg.MachineID]
	raw := ""
	var units []agentproto.Unit
	jobUnits := map[string]bool{}
	if m != nil {
		raw = f.rawLocked(m, now)
		units = append(units, m.units...)
		for _, j := range m.jobs {
			if j.Unit != "" && !j.pastCut { // nobody judges a job past the cut
				jobUnits[j.Unit] = true
			}
		}
	}
	f.mu.Unlock()
	if raw != "up" {
		return uptime.Observation{At: now, Outcome: uptime.OutcomeInconclusive, Message: "The machine is not reporting right now"}
	}
	o := UnitsObservation(units, jobUnits, now)
	if o.Outcome == uptime.OutcomeOK && cut(units) {
		o.Outcome, o.Message = uptime.OutcomeInconclusive, "The machine reports more units than Farranest keeps: a failed one could be missing"
	}
	return o
}

// UnitsObservation: down with the failed units that aren't jobs.
func UnitsObservation(units []agentproto.Unit, jobUnits map[string]bool, now time.Time) uptime.Observation {
	var failed []string
	for _, u := range units {
		if u.ActiveState == "failed" && !jobUnits[u.Name] {
			failed = append(failed, strings.TrimSuffix(u.Name, ".service"))
		}
	}
	if len(failed) == 0 {
		return uptime.Observation{At: now, Outcome: uptime.OutcomeOK, Message: "No failed units"}
	}
	sort.Strings(failed)
	return uptime.Observation{At: now, Outcome: uptime.OutcomeFail, Kind: "unit_failed", Message: fmt.Sprintf("Failed: %s", strings.Join(failed, ", "))}
}
