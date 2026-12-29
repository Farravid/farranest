package vigilante

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/appedit"
	"github.com/farravid/farranest/internal/netcheck"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/versions"
)

// The hands besides restarting: start a Proxmox guest, go back from an
// update, correct a monitor. Farranest works out before the call which of them
// fit the incident, from its own data; the model only picks one, and the
// pilot's handler checks it again when it acts.

// fix is the pilot's Fix: what a monitor accepts, from → to.
type fix struct {
	Target string `json:"target"`
	From   string `json:"from"`
	To     string `json:"to"`
}

// hands are the targets besides containers, units and remedies.
func (v *Vigilante) hands(ctx context.Context, in *incident) []target {
	var out []target
	if t, ok := v.guest(ctx, in); ok {
		out = append(out, t)
	}
	if in.container != nil {
		if t, ok := v.revertible(ctx, in); ok {
			out = append(out, t)
		}
		if t, ok := v.correctable(ctx, in); ok {
			out = append(out, t)
		}
	}
	return out
}

// guest is the Proxmox guest of the incident's monitor or of what it hangs
// from, when it is stopped, must always run and nothing holds it.
func (v *Vigilante) guest(ctx context.Context, in *incident) (target, bool) {
	ref := ""
	for _, id := range append([]int64{in.MonitorID}, in.parents...) {
		if m := v.monitorOf(ctx, id); m.typ == "pve" && ref == "" {
			ref = m.target
		}
	}
	if !strings.HasPrefix(ref, "qemu/") && !strings.HasPrefix(ref, "lxc/") {
		return target{}, false
	}
	var inv struct {
		CanStart bool `json:"canStart"`
		Nodes    []struct{ Name, Status string }
		Guests   []struct {
			Ref, Name, Node, Status, Lock, Power string
			Template                             bool
		}
	}
	if v.get(ctx, "/api/v1/proxmox", &inv) != nil || !inv.CanStart {
		return target{}, false
	}
	for _, g := range inv.Guests {
		if g.Ref != ref || g.Status != "stopped" || g.Lock != "" || g.Template || g.Power != "always" {
			continue
		}
		for _, n := range inv.Nodes {
			if n.Name == g.Node && n.Status == "online" {
				return target{guest: ref, name: orNone(g.Name, ref), incident: in}, true
			}
		}
	}
	return target{}, false
}

// revertWithin is how long after an update a failure is still put down to it.
const revertWithin = 24 * time.Hour

// revertible is the last update of the incident's container, when Farranest made
// it, it ended before the failure and going back moves no data: a patch whose
// notes were read, and announce nothing that does. The same tag with another
// image may be any jump, and has no notes. Nor does it go back twice from the
// same version: whoever put it there again wants it. Anything else is written
// as a proposal.
func (v *Vigilante) revertible(ctx context.Context, in *incident) (target, bool) {
	type version struct{ Tag, Digest string }
	var d struct {
		CurrentTag, CurrentDigest, Image string
		Strategy                         struct{ Kind string }
		History                          []struct {
			ID         int64
			From, To   version
			State      string
			Mode       string
			EndedAt    *time.Time
			RevertOf   *int64
			NotesURL   *string
			Assessment *struct {
				Risk                 string
				Breaking, Migrations []string
			}
		}
	}
	if v.get(ctx, "/api/v1/updates/"+url.PathEscape(in.container.ID), &d) != nil || len(d.History) == 0 {
		return target{}, false
	}
	r := d.History[0]
	if r.State != "succeeded" || r.RevertOf != nil || r.EndedAt == nil || !slices.Contains([]string{"compose", "commit", "inplace"}, r.Mode) ||
		r.EndedAt.After(in.StartedAt) || in.StartedAt.Sub(*r.EndedAt) > revertWithin ||
		r.To.Tag != d.CurrentTag || r.To.Digest != "" && d.CurrentDigest != "" && r.To.Digest != d.CurrentDigest {
		return target{}, false
	}
	if d.Strategy.Kind == "pinned" || versions.IsDatabase(repository(d.Image)) {
		return target{}, false
	}
	a := r.Assessment
	if a == nil || r.NotesURL == nil || *r.NotesURL == "" || a.Risk == "high" || len(a.Breaking) > 0 || len(a.Migrations) > 0 {
		return target{}, false
	}
	if r.From.Tag == r.To.Tag || versions.Classify(r.To.Tag, r.From.Tag) != "patch" {
		return target{}, false
	}
	for _, h := range d.History {
		if h.RevertOf != nil && h.State == "succeeded" && h.From.Tag == r.To.Tag && h.To.Tag == r.From.Tag {
			return target{}, false
		}
	}
	back := &pilotgate.Step{From: r.To.Tag + "@" + r.To.Digest, To: r.From.Tag + "@" + r.From.Digest}
	if v.refused(ctx, pilotgate.UpdatesRevert, runbookParams{ContainerID: in.container.ID, RunID: r.ID, Back: back}) {
		return target{}, false
	}
	return target{revert: r.ID, to: r.From.Tag, back: back, revertOf: in.container.ID, name: in.container.Name, incident: in}, true
}

