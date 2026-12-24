package fleet

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Ignored is a container or threshold monitor a person removed, read from its ref.
type Ignored struct {
	MachineID int64
	Machine   string // "" when the machine is gone
	// Name is the container's, or what the threshold watches ("disk /srv").
	Name             string
	Metric, Severity string
	Target           string
}

// ReadIgnored tells what a ref of the ignored list names; false when it is
// not one of a container or a threshold.
func (f *Fleet) ReadIgnored(kind, ref string) (Ignored, bool) {
	mid, rest, ok := strings.Cut(ref, ":")
	id, err := strconv.ParseInt(mid, 10, 64)
	if !ok || err != nil {
		return Ignored{}, false
	}
	out := Ignored{MachineID: id}
	switch kind {
	case "container":
		out.Name = rest
	case "threshold":
		metric, rest, _ := strings.Cut(rest, ":")
		i := strings.LastIndex(rest, ":") // the target is a mount point: it may have colons
		if i < 0 {
			return Ignored{}, false
		}
		out.Metric, out.Target, out.Severity = metric, rest[:i], rest[i+1:]
		out.Name = label(metric, out.Target)
	default:
		return Ignored{}, false
	}
	if m, ok := f.Machine(id); ok {
		out.Machine = m.Name
	}
	return out, true
}

// ForgetReturned deletes the monitors Farranest created for a ref after it
// stopped ignoring it. Those from before, or a person's, are not its doing.
func (f *Fleet) ForgetReturned(ctx context.Context, kind, ref string, since time.Time) {
	for _, v := range f.Engine.Views() {
		machine := v.MachineID
		if machine == 0 {
			machine = f.LocalID()
		}
		switch {
		case kind == "container" && v.Type == "docker" && containerRef(machine, v.Target) == ref:
		case kind == "threshold" && v.Type == "threshold" && thresholdRef(machine, v.Metric, thresholdTarget(v.Config), v.Severity) == ref:
		default:
			continue
		}
		var created int64
		// Farranest records none of the ones it adds. A change of the thresholds says
		// which it made; an import does not: any made before one may be its own.
		var byHand bool
		if f.DB.QueryRowContext(ctx, `SELECT created_at, EXISTS (SELECT 1 FROM audit WHERE action='monitor.create' AND target='monitor:'||monitors.id
			OR at>=monitors.created_at AND (action='import.kuma' AND ?='docker' OR action='thresholds.update' AND target=? AND ?='threshold'
				AND EXISTS (SELECT 1 FROM json_each(audit.undo,'$.data.drop') WHERE value=monitors.id)))
			FROM monitors WHERE id=?`, v.Type, fmt.Sprintf("machine:%d", machine), v.Type, v.ID).Scan(&created, &byHand) == nil &&
			created >= since.UnixMilli() && !byHand {
			f.Engine.Delete(ctx, v.ID)
		}
	}
	f.Hub.Publish("container", map[string]any{})
	f.Hub.Publish("machine", map[string]any{})
}
