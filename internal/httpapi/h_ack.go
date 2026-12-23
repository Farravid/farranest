package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/farravid/farranest/internal/audit"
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
	was, _ := s.incidentMute(r.Context(), id, action != "incident.silence")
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
	s.Audit.Record(r.Context(), c.actor(), action, fmt.Sprintf("incident:%d", id), fmt.Sprintf(summary, id), audit.NewUndo("incident.mute", was))
	s.Hub.Publish("incident", map[string]any{"id": id})
	writeJSON(w, 200, in)
}

// muteWas is how an incident was acknowledged, or silenced: only the one that
// changed, so that undoing it leaves the other alone.
type muteWas struct {
	ID       int64       `json:"id"`
	Started  int64       `json:"started"` // tells it from a later one with its number
	Ack      *ackWas     `json:"ack,omitempty"`
	Silenced *silenceWas `json:"silenced,omitempty"`
}

type ackWas struct {
	At *int64 `json:"at"`
	By string `json:"by"`
}

type silenceWas struct {
	Until *int64 `json:"until"`
}

func (s *Server) incidentMute(ctx context.Context, id int64, ack bool) (muteWas, error) {
	w, a, z := muteWas{ID: id}, ackWas{}, silenceWas{}
	err := s.Store.DB.QueryRowContext(ctx, `SELECT started_at, acked_at, acked_by, silenced_until FROM incidents WHERE id=?`, id).Scan(&w.Started, &a.At, &a.By, &z.Until)
	if ack {
		w.Ack = &a
	} else {
		w.Silenced = &z
	}
	return w, err
}

// heir is the incident where what d put on one goes on: down and degraded are
// different incidents, and the next one inherits both marks (Engine) unless it is worse.
// Not one where someone has changed the mark since.
func (s *Server) heir(ctx context.Context, d muteWas) muteWas {
	mark := `n.silenced_until IS p.silenced_until`
	if d.Ack != nil {
		mark = `n.acked_at IS p.acked_at AND n.acked_by=p.acked_by`
	}
	for s.Store.DB.QueryRowContext(ctx, `SELECT n.id, n.started_at FROM incidents p JOIN incidents n
		ON n.monitor_id=p.monitor_id AND n.id>p.id AND n.started_at=p.ended_at AND (n.status<>'down' OR p.status='down')
		WHERE p.id=? AND p.started_at=? AND p.end_reason='' AND `+mark, d.ID, d.Started).Scan(&d.ID, &d.Started) == nil {
	}
	return d
}

func (s *Server) incidentMuteBack(ctx context.Context, data json.RawMessage) *audit.Undo {
	var d muteWas
	json.Unmarshal(data, &d)
	d = s.heir(ctx, d)
	now, err := s.incidentMute(ctx, d.ID, d.Ack != nil)
	if err != nil {
		return nil
	}
	return audit.NewUndo("incident.mute", now)
}

func (s *Server) restoreIncidentMute(ctx context.Context, data json.RawMessage) error {
	var d muteWas
	if err := json.Unmarshal(data, &d); err != nil {
		return err
	}
	d = s.heir(ctx, d)
	q, args := `UPDATE incidents SET silenced_until=?`, []any{}
	if d.Ack != nil {
		q, args = `UPDATE incidents SET acked_at=?, acked_by=?`, []any{d.Ack.At, d.Ack.By}
	} else if d.Silenced != nil {
		args = []any{d.Silenced.Until}
	}
	res, err := s.Store.DB.ExecContext(ctx, q+` WHERE id=? AND started_at=? AND ended_at IS NULL`, append(args, d.ID, d.Started)...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("the incident is already over")
	}
	s.Hub.Publish("incident", map[string]any{"id": d.ID})
	return nil
}