// refused: a person already said no to this change (pilotgate.Refused).
func (v *Vigilante) refused(ctx context.Context, action string, p runbookParams) bool {
	b, _ := json.Marshal(p)
	return pilotgate.Refused(ctx, v.DB, pilotgate.Request{Action: action, Params: b})
}

// repository is an image without its tag and digest.
func repository(image string) string {
	image, _, _ = strings.Cut(image, "@")
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		image = image[:i]
	}
	return image
}

var answers = regexp.MustCompile(`^Answers (\d{3}) `)

// correctable is the incident's monitor when its last edit broke it: that edit
// changed only the answers it accepts, the monitor passed until then and never
// since, and what the app answers now is what the monitor used to accept. The
// same request to the same address, so the same service. Only an answer of the
// app itself counts: a 2xx or a login. In a maintenance window a check says
// nothing of whether it passed, and the pilot's own correction undone by a
// person is an edit too, which is not what broke it.
func (v *Vigilante) correctable(ctx context.Context, in *incident) (target, bool) {
	c := in.container
	if in.mon.typ != "http" || c.State != "running" || c.Health != nil && *c.Health == "unhealthy" {
		return target{}, false
	}
	var raw, undo string
	var edited int64
	if v.DB.QueryRowContext(ctx, `SELECT m.config, a.at, coalesce(a.undo,'') FROM monitors m JOIN audit a ON a.target='monitor:'||m.id AND a.action='monitor.update'
		WHERE m.id=? ORDER BY a.id DESC LIMIT 1`, in.MonitorID).Scan(&raw, &edited, &undo) != nil {
		return target{}, false
	}
	var now map[string]any
	var snap struct {
		Data struct {
			Config map[string]any `json:"config"`
		} `json:"data"`
	}
	if json.Unmarshal([]byte(raw), &now) != nil || json.Unmarshal([]byte(undo), &snap) != nil || snap.Data.Config == nil || now["configKey"] != nil && now["configKey"] != "" {
		return target{}, false
	}
	before := snap.Data.Config
	from, _ := now["expectedStatus"].(string)
	old, _ := before["expectedStatus"].(string)
	delete(now, "expectedStatus")
	delete(before, "expectedStatus")
	if from == "" || !reflect.DeepEqual(now, before) {
		return target{}, false
	}
	var last string
	var since int
	if v.DB.QueryRowContext(ctx, `SELECT status FROM heartbeats WHERE monitor_id=? AND t<=? ORDER BY t DESC LIMIT 1`, in.MonitorID, edited).Scan(&last) != nil || last != "up" ||
		v.DB.QueryRowContext(ctx, `SELECT count(*) FROM heartbeats WHERE monitor_id=? AND t>? AND status IN ('up','maintenance')`, in.MonitorID, edited).Scan(&since) != nil || since > 0 {
		return target{}, false
	}
	// What it answers now, not when the incident opened.
	var hb struct{ Status, Message string }
	st, body, err := v.Doer.Do(ctx, v.who(), "POST", fmt.Sprintf("/api/v1/monitors/%d/check", in.MonitorID), nil, nil)
	if err != nil || st != 200 || json.Unmarshal(body, &hb) != nil || hb.Status == "up" {
		return target{}, false
	}
	m := answers.FindStringSubmatch(hb.Message)
	if m == nil {
		return target{}, false
	}
	code, _ := strconv.Atoi(m[1])
	if code/100 != 2 && code != 401 || !netcheck.Accepts(old, code) || netcheck.Accepts(from, code) {
		return target{}, false
	}
	f := &fix{Target: in.mon.target, From: from, To: from + "," + m[1]}
	if v.refused(ctx, pilotgate.MonitorsFix, runbookParams{MonitorID: in.MonitorID, Fix: f}) {
		return target{}, false
	}
	return target{fix: f, code: code, revertOf: c.ID, name: in.MonitorName, incident: in}, true
}

// can describes a hand for the model.
func (t target) can() string {
	switch {
	case t.guest != "":
		kind, vmid, _ := strings.Cut(t.guest, "/")
		return fmt.Sprintf("the Proxmox guest %s, which is stopped (start_guest with kind %s and vmid %s)", t.guest, kind, vmid)
	case t.revert != 0:
		return fmt.Sprintf("the last update of the container %s, back to %s (revert_update with runId %d)", t.revertOf, t.to, t.revert)
	case t.fix != nil:
		return fmt.Sprintf("the monitor %d, which was edited and since then expects %s while the app answers %d, as it did when it passed (edit_monitor with expectedStatus \"%s\")", t.incident.MonitorID, t.fix.From, t.code, t.fix.To)
	}
	return ""
}

