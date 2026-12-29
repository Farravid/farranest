package pilot

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/review"
)

// The watchdog's hands besides restarting (pilotgate.OnIncident), and how
// everything it does on an incident is verified: by the incident's own
// monitor, run again, never by what the model says.

func incidentHandlers() []*Handler {
	return []*Handler{
		{ID: pilotgate.GuestsStart, Title: "Start a Proxmox guest",
			Description: "When a VM or container of Proxmox that must always run is stopped, the Vigilante agent starts it and checks that the alert closes. It needs a token with VM.PowerMgmt.",
			Once:        true, Apply: applyGuest, VerifyAfter: verifyFirst, Verify: verifyRunbook},
		{ID: pilotgate.UpdatesRevert, Title: "Go back from an update",
			Description: "When an app breaks right after Farranest updated it, the Vigilante agent goes back to the version before, only from a patch whose notes were read and that moves no data, and checks that the alert closes.",
			Once:        true, Apply: applyRevert, VerifyAfter: verifyFirst, Verify: verifyRevert},
		{ID: pilotgate.MonitorsFix, Title: "Correct a monitor",
			Description: "When the app is healthy and answers its monitor with a login, the Vigilante agent makes the monitor accept that answer too. The address never changes, and it is undone if the monitor doesn't pass.",
			Reversible:  true, Once: true, Apply: applyFix, Undo: undoFix, VerifyAfter: verifyFirst, Verify: verifyRunbook},
	}
}

// How long an app must answer before an action counts as the fix, and how long
// it has to begin.
const (
	verifyFirst = 30 * time.Second
	holdFor     = 2 * time.Minute
	holdChecks  = 3
	answerBy    = 5 * time.Minute
	giveUp      = 15 * time.Minute
)

// holds runs the incident's monitor again and says whether what was done
// since start fixed it: the last holdChecks checks passed, over holdFor at least,
// and the incident closed. A monitor Farranest can't run by hand (a job, a
// push) is judged by its incident alone. What a maintenance window hides says
// neither that it answers nor that it fails: the time to answer counts from the
// end of the window, and with nothing else to go by the incident decides.
func (p *Pilot) holds(ctx context.Context, in runbookParams, start time.Time, answerBy time.Duration) (bool, string, error) {
	if in.FindingID != 0 {
		return p.answers(ctx, in, start)
	}
	path := fmt.Sprintf("/api/v1/monitors/%d", in.MonitorID)
	m := p.monitor(ctx, in.MonitorID)
	manual := m.Type != "push" && m.Type != "job"
	since := p.watched(in.MonitorID, m, nil, start)
	if m.Status == "maintenance" {
		since = 0
	}
	if manual {
		// A check that can't run now leaves its place to the scheduled ones.
		p.call(ctx, []string{"read"}, "POST", path+"/check", nil, nil, nil)
		m.SuppressedBy = cmp.Or(m.SuppressedBy, p.monitor(ctx, in.MonitorID).SuppressedBy) // this check may be the first to see it
	}
	var list []Incident
	if p.read(ctx, fmt.Sprintf("/api/v1/incidents?monitorId=%d", in.MonitorID), &list) != nil {
		return true, "", nil
	}
	var beats []beat
	unread := p.read(ctx, path+"/heartbeats?limit=100", &beats) != nil
	since = min(since, p.watched(in.MonitorID, m, beats, start))
	hidden := int64(0)
	for _, b := range beats {
		if b.Status == "maintenance" && b.T >= start.UnixMilli() {
			hidden = max(hidden, b.T)
		}
	}
	if hidden != 0 {
		since = min(since, p.now().Sub(time.UnixMilli(hidden)))
	}
	known, open := false, false
	for _, x := range list {
		known = known || x.ID == in.IncidentID
		open = open || x.EndedAt == nil
	}
	if !known {
		return false, "", nil
	}
	if !manual {
		switch {
		case !open:
			return false, "The alert closed", nil
		case unread || since < answerBy:
			return true, "", nil
		}
		return false, "", stillOpen(answerBy)
	}
	if unread {
		return since < giveUp, "", stillOpen(giveUp)
	}
	slices.SortFunc(beats, func(a, b beat) int { return cmp.Compare(a.T, b.T) })
	good, first, was := 0, int64(0), false
	seen := false
	for _, b := range beats {
		if b.T < start.UnixMilli() || b.Status == "maintenance" || b.Status == "unknown" {
			continue
		}
		seen = true
		switch {
		case b.Status != "up":
			was, good = was || good > 0, 0
		default:
			if good == 0 {
				first = b.T
			}
			good++
		}
	}
	if good >= holdChecks && p.now().Sub(time.UnixMilli(first)) >= holdFor && !open {
		return false, "The alert closed, and the app has kept answering since", nil
	}
	if hidden != 0 && !seen && !open && p.now().Sub(start) >= holdFor {
		return false, "The alert closed", nil
	}
	switch {
	case good == 0 && was && since >= answerBy:
		return false, "", errors.New("it answered again and then failed again")
	case good == 0 && since >= answerBy:
		return false, "", stillOpen(answerBy)
	case since >= giveUp:
		return false, "", errors.New("it does not keep answering: 15 minutes later it still fails now and then")
	}
	return true, "", nil
}

