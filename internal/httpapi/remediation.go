package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/runbooks"
	"github.com/farravid/farranest/internal/uptime"
	"github.com/farravid/farranest/internal/vigilante"
)

// Self-healing loop (docs/architecture/remediation.md): an agent's fix
// attempt carries X-Farranest-Incident; after the verification window Farranest checks
// whether the incident closed and, if not, tells the person.

const (
	defaultVerify = 5 * time.Minute
	maxAttempts   = 3
	minVerifySecs = 30
	maxVerifySecs = 1800
)

// Remediation is one fix attempt on an incident.
type Remediation struct {
	At      time.Time `json:"at"`
	Actor   string    `json:"actor"`
	Action  string    `json:"action"`
	RunID   *int64    `json:"runId"`
	Outcome string    `json:"outcome"`
	// Command is set when what was tried is a command a person approved.
	Command *RemediationCommand `json:"command,omitempty"`
}

// RemediationCommand is that command and how it ended. The notices and the
// webhooks carry it without its text, which only an administrator reads.
type RemediationCommand struct {
	Machine  string `json:"machine"`
	Text     string `json:"text,omitempty"`
	State    string `json:"state"`
	ExitCode *int   `json:"exitCode"`
}

func (s *Server) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return timeNow()
}

func (s *Server) schedule(d time.Duration, fn func()) {
	if s.after != nil {
		s.after(d, fn)
		return
	}
	time.AfterFunc(d, fn)
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(c int) {
	if w.status == 0 {
		w.status = c
	}
	w.ResponseWriter.WriteHeader(c)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = 200
	}
	return w.ResponseWriter.Write(b)
}

// withRemediation runs an effectful route asked by an agent for an incident:
// at most 3 attempts per incident and actor, and each successful one is
// checked after the window.
func (s *Server) withRemediation(w http.ResponseWriter, r *http.Request, c *req, rt Route, h handler) {
	ctx := r.Context()
	incID, err := strconv.ParseInt(r.Header.Get("X-Farranest-Incident"), 10, 64)
	if err != nil {
		writeErr(w, 400, "bad_incident", "X-Farranest-Incident must be an incident id")
		return
	}
	var ended sql.NullInt64
	if err := s.Store.DB.QueryRowContext(ctx, `SELECT ended_at FROM incidents WHERE id=?`, incID).Scan(&ended); err != nil {
		writeErr(w, 404, "not_found", "That incident does not exist")
		return
	}
	if ended.Valid {
		// Citing an old incident must not open a fresh count: the attempt
		// goes to the open incident of what it acts on, if there is one.
		open := s.targetIncident(r, rt, c.actor())
		if open == 0 { // nothing open: act, nothing to verify
			h(w, r, c)
			return
		}
		incID = open
	}
	actor := c.actor()
	var run any
	if v, err := strconv.ParseInt(r.Header.Get("X-Farranest-Runbook-Run"), 10, 64); err == nil {
		// A runbook run is one attempt, however many of its steps act
		// ("restart" opens a window and then restarts). Only a run of this
		// caller still going counts as one, so the header can't be borrowed.
		// A run a person approved for a key is "key:x, approved by y"; its
		// steps come as the key alone.
		var one int
		var runActor string
		if s.Store.DB.QueryRowContext(ctx, `SELECT actor FROM runbook_runs WHERE id=? AND status='running'`, v).Scan(&runActor) == nil &&
			(runActor == actor || strings.HasPrefix(runActor, actor+", approved by ")) {
			run = v
			if s.Store.DB.QueryRowContext(ctx, `SELECT 1 FROM incident_remediations WHERE incident_id=? AND run_id=?`, incID, v).Scan(&one) == nil {
				h(w, r, c)
				return
			}
		}
	}
	window := defaultVerify
	if v, err := strconv.Atoi(r.Header.Get("X-Farranest-Verify-Seconds")); err == nil {
		window = time.Duration(min(max(v, minVerifySecs), maxVerifySecs)) * time.Second
	}
	// Count and record the attempt in one step, before acting: requests sent
	// at once would otherwise all see the same count and all go through.
	s.remMu.Lock()
	var n int
	// Attempts, not rows: rows from before one run was one row count per run.
	s.Store.DB.QueryRowContext(ctx, `SELECT count(DISTINCT coalesce(run_id, -id)) FROM incident_remediations WHERE incident_id=? AND actor=?`, incID, actor).Scan(&n)
	if n >= maxAttempts {
		s.remMu.Unlock()
		s.escalate(context.WithoutCancel(ctx), incID, fmt.Sprintf("%s reached the limit of %d attempts without resolving it", who(actor), maxAttempts))
		w.Header().Set("Retry-After", "3600")
		writeErr(w, http.StatusTooManyRequests, "too_many_attempts", fmt.Sprintf("There were already %d fix attempts for this incident; a person has been alerted", maxAttempts))
		return
	}
	now := s.clock()
	res, err := s.Store.DB.ExecContext(ctx, `INSERT INTO incident_remediations(incident_id,actor,action,run_id,at,check_at) VALUES(?,?,?,?,?,?)`,
		incID, actor, s.actionName(ctx, rt, r, run), run, now.UnixMilli(), now.Add(window).UnixMilli())
	s.remMu.Unlock()
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	id, _ := res.LastInsertId()
	sw := &statusWriter{ResponseWriter: w}
	h(sw, r, c)
	if sw.status < 200 || sw.status >= 300 {
		// It did not act: it is not an attempt.
		s.Store.DB.ExecContext(context.WithoutCancel(ctx), `DELETE FROM incident_remediations WHERE id=?`, id)
		return
	}
	s.Hub.Publish("incident", map[string]any{"id": incID})
	s.schedule(window, func() { s.verifyRemediation(context.Background(), id) })
}

