package pilot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/review"
)

// An action on an incident (pilotgate.OnIncident) lives as long as it: once the
// incident closes, it is not applied and nobody is asked about it any more;
// while somebody works on what it touches, it waits.

var (
	errClosed = errors.New("the alert already closed")
	errGone   = errors.New("the house review no longer has it as pending")
)

const (
	pausedNote      = "pilot paused"
	maintenanceNote = "in maintenance: it goes on by itself when the window ends, if the alert is still open"
)

// over says whether an incident closed.
func (p *Pilot) over(ctx context.Context, incidentID int64) bool {
	var ended sql.NullInt64
	return p.DB.QueryRowContext(ctx, `SELECT ended_at FROM incidents WHERE id=?`, incidentID).Scan(&ended) == nil && ended.Valid
}

// gone says whether a finding of the house review ended, or a person said they
// know about it: nobody needs its action any more.
func (p *Pilot) gone(ctx context.Context, finding int64) bool {
	var over bool
	return p.DB.QueryRowContext(ctx, `SELECT ended_at IS NOT NULL OR known_at IS NOT NULL FROM house_findings WHERE id=?`, finding).Scan(&over) == nil && over
}

// closed is why an action whose reason is over is skipped.
func (in runbookParams) closed() error {
	if in.FindingID != 0 {
		return errGone
	}
	return errClosed
}

// overFor says whether a's incident closed with no other to act for: an action
// that several incidents cite passes to the next one still open. A correction
// changes its own monitor, so it stays with that monitor's incidents.
func (p *Pilot) overFor(ctx context.Context, a *Action, in *runbookParams) bool {
	if in.FindingID != 0 {
		return p.gone(ctx, in.FindingID)
	}
	if !p.over(ctx, in.IncidentID) {
		return false
	}
	// A command was written, and is approved, for one problem.
	if a.Action == pilotgate.CommandRun {
		return true
	}
	var incident, monitor int64
	if p.DB.QueryRowContext(ctx, `SELECT i.id, i.monitor_id FROM incident_diagnoses d JOIN incidents i ON i.id=d.incident_id
		WHERE d.action_id=? AND i.ended_at IS NULL AND i.suppressed_by IS NULL AND (? OR i.monitor_id=?) ORDER BY i.id LIMIT 1`,
		a.ID, a.Action != pilotgate.MonitorsFix, in.MonitorID).Scan(&incident, &monitor) != nil {
		return true
	}
	var params string
	if p.DB.QueryRowContext(ctx, `UPDATE pilot_actions SET params=json_set(params,'$.incidentId',?,'$.monitorId',?) WHERE id=? RETURNING params`,
		incident, monitor, a.ID).Scan(&params) != nil {
		return true
	}
	in.IncidentID, in.MonitorID, a.Params = incident, monitor, json.RawMessage(params)
	return false
}

// ready says whether a recorded action may be applied now. One that may not is
// left as it has to be: skipped, or waiting for a person.
func (p *Pilot) ready(ctx context.Context, a *Action) bool {
	var in runbookParams
	onIncident := pilotgate.OnIncident(a.Action) && a.param(&in) == nil
	if onIncident && p.overFor(ctx, a, &in) {
		p.skipped(ctx, a, in.closed())
		return false
	}
	if p.held(ctx, a) {
		return false
	}
	if onIncident && a.Mode == string(pilotgate.Auto) && p.inMaintenance(ctx, in) {
		p.wait(ctx, a, maintenanceNote)
		return false
	}
	return true
}

// Held is held for a flow that applies its own actions (Updates).
func (p *Pilot) Held(ctx context.Context, id int64) bool {
	a, ok := p.get(ctx, id)
	return ok && p.held(ctx, a)
}

// held stops an action nobody approved when the pilot was paused, or its
// resource marked as hands off, between its decision and now: it waits for a person like any other of a paused pilot.
func (p *Pilot) held(ctx context.Context, a *Action) bool {
	if a.Mode != string(pilotgate.Auto) {
		return false
	}
	if p.settings().Paused {
		p.wait(ctx, a, pausedNote)
		return true
	}
	if m := p.HandsOff.Touched(ctx, handsoff.Action(a.Target, a.Params)); m != nil {
		p.wait(ctx, a, m.Note())
		return true
	}
	return false
}