// watched is how long Farranest has been able to see whether the app answers: not
// while it was stopped or without network, nor while what the app hangs from
// was down.
func (p *Pilot) watched(monitor int64, m monitorView, beats []beat, start time.Time) time.Duration {
	if m.SuppressedBy != nil {
		p.blind.Store(monitor, p.now())
	}
	if p.began.After(start) {
		start = p.began
	}
	if t, ok := p.blind.Load(monitor); ok && t.(time.Time).After(start) {
		start = t.(time.Time)
	}
	for _, b := range beats {
		if t := time.UnixMilli(b.T); b.Status == "unknown" && t.After(start) {
			start = t
		}
	}
	return p.now().Sub(start)
}

// answers is holds for what the house review asked for, where no alert says
// whether it is fixed: the action must not have broken the app, and the next
// review says whether the finding is gone.
func (p *Pilot) answers(ctx context.Context, in runbookParams, start time.Time) (bool, string, error) {
	const next = "Done. The next house review says whether it was enough"
	m := p.monitor(ctx, in.MonitorID)
	if in.MonitorID == 0 || m.Type == "" || m.Type == "push" || m.Type == "job" || m.Status == "paused" {
		return false, next, nil
	}
	path := fmt.Sprintf("/api/v1/monitors/%d", in.MonitorID)
	p.call(ctx, []string{"read"}, "POST", path+"/check", nil, nil, nil)
	m.SuppressedBy = cmp.Or(m.SuppressedBy, p.monitor(ctx, in.MonitorID).SuppressedBy)
	since := p.now().Sub(start)
	var beats []beat
	if p.read(ctx, path+"/heartbeats?limit=100", &beats) != nil {
		return since < giveUp, next, nil
	}
	since = p.watched(in.MonitorID, m, beats, start)
	slices.SortFunc(beats, func(a, b beat) int { return cmp.Compare(a.T, b.T) })
	good, first := 0, int64(0)
	for _, b := range beats {
		switch {
		case b.T < start.UnixMilli() || b.Status == "maintenance" || b.Status == "unknown":
		case b.Status != "up":
			good = 0
		default:
			if good == 0 {
				first = b.T
			}
			good++
		}
	}
	switch {
	case good >= holdChecks && p.now().Sub(time.UnixMilli(first)) >= holdFor:
		return false, "The app keeps answering. The next house review says whether it was enough", nil
	case m.Status == "maintenance" && since >= giveUp:
		return false, next, nil
	case since >= giveUp || good == 0 && since >= answerBy && m.Status != "maintenance":
		return false, "", errors.New("its monitor does not pass since")
	}
	return true, "", nil
}

type beat struct {
	T      int64  `json:"t"`
	Status string `json:"status"`
}

func stillOpen(d time.Duration) error {
	return fmt.Errorf("the alert is still open %d minutes later", int(d.Minutes()))
}

func appliedAt(p *Pilot, a *Action) time.Time {
	if a.AppliedAt != nil {
		return *a.AppliedAt
	}
	return p.now()
}

func (in runbookParams) headers(a *Action) map[string]string {
	h := map[string]string{"Idempotency-Key": fmt.Sprintf("pilot-%d", a.ID)}
	if in.IncidentID != 0 {
		h["X-Farranest-Incident"] = strconv.FormatInt(in.IncidentID, 10)
	}
	return h
}