// targetIncident is the open incident of what a remediation route acts on,
// or 0: a container and the monitors that depend on it, a systemd unit's
// service, or the monitors of a maintenance window (not one for all). An API
// key that leaves out X-Farranest-Incident is held to the same 3 attempts.
func (s *Server) targetIncident(r *http.Request, rt Route, actor string) int64 {
	ctx := r.Context()
	if run := r.Header.Get("X-Farranest-Runbook-Run"); run != "" {
		// A later step of a run already counted: the same incident. Only a
		// run of this caller still going, as in remediation, or the header
		// would move the attempt to another incident.
		var id int64
		var runActor string
		if s.Store.DB.QueryRowContext(ctx, `SELECT ir.incident_id, rr.actor FROM incident_remediations ir JOIN runbook_runs rr ON rr.id=ir.run_id
			WHERE ir.run_id=? AND rr.status='running' ORDER BY ir.id LIMIT 1`, run).Scan(&id, &runActor) == nil &&
			(runActor == actor || strings.HasPrefix(runActor, actor+", approved by ")) {
			return id
		}
	}
	var mons []int64
	switch rt.OperationID {
	case "containerAction", "containerFileEdit":
		if s.Fleet == nil {
			return 0
		}
		mid, name := s.Fleet.ParseContainerID(r.PathValue("id"))
		var ctr int64
		for _, c := range s.Fleet.Containers(mid) {
			if c.Name == name && c.MonitorID != nil {
				ctr = *c.MonitorID
			}
		}
		if ctr == 0 {
			return 0
		}
		mons = append(mons, ctr)
		for _, v := range s.Engine.Views() {
			if slices.Contains(v.ParentIDs, ctr) {
				mons = append(mons, v.ID)
			}
		}
	case "unitRestart":
		// Systemd services, and so their incidents, are those of the hub's host.
		if mid, ok := pathID(r); !ok || s.Fleet == nil || mid != s.Fleet.LocalID() {
			return 0
		}
		var id int64
		s.Store.DB.QueryRowContext(ctx, `SELECT i.id FROM incidents i JOIN monitors m ON m.id=i.monitor_id
			WHERE i.ended_at IS NULL AND json_extract(m.config,'$.serviceId') IN (SELECT id FROM services WHERE source='systemd' AND source_ref=?)
			ORDER BY i.id DESC LIMIT 1`, r.PathValue("unit")).Scan(&id)
		return id
	case "maintenanceCreate":
		var body struct {
			MonitorIDs []int64 `json:"monitorIds"`
		}
		json.Unmarshal(readBody(r), &body)
		mons = body.MonitorIDs
	}
	if len(mons) == 0 {
		return 0
	}
	args := make([]any, len(mons))
	for i, m := range mons {
		args[i] = m
	}
	var id int64
	s.Store.DB.QueryRowContext(ctx, `SELECT id FROM incidents WHERE ended_at IS NULL AND monitor_id IN (?`+strings.Repeat(",?", len(mons)-1)+`) ORDER BY id DESC LIMIT 1`, args...).Scan(&id)
	return id
}

