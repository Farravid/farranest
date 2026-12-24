package pilot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/review"
)

// An action on an incident (pilotgate.OnIncident) lives as long as it: once the
// incident closes, it is not applied and nobody is asked about it any more;
// while somebody works on what it touches, it waits.

var errClosed = errors.New("the alert already closed")

const (
	pausedNote      = "pilot paused"
	maintenanceNote = "in maintenance: it goes on by itself when the window ends, if the alert is still open"
)

// over says whether an incident closed.
func (p *Pilot) over(ctx context.Context, incidentID int64) bool {
	var ended sql.NullInt64
	return p.DB.QueryRowContext(ctx, `SELECT ended_at FROM incidents WHERE id=?`, incidentID).Scan(&ended) == nil && ended.Valid
}

// ready says whether a recorded action may be applied now. One that may not is
// left as it has to be: skipped, or waiting for a person.
func (p *Pilot) ready(ctx context.Context, a *Action) bool {
	var in runbookParams
	onIncident := pilotgate.OnIncident(a.Action) && a.param(&in) == nil
	if onIncident && p.over(ctx, in.IncidentID) {
		p.skipped(ctx, a, errClosed)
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

// held stops an action nobody approved when the pilot was paused between its
// decision and now: it waits for a person like any other of a paused pilot.
func (p *Pilot) held(ctx context.Context, a *Action) bool {
	if a.Mode != string(pilotgate.Auto) || !p.settings().Paused {
		return false
	}
	p.wait(ctx, a, pausedNote)
	return true
}

// wait puts an action that was about to be applied in front of a person.
func (p *Pilot) wait(ctx context.Context, a *Action, note string) {
	res, err := p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state='awaiting', mode='ask', note=? WHERE id=? AND state='applying'`, note, a.ID)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n == 1 {
		p.ask(ctx, a.ID, pilotgate.Request{Action: a.Action, Target: a.Target, Title: a.Title, Reason: a.Reason, Source: a.Source, Params: a.Params}, note)
		p.publish(map[string]any{"id": a.ID})
	}
}

// inMaintenance says whether somebody opened a window over the incident's
// monitor or over the monitor of what the action touches (the container the app
// depends on, the machine it runs in).
func (p *Pilot) inMaintenance(ctx context.Context, in runbookParams) bool {
	if p.monitor(ctx, in.MonitorID).Status == "maintenance" {
		return true
	}
	if in.ContainerID != "" {
		var cts []ctrRow
		p.read(ctx, "/api/v1/containers", &cts)
		for _, c := range cts {
			if c.ID == in.ContainerID && c.MonitorID != nil && *c.MonitorID != in.MonitorID && p.monitor(ctx, *c.MonitorID).Status == "maintenance" {
				return true
			}
		}
	}
	if in.Guest != "" {
		var mons []monitorView
		p.read(ctx, "/api/v1/monitors", &mons)
		return slices.ContainsFunc(mons, func(m monitorView) bool {
			return m.Type == "pve" && m.Target == in.Guest && m.Status == "maintenance"
		})
	}
	return false
}

type monitorView struct {
	Type   string `json:"type"`
	Target string `json:"target"`
	Status string `json:"status"`
}

func (p *Pilot) monitor(ctx context.Context, id int64) (m monitorView) {
	p.read(ctx, fmt.Sprintf("/api/v1/monitors/%d", id), &m)
	return m
}

// settle ends the proposals whose incident closed while nobody answered: the
// next incident of the same app is asked about anew. Their review item goes
// away, and their buttons answer that the alert closed.
func (p *Pilot) settle(ctx context.Context) {
	for _, id := range p.ids(ctx, `SELECT a.id FROM pilot_actions a JOIN incidents i ON i.id=json_extract(iif(json_valid(a.params),a.params,'{}'),'$.incidentId')
		WHERE a.state='awaiting' AND i.ended_at IS NOT NULL`) {
		a, ok := p.get(ctx, id)
		if !ok || !pilotgate.OnIncident(a.Action) {
			continue
		}
		// A person may be approving it right now: only one of the two gets it.
		res, err := p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state='skipped' WHERE id=? AND state='awaiting'`, id)
		if err != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n == 1 {
			p.skipped(ctx, a, errClosed)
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
		if !ok || a.param(&in) != nil || p.over(ctx, in.IncidentID) || p.inMaintenance(ctx, in) || !p.claim(ctx, a) {
			continue
		}
		p.withdraw(ctx, a)
		p.run(ctx, id)
	}
}

// claim takes a waiting action back as automatic, under the rules Decide
// applies to one.
func (p *Pilot) claim(ctx context.Context, a *Action) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	set, h := p.settings(), p.handlers[a.Action]
	max := set.MaxPerHour
	if max <= 0 {
		max = 10
	}
	if h == nil || h.Locked != "" || p.ReadOnly || set.Paused || pilotgate.Mode(set.Mode(a.Action)) != pilotgate.Auto ||
		p.labelledOff(pilotgate.Request{Target: a.Target, Params: a.Params}) || p.brakedLocked(ctx, a.Source) != nil || p.usedLocked(ctx) >= max {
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

// Late tells the person who approved an action from a notice, where the answer
// is not shown, that its alert closed first.
func (p *Pilot) Late(title string) {
	p.notify(notify.Notification{Kind: "pilot.late", Title: "It was no longer needed",
		Message: title + ". The alert had already closed, so nothing was done.", Tags: []string{"information_source"}})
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
