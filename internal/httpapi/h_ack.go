package httpapi

import (
	"fmt"
	"net/http"
	"time"

	"github.com/farravid/farranest/internal/uptime"
)

// incidentAck acknowledges an open incident: people get no more notices
// about it until it resolves (the recovery notice still goes out).
func (s *Server) incidentAck(w http.ResponseWriter, r *http.Request, c *req) {
	s.setIncidentMute(w, r, c, `UPDATE incidents SET acked_at=?, acked_by=? WHERE id=? AND ended_at IS NULL`,
		func(id int64) []any { return []any{time.Now().UnixMilli(), c.actor(), id} },
		"incident.ack", "Incident %d acknowledged")
}

// incidentUnack undoes an acknowledgement.
func (s *Server) incidentUnack(w http.ResponseWriter, r *http.Request, c *req) {
	s.setIncidentMute(w, r, c, `UPDATE incidents SET acked_at=NULL, acked_by='' WHERE id=? AND ended_at IS NULL`,
		func(id int64) []any { return []any{id} },
		"incident.unack", "Incident %d no longer acknowledged")
}

// incidentSilence silences an open incident for some minutes (0 lifts it).
func (s *Server) incidentSilence(w http.ResponseWriter, r *http.Request, c *req) {
	var in struct {
		Minutes int `json:"minutes"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Minutes < 0 || in.Minutes > 7*24*60 {
		writeErr(w, 400, "invalid_minutes", "Silence for 0 to 10080 minutes (a week)")
		return
	}
	var until any
	summary := "Incident %d silenced"
	if in.Minutes > 0 {
		until = time.Now().Add(time.Duration(in.Minutes) * time.Minute).UnixMilli()
	} else {
		summary = "Incident %d no longer silenced"
	}
	s.setIncidentMute(w, r, c, `UPDATE incidents SET silenced_until=? WHERE id=? AND ended_at IS NULL`,
		func(id int64) []any { return []any{until, id} }, "incident.silence", summary)
}

func (s *Server) setIncidentMute(w http.ResponseWriter, r *http.Request, c *req, q string, args func(int64) []any, action, summary string) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "bad_id", "")
		return
	}
	res, err := s.Store.DB.ExecContext(r.Context(), q, args(id)...)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 409, "not_open", "Only an open incident can be acknowledged or silenced")
		return
	}
	in, err := uptime.IncidentByID(r.Context(), s.Store.DB, id)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.Audit.Record(r.Context(), c.actor(), action, fmt.Sprintf("incident:%d", id), fmt.Sprintf(summary, id), nil)
	s.Hub.Publish("incident", map[string]any{"id": id})
	writeJSON(w, 200, in)
}