// actionName is what an attempt did, for a person. A runbook run is one attempt,
// named after its action and not after its first step, the maintenance window.
func (s *Server) actionName(ctx context.Context, rt Route, r *http.Request, run any) string {
	if run != nil {
		var name, raw string
		if s.Store.DB.QueryRowContext(ctx, `SELECT runbook_name, steps FROM runbook_runs WHERE id=?`, run).Scan(&name, &raw) == nil {
			var steps []runbooks.StepResult
			json.Unmarshal([]byte(raw), &steps)
			for _, x := range steps {
				if x.Type == "container" {
					return x.Summary
				}
			}
			return name
		}
	}
	switch rt.OperationID {
	case "containerAction":
		c, machine := s.containerNames(r)
		switch r.PathValue("action") {
		case "start":
			return fmt.Sprintf("Start container %s on %s", c, machine)
		case "stop":
			return fmt.Sprintf("Stop container %s on %s", c, machine)
		}
		return fmt.Sprintf("Restart container %s on %s", c, machine)
	case "containerFileEdit":
		var in struct {
			Path string `json:"path"`
		}
		json.Unmarshal(readBody(r), &in)
		c, machine := s.containerNames(r)
		return fmt.Sprintf("Change the file %s of %s on %s", in.Path, c, machine)
	case "unitRestart":
		return fmt.Sprintf("Restart the unit %s", r.PathValue("unit"))
	case "maintenanceCreate":
		return "Open a maintenance window"
	}
	return rt.Method + " " + r.URL.Path
}

func (s *Server) containerNames(r *http.Request) (container, machine string) {
	id := r.PathValue("id")
	if s.Fleet == nil {
		return id, "?"
	}
	mid, name := s.Fleet.ParseContainerID(id)
	for _, m := range s.Fleet.Machines() {
		if m.ID == mid {
			return name, m.Name
		}
	}
	return name, "?"
}

// who is an actor as people read it: "system" is Farranest itself.
func who(actor string) string {
	if actor == "system" {
		return "Farranest"
	}
	return actor
}

// verifyRemediation decides an attempt once its window is over.
func (s *Server) verifyRemediation(ctx context.Context, id int64) {
	var incID int64
	var outcome, actor, action string
	if err := s.Store.DB.QueryRowContext(ctx, `SELECT incident_id,outcome,actor,action FROM incident_remediations WHERE id=?`, id).Scan(&incID, &outcome, &actor, &action); err != nil || outcome != "pending" {
		return
	}
	var ended sql.NullInt64
	s.Store.DB.QueryRowContext(ctx, `SELECT ended_at FROM incidents WHERE id=?`, incID).Scan(&ended)
	if ended.Valid {
		s.Store.DB.ExecContext(ctx, `UPDATE incident_remediations SET outcome='resolved' WHERE id=?`, id)
		s.Audit.Record(ctx, "system", "remediation.resolved", fmt.Sprintf("incident:%d", incID), fmt.Sprintf("Resolved after “%s” by %s", action, who(actor)), nil)
	} else {
		s.Store.DB.ExecContext(ctx, `UPDATE incident_remediations SET outcome='unresolved' WHERE id=?`, id)
		s.escalate(ctx, incID, fmt.Sprintf("“%s” by %s did not resolve it", action, who(actor)))
	}
	s.Hub.Publish("incident", map[string]any{"id": incID})
}