// bindHand pairs an effect tool with one of the hands of this call.
func bindHand(tool string, args map[string]any, targets []target) (*target, runbookParams, string, error) {
	num := func(k string) int64 { f, _ := args[k].(float64); return int64(f) }
	str := func(k string) string { s, _ := args[k].(string); return s }
	for i := range targets {
		t := &targets[i]
		switch {
		case tool == "start_guest" && t.guest != "" && t.guest == fmt.Sprintf("%s/%d", str("kind"), num("vmid")):
			return t, runbookParams{Guest: t.guest}, pilotgate.GuestsStart, nil
		case tool == "revert_update" && t.revert != 0 && t.revert == num("runId"):
			return t, runbookParams{RunID: t.revert, Back: t.back, ContainerID: t.revertOf}, pilotgate.UpdatesRevert, nil
		case tool == "edit_monitor" && t.fix != nil && t.incident.MonitorID == num("monitorId"):
			for k := range args {
				if k != "monitorId" && k != "expectedStatus" {
					return nil, runbookParams{}, "", fmt.Errorf("only what the monitor expects can be corrected here, not its %s", k)
				}
			}
			if !netcheck.Accepts(str("expectedStatus"), t.code) {
				return nil, runbookParams{}, "", fmt.Errorf("the app answers %d: ask for expectedStatus \"%s\"", t.code, t.fix.To)
			}
			return t, runbookParams{Fix: t.fix, ContainerID: t.revertOf}, pilotgate.MonitorsFix, nil
		}
	}
	switch tool {
	case "start_guest":
		return nil, runbookParams{}, "", errors.New("Farranest can't start that guest for this incident: it only starts the one that failed, when it is stopped and must always run")
	case "revert_update":
		return nil, runbookParams{}, "", errors.New("Farranest can't go back from that update by itself: it only does from the last one of the app that failed, a patch that moves no data. Write it in the recommendation")
	}
	return nil, runbookParams{}, "", errors.New("nothing proves that this monitor is what is wrong: it is not corrected. Write what you would change in the recommendation")
}

// tried are what was already done on an incident or its monitor and did not
// fix it, newest first.
func (v *Vigilante) tried(ctx context.Context, in *incident) (ids []int64, done []runbookParams) {
	rows, err := v.DB.QueryContext(ctx, `SELECT id, coalesce(params,'{}') FROM pilot_actions
		WHERE json_valid(coalesce(params,'{}')) AND (json_extract(params,'$.incidentId')=? OR json_extract(params,'$.monitorId')=? AND created_at>?)
		AND (state='failed' OR `+undoneByPilot+`) ORDER BY id DESC`, in.ID, in.MonitorID, in.StartedAt.Add(-time.Hour).UnixMilli())
	if err != nil {
		return nil, nil
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var raw string
		var p runbookParams
		if rows.Scan(&id, &raw) == nil && json.Unmarshal([]byte(raw), &p) == nil && p.IncidentID != 0 {
			ids, done = append(ids, id), append(done, p)
		}
	}
	return ids, done
}

// undoneByPilot: the pilot undid it itself because it did not work, which is
// not a person's no.
const undoneByPilot = `state='undone' AND note='` + pilotgate.UndoneByPilot + `'`

func (p runbookParams) same(q runbookParams) bool {
	return p.RunbookID == q.RunbookID && p.Target == q.Target && p.Unit == q.Unit && p.TaskID == q.TaskID && p.Guest == q.Guest &&
		(p.Fix != nil) == (q.Fix != nil) && (p.RunID != 0) == (q.RunID != 0) && sameEdit(p.Edit, q.Edit) && p.Command == q.Command
}

func sameEdit(a, b *appedit.Input) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Path == b.Path && a.Old == b.Old && a.New == b.New
}

// maxAttempts are the actions on one incident, whoever asked for them.
const maxAttempts = 3

// place gives an action its own target in the journal, where the pilot runs
// one action per target, and refuses a repeated one, one a person said no to,
// or a fourth.
func (v *Vigilante) place(ctx context.Context, r pilotgate.Request) (pilotgate.Request, error) {
	var p runbookParams
	json.Unmarshal(r.Params, &p)
	if pilotgate.Refused(ctx, v.DB, r) {
		return r, errRefused
	}
	if pilotgate.Undid(ctx, v.DB, r, v.now()) {
		return r, errUndid
	}
	_, done := v.tried(ctx, &incident{ID: p.IncidentID, MonitorID: p.MonitorID, StartedAt: v.now()})
	for _, d := range done {
		if p.same(d) {
			return r, errSame
		}
	}
	if len(done) >= maxAttempts {
		return r, fmt.Errorf("%d different things were already tried on this incident: leave the case written for a person", maxAttempts)
	}
	first, followUp := actionTargets(p.IncidentID)
	for _, t := range []string{first, followUp, followUp + "-2"} {
		var n int
		v.DB.QueryRowContext(ctx, `SELECT count(*) FROM pilot_actions WHERE target=? AND (state IN ('failed','done') OR `+undoneByPilot+`)`, t).Scan(&n)
		if n == 0 {
			if r.Target != followUp || t != first {
				r.Target = t
			}
			break
		}
	}
	return r, nil
}

var errRefused = errors.New("a person already said no to this same change: leave the case written for them")

var errUndid = errors.New("this same change was already tried in this app and did not work, so it was undone: ask for a different one or ask for nothing")

var errSame = errors.New("that is the same action that already failed: ask for a different one or ask for nothing")