func applyGuest(ctx context.Context, p *Pilot, a *Action) (any, string, error) {
	var in runbookParams
	if a.param(&in) != nil || in.Guest == "" {
		return nil, "", errors.New("the guest is missing")
	}
	if err := p.call(ctx, []string{"restart"}, "POST", "/api/v1/proxmox/guests/"+in.Guest+"/start", nil, in.headers(a), nil); err != nil {
		return nil, "", err
	}
	return in, "/infrastructure/machines", nil
}

// applyRevert goes back from the run only while it is still the container's
// last update and the container runs what that update left: a person may have
// updated, gone back or changed the version by hand since it was proposed.
func applyRevert(ctx context.Context, p *Pilot, a *Action) (any, string, error) {
	var in runbookParams
	if a.param(&in) != nil || in.RunID == 0 {
		return nil, "", errors.New("the update is missing")
	}
	type version struct {
		Tag    string `json:"tag"`
		Digest string `json:"digest"`
	}
	var d struct {
		CurrentTag    string `json:"currentTag"`
		CurrentDigest string `json:"currentDigest"`
		History       []struct {
			ID int64   `json:"id"`
			To version `json:"to"`
		} `json:"history"`
	}
	if err := p.read(ctx, "/api/v1/updates/"+esc(in.ContainerID), &d); err != nil {
		return nil, "", err
	}
	if len(d.History) == 0 || d.History[0].ID != in.RunID {
		return nil, "", errors.New("it is no longer the last update of this container")
	}
	if to := d.History[0].To; to.Tag != d.CurrentTag || to.Digest != "" && d.CurrentDigest != "" && to.Digest != d.CurrentDigest {
		return nil, "", errors.New("the container no longer runs the version that update left")
	}
	var run struct {
		ID int64 `json:"id"`
	}
	if err := p.call(ctx, []string{"update"}, "POST", fmt.Sprintf("/api/v1/updates/runs/%d/revert", in.RunID), nil, in.headers(a), &run); err != nil {
		return nil, "", err
	}
	in.RunID = run.ID
	return in, fmt.Sprintf("/updates/runs/%d", run.ID), nil
}

// verifyRevert follows the run that goes back, which checks the container and
// restores it if that fails, and then the incident's monitor.
func verifyRevert(ctx context.Context, p *Pilot, a *Action) (bool, string, error) {
	var in runbookParams
	if !a.memo(&in) {
		return false, "", nil
	}
	var run struct {
		State     string     `json:"state"`
		EndedAt   *time.Time `json:"endedAt"`
		Diagnosis *string    `json:"diagnosis"`
	}
	if p.read(ctx, fmt.Sprintf("/api/v1/updates/runs/%d", in.RunID), &run) != nil {
		return true, "", nil
	}
	if run.EndedAt == nil {
		if p.now().Sub(appliedAt(p, a)) > time.Hour {
			return false, "", errors.New("going back to the version before did not finish within an hour")
		}
		return true, "", nil
	}
	if run.State != "succeeded" {
		return false, "", fmt.Errorf("could not go back to the version before (%s)", run.State)
	}
	return p.holds(ctx, in, *run.EndedAt, answerBy)
}

// Fix is what monitors.fix changes: the answers a monitor accepts, From → To.
type Fix struct {
	Target string `json:"target"` // the address checked, which never changes
	From   string `json:"from"`
	To     string `json:"to"`
}

type fixView struct {
	Type           string `json:"type"`
	Target         string `json:"target"`
	ExpectedStatus string `json:"expectedStatus"`
	ConfigKey      string `json:"configKey"`
}

