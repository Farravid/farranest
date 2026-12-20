package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/uptime"
	"github.com/farravid/farranest/internal/vigilante"
)

var monitorErrors = map[string]string{
	"name_required":           "Enter a name",
	"invalid_type":            "Choose a monitor type",
	"target_required":         "Say what to check",
	"invalid_url":             "The address must start with http:// or https://",
	"invalid_interval":        "The interval must be between 10 s and 24 h",
	"invalid_timeout":         "The timeout must be between 1 and 120 s",
	"invalid_retries":         "The consecutive failures before alerting must be between 1 and 20",
	"invalid_retry_interval":  "Retries need at least 5 s",
	"invalid_expected_status": "The expected codes look like 200-299,301",
	"self_dependency":         "A service cannot depend on itself",
	"dependency_cycle":        "That dependency would create a loop",
	"archived":                "This monitor is archived: unarchive it to check it",
	"machine_required":        "The machine is missing",
	"invalid_threshold":       "The threshold needs a metric, value, window (1–240 min) and severity",
	"invalid_domain":          "Write a domain name, such as example.com",
	"invalid_domain_warn":     "The first warning must be between 1 and 365 days before expiry",
	"invalid_method":          "Choose GET, HEAD, POST, PUT, PATCH, DELETE or OPTIONS",
	"invalid_header":          "Each header needs a valid name, used once, and a value on one line",
	"body_too_large":          "The request body can be up to 64 KB",
	"invalid_auth":            "Basic authentication needs a user name without ':'",
	"auth_secret_required":    "Enter the token",
	"secret_needed":           "You changed the address to another server: enter the password, token and secret headers again (Farranest does not send the saved ones to another server)",
	"secrets_unavailable":     "Secrets can't be saved here",
}

func monitorErr(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, 404, "not_found", "That monitor no longer exists")
		return
	}
	if msg, ok := monitorErrors[err.Error()]; ok {
		writeErr(w, 400, err.Error(), msg)
		return
	}
	writeErr(w, 500, "internal", err.Error())
}

// monitorsList hides Farranest's own machine and threshold monitors (they live
// under /machines) unless ?all=1, and archived ones unless ?archived=1.
func (s *Server) monitorsList(w http.ResponseWriter, r *http.Request, c *req) {
	q := r.URL.Query()
	all, archived := q.Get("all") == "1", q.Get("archived") == "1"
	views := []uptime.View{}
	for _, v := range s.Engine.Views() {
		if (all || !v.IsSystem()) && (archived || v.ArchivedAt == nil) {
			views = append(views, v)
		}
	}
	writeJSON(w, 200, s.placed(r.Context(), views))
}

// placedMonitor is a monitor with where it lives (Monitor.place in
// app/src/api/types.ts). A separate object, not machineId: the editor sends
// the monitor back and must not move a check to another machine.
type placedMonitor struct {
	uptime.View
	Place *fleet.Place `json:"place,omitempty"`
}

func (s *Server) placed(ctx context.Context, views []uptime.View) []placedMonitor {
	var places map[int64]fleet.Place
	if s.Fleet != nil {
		refs := map[int64]string{}
		if rows, err := s.Store.DB.QueryContext(ctx, `SELECT id, source_ref FROM services WHERE source = 'docker'`); err == nil {
			for rows.Next() {
				var id int64
				var ref string
				if rows.Scan(&id, &ref) == nil {
					refs[id] = ref
				}
			}
			rows.Close()
		}
		places = s.Fleet.MonitorPlaces(views, refs)
	}
	out := make([]placedMonitor, len(views))
	for i, v := range views {
		out[i].View = v
		if p, ok := places[v.ID]; ok && p != (fleet.Place{}) {
			out[i].Place = &p
		}
	}
	return out
}

func (s *Server) monitorsGet(w http.ResponseWriter, r *http.Request, c *req) {
	id, _ := pathID(r)
	v, ok := s.Engine.View(id)
	if !ok {
		monitorErr(w, sql.ErrNoRows)
		return
	}
	writeJSON(w, 200, s.placed(r.Context(), []uptime.View{v})[0])
}

func (s *Server) monitorsCreate(w http.ResponseWriter, r *http.Request, c *req) {
	cfg := uptime.Config{Notify: true}
	if !decode(w, r, &cfg) {
		return
	}
	v, err := s.Engine.Create(r.Context(), cfg)
	if err != nil {
		monitorErr(w, err)
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "monitor.create", fmt.Sprintf("monitor:%d", v.ID), fmt.Sprintf("Monitor “%s” created", v.Name),
		audit.NewUndo("monitor.remove", map[string]int64{"id": v.ID}))
	writeJSON(w, 201, v)
}