// escalate tells the person, once per incident, that the agent couldn't fix it.
func (s *Server) escalate(ctx context.Context, incID int64, reason string) {
	res, err := s.Store.DB.ExecContext(ctx, `INSERT OR IGNORE INTO incident_escalations(incident_id,at,reason) VALUES(?,?,?)`, incID, s.clock().UnixMilli(), reason)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}
	in, _ := s.incidentByID(ctx, incID)
	rem := s.remediations(ctx, incID)
	var tried []string
	for _, x := range rem {
		tried = append(tried, x.Action+" ("+who(x.Actor)+")")
	}
	s.Audit.Record(ctx, "system", "incident.escalate", fmt.Sprintf("incident:%d", incID), fmt.Sprintf("A person was alerted: %s", reason), nil)
	s.Hub.Publish("incident", map[string]any{"id": incID, "escalated": true})
	if s.Notify == nil {
		return
	}
	name := fmt.Sprintf("incident %d", incID)
	if in != nil {
		name = in.MonitorName
	}
	// The vigilante's line, if it has one: this notice exists anyway, so it
	// costs no extra message.
	diag := ""
	for _, d := range vigilante.For(ctx, s.Store.DB, incID) {
		if d.State == "done" && d.Kind == "diagnosis" && d.Summary != "" {
			diag = d.Summary
		}
	}
	var msg string
	switch {
	case len(tried) > 0 && diag != "":
		msg = fmt.Sprintf("Still unresolved: %s.\nTried: %s.\nWatchdog (AI): %s", reason, strings.Join(tried, "; "), diag)
	case len(tried) > 0:
		msg = fmt.Sprintf("Still unresolved: %s.\nTried: %s.", reason, strings.Join(tried, "; "))
	case diag != "":
		msg = fmt.Sprintf("Still unresolved: %s.\nWatchdog (AI): %s", reason, diag)
	default:
		msg = fmt.Sprintf("Still unresolved: %s.", reason)
	}
	base := strings.TrimRight(s.Settings.Get().General.PublicURL, "/")
	b, _ := json.Marshal(map[string]any{
		"version": 1, "event": "alert.escalated", "alertId": incID, "reason": reason, "remediations": rem,
		"links": map[string]string{"alert": fmt.Sprintf("%s/api/v1/incidents/%d", base, incID)},
	})
	n := notify.Notification{Kind: "escalated", Title: fmt.Sprintf("Farranest: %s needs a person", name), Message: msg,
		Severity: notify.SeverityCritical, Tags: []string{"rotating_light"},
		Webhook: &notify.WebhookEvent{ID: fmt.Sprintf("%d-escalated", incID), Body: b}}
	if in != nil {
		n.MonitorID = in.MonitorID
	}
	s.Notify.Send(n)
}

func (s *Server) incidentByID(ctx context.Context, id int64) (*uptime.Incident, error) {
	d, err := s.alertDetail(ctx, id, 0)
	if err != nil {
		return nil, err
	}
	return &d.Incident, nil
}

func (s *Server) remediations(ctx context.Context, incID int64) []Remediation {
	return s.remediationsFor(ctx, incID, nil)
}

// remediationsFor also gives the text of the commands to an administrator.
func (s *Server) remediationsFor(ctx context.Context, incID int64, c *req) []Remediation {
	return s.remediationsOf(ctx, []int64{incID}, c)[incID]
}

// remediationsOf is remediationsFor of several incidents, in one query.
func (s *Server) remediationsOf(ctx context.Context, incIDs []int64, c *req) map[int64][]Remediation {
	whole := c != nil && c.User != nil && c.User.Role == "admin"
	out := make(map[int64][]Remediation, len(incIDs))
	for _, id := range incIDs {
		out[id] = []Remediation{}
	}
	ids, _ := json.Marshal(incIDs)
	rows, err := s.Store.DB.QueryContext(ctx, `SELECT r.incident_id,r.at,r.actor,r.action,r.run_id,r.outcome,c.machine,c.command,CASE WHEN c.state='running' AND c.started_at<? THEN 'unknown' ELSE c.state END,c.exit_code
		FROM incident_remediations r LEFT JOIN commands c ON c.id=r.command_id WHERE r.incident_id IN (SELECT value FROM json_each(?)) ORDER BY r.id`, time.Now().Add(-commandStale).UnixMilli(), string(ids))
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var x Remediation
		var inc, at int64
		var run sql.NullInt64
		var machine, text, state sql.NullString
		var exit *int
		rows.Scan(&inc, &at, &x.Actor, &x.Action, &run, &x.Outcome, &machine, &text, &state, &exit)
		if state.Valid {
			x.Command = &RemediationCommand{Machine: machine.String, State: state.String, ExitCode: exit}
			if whole {
				x.Command.Text, _ = agentproto.ShownCommand(text.String)
			}
		}
		x.At = time.UnixMilli(at)
		if run.Valid {
			v := run.Int64
			x.RunID = &v
		}
		out[inc] = append(out[inc], x)
	}
	return out
}