// wait puts an action that was about to be applied in front of a person.
func (p *Pilot) wait(ctx context.Context, a *Action, note string) {
	res, err := p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state='awaiting', mode='ask', note=? WHERE id=? AND state='applying'`, note, a.ID)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n == 1 {
		was, err := p.look(ctx, a.request())
		p.remember(ctx, a.ID, was, err)
		p.ask(ctx, a.ID, a.request(), note)
		p.publish(map[string]any{"id": a.ID})
	}
}

// inMaintenance says whether somebody opened a window over the incident's
// monitor or over the monitor of what the action touches (the container the app
// depends on, the guest) or of the machine that runs in.
func (p *Pilot) inMaintenance(ctx context.Context, in runbookParams) bool {
	if p.monitor(ctx, in.MonitorID).Status == "maintenance" {
		return true
	}
	machines, node := []int64{in.MachineID}, ""
	if in.ContainerID != "" {
		var cts []ctrRow
		p.read(ctx, "/api/v1/containers", &cts)
		for _, c := range cts {
			if c.ID == in.ContainerID {
				machines = append(machines, c.MachineID)
			}
			if c.ID == in.ContainerID && c.MonitorID != nil && *c.MonitorID != in.MonitorID && p.monitor(ctx, *c.MonitorID).Status == "maintenance" {
				return true
			}
		}
	}
	if in.Guest != "" {
		var pve struct {
			Guests []struct {
				Ref, Node string
				MachineID int64
			}
		}
		p.read(ctx, "/api/v1/proxmox", &pve)
		for _, g := range pve.Guests {
			if g.Ref == in.Guest {
				machines, node = append(machines, g.MachineID), "node/"+g.Node
			}
		}
	}
	var mons []monitorView
	p.read(ctx, "/api/v1/monitors", &mons)
	return slices.ContainsFunc(mons, func(m monitorView) bool {
		return m.Status == "maintenance" && (m.Type == "machine" && m.MachineID != 0 && slices.Contains(machines, m.MachineID) ||
			m.Type == "pve" && m.Target != "" && (m.Target == in.Guest || m.Target == node))
	})
}

type monitorView struct {
	Type      string `json:"type"`
	Target    string `json:"target"`
	Status    string `json:"status"`
	MachineID int64  `json:"machineId"`
	// SuppressedBy is the monitor that is down and silences this one.
	SuppressedBy *int64 `json:"suppressedBy"`
}

func (p *Pilot) monitor(ctx context.Context, id int64) (m monitorView) {
	p.read(ctx, fmt.Sprintf("/api/v1/monitors/%d", id), &m)
	return m
}

// settle ends the proposals whose incident closed while nobody answered: the
// next incident of the same app is asked about anew. Their review item goes
// away, and deciding on one answers that the alert closed.
func (p *Pilot) settle(ctx context.Context) {
	for _, id := range p.ids(ctx, `SELECT a.id FROM pilot_actions a JOIN incidents i ON i.id=json_extract(iif(json_valid(a.params),a.params,'{}'),'$.incidentId')
		WHERE a.state='awaiting' AND i.ended_at IS NOT NULL
		UNION SELECT a.id FROM pilot_actions a JOIN house_findings f ON f.id=json_extract(iif(json_valid(a.params),a.params,'{}'),'$.findingId')
		WHERE a.state='awaiting' AND (f.ended_at IS NOT NULL OR f.known_at IS NOT NULL)`) {
		a, ok := p.get(ctx, id)
		var in runbookParams
		if !ok || !pilotgate.OnIncident(a.Action) || a.param(&in) != nil || !p.overFor(ctx, a, &in) {
			continue
		}
		// A person may be approving it right now: only one of the two gets it.
		res, err := p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state='skipped' WHERE id=? AND state='awaiting'`, id)
		if err != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n == 1 {
			p.skipped(ctx, a, in.closed())
			p.withdraw(ctx, a)
		}
	}
}

// resume goes on with what waited for a maintenance window that has ended, if
// the pilot would still act on its own.
func (p *Pilot) resume(ctx context.Context) {
	for _, id := range p.ids(ctx, `SELECT id FROM pilot_actions WHERE state='awaiting' AND note=? ORDER BY id`, maintenanceNote) {
		a, ok := p.get(ctx, id)
		var in runbookParams
		if !ok || a.param(&in) != nil || p.overFor(ctx, a, &in) || p.inMaintenance(ctx, in) || !p.claim(ctx, a) {
			continue
		}
		p.withdraw(ctx, a)
		p.run(ctx, id)
	}
}

// claim takes a waiting action back as automatic, if Decide would still let it
// act alone.
func (p *Pilot) claim(ctx context.Context, a *Action) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.weighLocked(ctx, pilotgate.Request{Action: a.Action, Target: a.Target, Source: a.Source, Params: a.Params}, a.ID).Mode != pilotgate.Auto {
		return false
	}
	res, err := p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state='applying', mode='auto', note=NULL WHERE id=? AND state='awaiting'`, a.ID)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

// withdraw closes the review item of an action that no longer waits for a
// person, unless one is deciding on it (Decide then hears that it is over).
func (p *Pilot) withdraw(ctx context.Context, a *Action) {
	if p.Review != nil && a.ReviewID != nil {
		p.Review.Withdraw(ctx, *a.ReviewID)
	}
}

// decidedElsewhere closes a review item whose action no longer waits.
func decidedElsewhere(a *Action) error {
	state := "approved"
	switch a.State {
	case "rejected":
		state = "rejected"
	case "skipped":
		state = "acked"
	}
	return review.AlreadyDecided{State: state, By: "system"}
}

func (p *Pilot) ids(ctx context.Context, q string, args ...any) []int64 {
	rows, err := p.DB.QueryContext(ctx, q, args...)
	if err != nil {
		p.log().Warn("pilot: could not read its actions", "err", err)
		return nil
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}