func (s *Server) monitorsPatch(w http.ResponseWriter, r *http.Request, c *req) {
	id, _ := pathID(r)
	prev, tok, ok := s.Engine.Snapshot(id)
	if !ok {
		monitorErr(w, sql.ErrNoRows)
		return
	}
	next := prev
	// Partial update: the body overwrites only the fields it carries.
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &fields) != nil {
		writeErr(w, 400, "bad_request", "The request body is not valid JSON")
		return
	}
	// Decoding a list on top of the stored one keeps the old elements' fields
	// the new ones leave out: a plain header would inherit a sealed value.
	if _, ok := fields["headers"]; ok {
		next.Headers = nil
	}
	if err := json.Unmarshal(raw, &next); err != nil {
		writeErr(w, 400, "bad_request", "The request body is not valid JSON")
		return
	}
	next.ID = id
	v, err := s.Engine.Update(r.Context(), next)
	if err != nil {
		monitorErr(w, err)
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "monitor.update", fmt.Sprintf("monitor:%d", id), fmt.Sprintf("Monitor “%s” edited", v.Name),
		audit.NewUndo("monitor.restore", monitorSnap{prev, tok}))
	writeJSON(w, 200, v)
}

func (s *Server) monitorsDelete(w http.ResponseWriter, r *http.Request, c *req) {
	id, _ := pathID(r)
	prev, tok, ok := s.Engine.Snapshot(id)
	if !ok {
		monitorErr(w, sql.ErrNoRows)
		return
	}
	if err := s.Engine.Delete(r.Context(), id); err != nil {
		monitorErr(w, err)
		return
	}
	s.Store.DB.ExecContext(r.Context(), `UPDATE services SET monitor_id=NULL WHERE monitor_id=?`, id)
	s.Audit.Record(r.Context(), c.actor(), "monitor.delete", fmt.Sprintf("monitor:%d", id), fmt.Sprintf("Monitor “%s” deleted", prev.Name),
		audit.NewUndo("monitor.restore", monitorSnap{prev, tok}))
	s.Hub.Publish("services", map[string]int64{"monitorId": id})
	w.WriteHeader(204)
}

func (s *Server) monitorsPause(w http.ResponseWriter, r *http.Request, c *req) {
	id, _ := pathID(r)
	var body struct {
		Paused bool `json:"paused"`
	}
	if !decode(w, r, &body) {
		return
	}
	prev, tok, ok := s.Engine.Snapshot(id)
	if !ok {
		monitorErr(w, sql.ErrNoRows)
		return
	}
	v, err := s.Engine.SetPaused(r.Context(), id, body.Paused)
	if err != nil {
		monitorErr(w, err)
		return
	}
	msg := fmt.Sprintf("Monitor “%s” resumed", v.Name)
	if body.Paused {
		msg = fmt.Sprintf("Monitor “%s” paused", v.Name)
	}
	s.Audit.Record(r.Context(), c.actor(), "monitor.pause", fmt.Sprintf("monitor:%d", id), msg,
		audit.NewUndo("monitor.restore", monitorSnap{prev, tok}))
	writeJSON(w, 200, v)
}

func (s *Server) monitorsArchive(w http.ResponseWriter, r *http.Request, c *req) {
	s.monitorArchiveRoute(w, r, c, true)
}

func (s *Server) monitorsUnarchive(w http.ResponseWriter, r *http.Request, c *req) {
	s.monitorArchiveRoute(w, r, c, false)
}

func (s *Server) monitorArchiveRoute(w http.ResponseWriter, r *http.Request, c *req, archived bool) {
	id, _ := pathID(r)
	prev, tok, ok := s.Engine.Snapshot(id)
	if !ok {
		monitorErr(w, sql.ErrNoRows)
		return
	}
	v, err := s.Engine.SetArchived(r.Context(), id, archived)
	if err != nil {
		monitorErr(w, err)
		return
	}
	if (prev.ArchivedAt != nil) != archived {
		action := "monitor.archive"
		msg := fmt.Sprintf("Monitor “%s” archived (not checked and no alerts; its history is kept)", v.Name)
		if !archived {
			action, msg = "monitor.unarchive", fmt.Sprintf("Monitor “%s” unarchived", v.Name)
		}
		s.Audit.Record(r.Context(), c.actor(), action, fmt.Sprintf("monitor:%d", id), msg,
			audit.NewUndo("monitor.restore", monitorSnap{prev, tok}))
	}
	writeJSON(w, 200, v)
}

func (s *Server) monitorsCheck(w http.ResponseWriter, r *http.Request, c *req) {
	id, _ := pathID(r)
	hb, err := s.Engine.CheckNow(r.Context(), id)
	if err != nil {
		if err.Error() == "push_cannot_check" {
			writeErr(w, 400, "push_cannot_check", "Push monitors wait for the service to call in; they cannot be run by hand")
			return
		}
		monitorErr(w, err)
		return
	}
	writeJSON(w, 200, hb)
}

func (s *Server) monitorsHistory(w http.ResponseWriter, r *http.Request, c *req) {
	id, _ := pathID(r)
	h, err := uptime.LoadHistory(r.Context(), s.Store.DB, id, r.URL.Query().Get("range"), time.Now())
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, h)
}