// applyFix changes what the monitor accepts and runs it at once: if it does not
// pass, the change goes back before anything else happens.
func applyFix(ctx context.Context, p *Pilot, a *Action) (any, string, error) {
	var in runbookParams
	if a.param(&in) != nil || in.Fix == nil {
		return nil, "", errors.New("the check is missing")
	}
	path := fmt.Sprintf("/api/v1/monitors/%d", in.MonitorID)
	var m fixView
	if err := p.read(ctx, path, &m); err != nil {
		return nil, "", err
	}
	if m.Type != "http" || m.ConfigKey != "" || m.Target != in.Fix.Target || m.ExpectedStatus != in.Fix.From {
		return nil, "", errors.New("the monitor changed since it was proposed")
	}
	if err := p.call(ctx, []string{"admin"}, "PATCH", path, map[string]any{"expectedStatus": in.Fix.To}, nil, nil); err != nil {
		return nil, "", err
	}
	var hb struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	err := p.call(ctx, []string{"read"}, "POST", path+"/check", nil, nil, &hb)
	// In maintenance the check says nothing: the verification decides.
	if err == nil && hb.Status != "up" && hb.Status != "maintenance" {
		err = errors.New("the monitor does not pass with the change either: " + hb.Message)
	}
	if err != nil {
		if uerr := p.unfix(ctx, in); uerr != nil && !errors.Is(uerr, errBack) {
			return in, "", fmt.Errorf("%w; and the change could not be undone: %v", err, uerr)
		}
		return nil, "", err
	}
	return in, fmt.Sprintf("/uptime/%d", in.MonitorID), nil
}

func undoFix(ctx context.Context, p *Pilot, a *Action) error {
	var in runbookParams
	if !a.memo(&in) || in.Fix == nil {
		return ErrNotUndoable
	}
	return p.unfix(ctx, in)
}

func (p *Pilot) unfix(ctx context.Context, in runbookParams) error {
	path := fmt.Sprintf("/api/v1/monitors/%d", in.MonitorID)
	var m fixView
	if err := p.read(ctx, path, &m); err != nil {
		return err
	}
	if m.ExpectedStatus == in.Fix.From {
		return errBack
	}
	if m.ExpectedStatus != in.Fix.To {
		return errors.New("a person changed the monitor since")
	}
	return p.call(ctx, []string{"admin"}, "PATCH", path, map[string]any{"expectedStatus": in.Fix.From}, nil, nil)
}

// --- what else is under way ---

// resources are what a request on an incident touches, so that two incidents
// of one resource don't act on it at once.
func resources(params json.RawMessage) []string {
	var in runbookParams
	if json.Unmarshal(params, &in) != nil {
		return nil
	}
	var out []string
	if in.ContainerID != "" {
		out = append(out, "container:"+in.ContainerID)
	}
	if in.Unit != "" {
		out = append(out, fmt.Sprintf("unit:%d:%s", in.MachineID, in.Unit))
	}
	if in.TaskID != 0 {
		out = append(out, fmt.Sprintf("task:%d", in.TaskID))
	}
	if in.Guest != "" {
		out = append(out, "guest:"+in.Guest)
	}
	if in.Fix != nil {
		out = append(out, fmt.Sprintf("monitor:%d", in.MonitorID))
	}
	return out
}

// sharedLocked is the open action another incident has on what r touches.
func (p *Pilot) sharedLocked(ctx context.Context, r pilotgate.Request, self int64) (int64, string) {
	mine := resources(r.Params)
	if !pilotgate.OnIncident(r.Action) || len(mine) == 0 {
		return 0, ""
	}
	rows, err := p.DB.QueryContext(ctx, `SELECT id, action, state, coalesce(params,'{}') FROM pilot_actions WHERE state IN ('applying','verifying','awaiting') AND id<>? ORDER BY id`, self)
	if err != nil {
		return 0, ""
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var action, state, params string
		if rows.Scan(&id, &action, &state, &params) != nil || !pilotgate.OnIncident(action) ||
			state == "awaiting" && action != r.Action { // a proposal nobody answered holds nothing else back
			continue
		}
		for _, k := range resources(json.RawMessage(params)) {
			if slices.Contains(mine, k) {
				return id, state
			}
		}
	}
	return 0, ""
}

// --- a person decides ---

// ask puts a recorded action in front of a person.
func (p *Pilot) ask(ctx context.Context, id int64, r pilotgate.Request, note string) {
	if p.Review == nil {
		return
	}
	summary := r.Reason
	if note != "" {
		summary = strings.TrimSpace(summary + " (" + note + ")")
	}
	if r.Detail != "" {
		summary = strings.TrimSpace(summary + "\n" + r.Detail)
	}
	rid := p.Review.NeedsApproval(ctx, "pilot", id, r.Title, summary, review.NewAction("pilot.approve", map[string]int64{"id": id}))
	if rid == 0 {
		return
	}
	p.DB.ExecContext(ctx, `UPDATE pilot_actions SET review_id=? WHERE id=?`, rid, id)
	p.askNotify(ctx, rid, r, summary)
}
