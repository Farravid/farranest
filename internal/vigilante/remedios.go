package vigilante

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/farravid/farranest/internal/caller"
)

// A remedy is a Farranest task named remedy-* with a manual trigger: a script
// somebody wrote to fix a known problem on a machine («remedy-dpkg»). The
// vigilante may ask for one that belongs to its incident's machine.
const remedyPrefix = "remedy-"

// Remedy is a task that repairs a known problem of its machine.
type Remedy struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Title    string `json:"title"`
	Schedule string `json:"schedule"`
	Enabled  bool   `json:"enabled"`
	Applied  bool   `json:"applied"`
}

func (v *Vigilante) remedies(ctx context.Context, machine int64) []Remedy {
	return Remedies(ctx, v.Doer, v.who(), machine)
}

// Remedies are those of a machine that can run now.
func Remedies(ctx context.Context, d caller.Doer, who caller.Caller, machine int64) []Remedy {
	if machine == 0 {
		return nil
	}
	st, raw, err := d.Do(ctx, who, "GET", fmt.Sprintf("/api/v1/tasks?machine=%d", machine), nil, nil)
	var all []Remedy
	if err != nil || st != 200 || json.Unmarshal(raw, &all) != nil {
		return nil
	}
	var out []Remedy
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