func (s *Server) monitorsHeartbeats(w http.ResponseWriter, r *http.Request, c *req) {
	id, _ := pathID(r)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 1440 {
		limit = 90
	}
	out, err := uptime.Heartbeats(r.Context(), s.Store.DB, id, limit)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// monitorsHeartbeatsAll gives the latest checks of every monitor in one
// query, keyed by monitor id, so the list does not ask once per row. It skips the
// monitors GET /monitors hides.
func (s *Server) monitorsHeartbeatsAll(w http.ResponseWriter, r *http.Request, c *req) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 1440 {
		limit = 90
	}
	out, err := uptime.HeartbeatsAll(r.Context(), s.Store.DB, limit)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	// The same monitors as GET /monitors, with the same ?all=1 and ?archived=1.
	q := r.URL.Query()
	listed := s.Engine.ListedIDs(q.Get("all") == "1", q.Get("archived") == "1")
	for id := range out {
		if !listed[id] {
			delete(out, id)
		}
	}
	writeJSON(w, 200, out)
}

func (s *Server) incidentsList(w http.ResponseWriter, r *http.Request, c *req) {
	mid, _ := strconv.ParseInt(r.URL.Query().Get("monitorId"), 10, 64)
	var list []uptime.Incident
	var err error
	if machine, _ := strconv.ParseInt(r.URL.Query().Get("machineId"), 10, 64); machine != 0 {
		list, err = uptime.MachineIncidents(r.Context(), s.Store.DB, machine, 200)
	} else {
		list, err = uptime.Incidents(r.Context(), s.Store.DB, mid, 200)
	}
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	out := make([]incidentView, len(list))
	for i, in := range list {
		out[i] = incidentView{Incident: in, Remediations: s.remediations(r.Context(), in.ID), Escalated: s.escalated(r.Context(), in.ID),
			Diagnoses: vigilante.For(r.Context(), s.Store.DB, in.ID)}
	}
	writeJSON(w, 200, out)
}

func (s *Server) maintenanceList(w http.ResponseWriter, r *http.Request, c *req) {
	out, err := uptime.ListWindows(r.Context(), s.Store.DB, time.Now())
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) maintenanceCreate(w http.ResponseWriter, r *http.Request, c *req) {
	var win uptime.Window
	if !decode(w, r, &win) {
		return
	}
	win.ID = 0
	win.CreatedBy = c.actor()
	if win.Name == "" {
		win.Name = "Mantenimiento"
	}
	if win.Recurrence == "" {
		win.Recurrence = "none"
	}
	switch win.Recurrence {
	case "none", "daily", "weekly":
	default:
		writeErr(w, 400, "invalid_recurrence", "Repeat must be none, daily or weekly")
		return
	}
	// A window silences alerts. A key (an agent that a log can mislead) gets
	// one bounded window over named monitors, as through MCP: an empty list
	// means every monitor, and a recurring or endless window would silence
	// them for good.
	if c.Key != nil && (len(win.MonitorIDs) == 0 || len(win.MonitorIDs) > 50 || win.Recurrence != "none" || win.EndsAt.Sub(win.StartsAt) > 4*time.Hour) {
		writeErr(w, 400, "invalid_window", "An API key can open one window of up to 4 hours over 1 to 50 monitors, without repeating")
		return
	}
	id, err := s.Engine.OpenWindow(r.Context(), win)
	if err != nil {
		writeErr(w, 400, "invalid_window", "The end must be after the start")
		return
	}
	win.ID = id
	s.Audit.Record(r.Context(), c.actor(), "maintenance.create", fmt.Sprintf("maintenance:%d", id), fmt.Sprintf("Maintenance window “%s” scheduled", win.Name),
		audit.NewUndo("maintenance.remove", map[string]int64{"id": id}))
	s.Hub.Publish("monitor", map[string]any{"maintenance": id})
	writeJSON(w, 201, win)
}

func (s *Server) maintenanceDelete(w http.ResponseWriter, r *http.Request, c *req) {
	id, _ := pathID(r)
	prev, err := s.Engine.CloseWindow(r.Context(), id)
	if err != nil {
		writeErr(w, 404, "not_found", "That window no longer exists")
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "maintenance.delete", fmt.Sprintf("maintenance:%d", id), fmt.Sprintf("Maintenance window “%s” removed", prev.Name),
		audit.NewUndo("maintenance.restore", prev))
	w.WriteHeader(204)
}

func (s *Server) push(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var ping *float64
	if v, err := strconv.ParseFloat(q.Get("ping"), 64); err == nil {
		ping = &v
	}
	if err := s.Engine.Push(r.PathValue("token"), q.Get("status"), q.Get("msg"), ping); err != nil {
		writeErr(w, 404, "unknown_token", "That push link does not exist")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) uptimeSummary(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, s.Engine.Summary(r.Context()))
}
