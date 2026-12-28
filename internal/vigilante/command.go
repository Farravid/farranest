package vigilante

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/pilotgate"
)

// Prepared is a command as it was when it was proposed: what the person who
// approves it will be shown again.
type Prepared struct {
	Machine string `json:"machine"`
	SHA256  string `json:"sha256"`
	Seen    string `json:"seen"`
	Why     string `json:"why"`
}

// PrepareCommand checks a command as its card would, and ties it to its machine.
func PrepareCommand(ctx context.Context, d caller.Doer, who caller.Caller, machine int64, command, why string) (p Prepared, err error) {
	// Looking takes the permission to approve, as in PrepareEdit. It runs nothing.
	who.Scopes = append(slices.Clone(who.Scopes), "admin")
	st, raw, err := d.Do(ctx, who, "POST", fmt.Sprintf("/api/v1/machines/%d/command/preview", machine), map[string]string{"command": command, "why": why}, nil)
	if err != nil {
		return p, err
	}
	var out struct {
		Message string
		Prepared
	}
	json.Unmarshal(raw, &out)
	if st != 200 || out.SHA256 == "" || out.Seen == "" {
		return p, fmt.Errorf("the command was not proposed: %s", out.Message)
	}
	return out.Prepared, nil
}

var errOneCommand = errors.New("a command was already proposed for this incident, and there is only one: leave the case written for the person")

// bindCommand is bind for a command: only on the machine of an incident of this
// run, and one per incident. The command itself stays in the params, which only
// its card shows: titles and reasons go into notices.
func (v *Vigilante) bindCommand(ctx context.Context, args map[string]any, incs []*incident, failed *runbookParams) (pilotgate.Request, error) {
	str := func(k string) string { s, _ := args[k].(string); return s }
	m, _ := args["machineId"].(float64)
	machine := int64(m)
	i := slices.IndexFunc(incs, func(in *incident) bool { return machine != 0 && in.machineID(v.LocalMachine) == machine })
	if i < 0 {
		return pilotgate.Request{}, fmt.Errorf("the machine %d is not the one of these incidents", machine)
	}
	in := incs[i]
	var n int
	if err := v.DB.QueryRowContext(ctx, `SELECT count(*) FROM pilot_actions WHERE action=? AND state<>'skipped' AND json_extract(params,'$.incidentId')=?`,
		pilotgate.CommandRun, in.ID).Scan(&n); err != nil {
		return pilotgate.Request{}, err
	}
	if n > 0 {
		return pilotgate.Request{}, errOneCommand
	}
	pre, err := PrepareCommand(ctx, v.Doer, v.who(), machine, str("command"), str("why"))
	if err != nil {
		return pilotgate.Request{}, err
	}
	target, followUp := actionTargets(in.ID)
	if failed != nil {
		target = followUp
	}
	b, _ := json.Marshal(runbookParams{IncidentID: in.ID, MonitorID: in.MonitorID, MachineID: machine,
		Command: str("command"), SHA256: pre.SHA256, Seen: pre.Seen, Why: pre.Why})
	return pilotgate.Request{Action: pilotgate.CommandRun, Target: target, Title: "Run a command on " + pre.Machine, Params: b}, nil
}

// commands says on which machines of these incidents a command can be proposed,
// and what to write for those where it can't.
func (v *Vigilante) commands(ctx context.Context, incs []*incident) (can []string, off string) {
	var seen, not []int64
	for _, in := range incs {
		id := in.machineID(v.LocalMachine)
		if id == 0 || slices.Contains(seen, id) {
			continue
		}
		seen = append(seen, id)
		var m struct{ Commands string }
		if v.get(ctx, fmt.Sprintf("/api/v1/machines/%d", id), &m) != nil {
			continue
		}
		switch m.Commands {
		case "ready":
			can = append(can, fmt.Sprintf("the machine %d (run_command, only when none of the others fixes it; a person reads it and approves it)", id))
		case "disabled":
			not = append(not, id)
		}
	}
	if len(not) > 0 {
		off = fmt.Sprintf("No command can be proposed on machine %s, because its agent does not allow them. If only a command fixes this, write in the recommendation the exact command, and that proposing it takes `commands: true` under `allow:` in /etc/farranest/agent.yml of that machine.\n",
			strings.Trim(strings.Join(strings.Fields(fmt.Sprint(not)), ", "), "[]"))
	}
	return can, off
}
