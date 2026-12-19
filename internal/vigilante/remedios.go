package vigilante

import (
	"context"
	"fmt"
	"strings"
)

// A remedy is a Farranest task named remedy-* with a manual trigger: a script
// somebody wrote to fix a known problem on a machine («remedy-dpkg»). The
// vigilante may ask for one that belongs to its incident's machine.
const remedyPrefix = "remedy-"

type remedy struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Title    string `json:"title"`
	Schedule string `json:"schedule"`
	Enabled  bool   `json:"enabled"`
	Applied  bool   `json:"applied"`
}

func (v *Vigilante) remedies(ctx context.Context, machine int64) []remedy {
	var all []remedy
	if machine == 0 || v.get(ctx, fmt.Sprintf("/api/v1/tasks?machine=%d", machine), &all) != nil {
		return nil
	}
	var out []remedy
	for _, r := range all {
		if strings.HasPrefix(r.Name, remedyPrefix) && r.Schedule == "manual" && r.Enabled && r.Applied {
			out = append(out, r)
		}
	}
	return out
}

// machineID is where the incident's problem is.
func (in *incident) machineID(local func() int64) int64 {
	switch {
	case in.container != nil:
		return in.container.MachineID
	case in.unit != "" && local != nil:
		return local()
	}
	return in.mon.machineID
}