func (s *Server) escalated(ctx context.Context, incID int64) bool {
	return s.escalatedOf(ctx, []int64{incID})[incID]
}

// escalatedOf is escalated of several incidents, in one query.
func (s *Server) escalatedOf(ctx context.Context, incIDs []int64) map[int64]bool {
	out := map[int64]bool{}
	ids, _ := json.Marshal(incIDs)
	rows, err := s.Store.DB.QueryContext(ctx, `SELECT incident_id FROM incident_escalations WHERE incident_id IN (SELECT value FROM json_each(?))`, string(ids))
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			out[id] = true
		}
	}
	return out
}

// commandTried writes down, in the open incident a proposal is about, the
// command that a person approved for it. It is that person's attempt: the
// agent's own limit neither stops it nor counts it.
func (s *Server) commandTried(ctx context.Context, incID, command int64, by, machine string) (id int64) {
	now := s.clock()
	res, err := s.Store.DB.ExecContext(ctx, `INSERT INTO incident_remediations(incident_id,actor,action,at,check_at,command_id)
		SELECT id,?,?,?,?,? FROM incidents WHERE id=? AND ended_at IS NULL`,
		by, "run an approved command on "+machine, now.UnixMilli(), now.Add(agentproto.CommandTime+defaultVerify).UnixMilli(), command, incID)
	if err != nil {
		s.Log.Error("command of an incident", "incident", incID, "err", err)
		return 0
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0
	}
	id, _ = res.LastInsertId()
	s.Hub.Publish("incident", map[string]any{"id": incID})
	return id
}

// commandTriedEnded starts the wait to see whether the incident closes. A
// command that did not run is not an attempt.
func (s *Server) commandTriedEnded(ctx context.Context, incID, id int64, ran bool) {
	if id == 0 {
		return
	}
	if ran {
		s.Store.DB.ExecContext(ctx, `UPDATE incident_remediations SET check_at=? WHERE id=?`, s.clock().Add(defaultVerify).UnixMilli(), id)
		s.schedule(defaultVerify, func() { s.verifyRemediation(context.Background(), id) })
	} else {
		s.Store.DB.ExecContext(ctx, `DELETE FROM incident_remediations WHERE id=?`, id)
	}
	s.Hub.Publish("incident", map[string]any{"id": incID})
}

// resumeRemediations reschedules checks that were pending when Farranest stopped.
func (s *Server) resumeRemediations() {
	rows, err := s.Store.DB.Query(`SELECT id,check_at FROM incident_remediations WHERE outcome='pending'`)
	if err != nil {
		return
	}
	type p struct{ id, at int64 }
	var list []p
	for rows.Next() {
		var x p
		rows.Scan(&x.id, &x.at)
		list = append(list, x)
	}
	rows.Close()
	now := s.clock()
	for _, x := range list {
		id := x.id
		s.schedule(max(time.UnixMilli(x.at).Sub(now), 0), func() { s.verifyRemediation(context.Background(), id) })
	}
}

// decorate adds who tried to fix an incident to its recovery notice.
func (s *Server) decorate(n *notify.Notification) {
	if n.Event != "alert.resolved" {
		return
	}
	ctx := context.Background()
	var parts []string
	for _, id := range n.AlertIDs {
		for _, x := range s.remediations(ctx, id) {
			parts = append(parts, x.Action+" ("+who(x.Actor)+")")
		}
	}
	if len(parts) > 0 {
		n.Message += "\nAfter: " + strings.Join(parts, "; ") + "."
	}
}

// incidentView adds the self-healing fields to an incident.
type incidentView struct {
	uptime.Incident
	Remediations []Remediation `json:"remediations"`
	Escalated    bool          `json:"escalated"`
	// Diagnoses are the vigilante's (written by an AI from untrusted data).
	Diagnoses []vigilante.View `json:"diagnoses"`
}
