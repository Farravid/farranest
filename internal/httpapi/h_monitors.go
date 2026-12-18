package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/uptime"
	"github.com/farravid/farranest/internal/vigilante"
)

var monitorErrors = map[string]string{
	"name_required":           "Escribe un nombre",
	"invalid_type":            "Elige un tipo de comprobación",
	"target_required":         "Indica qué hay que comprobar",
	"invalid_url":             "La dirección debe empezar por http:// o https://",
	"invalid_interval":        "El intervalo debe estar entre 10 s y 24 h",
	"invalid_timeout":         "El tiempo de espera debe estar entre 1 y 120 s",
	"invalid_retries":         "Los fallos seguidos antes de avisar deben estar entre 1 y 20",
	"invalid_retry_interval":  "Los reintentos necesitan al menos 5 s",
	"invalid_expected_status": "Los códigos esperados tienen la forma 200-299,301",
	"self_dependency":         "Un servicio no puede depender de sí mismo",
	"dependency_cycle":        "Esa dependencia crearía un círculo",
	"archived":                "Esta comprobación está archivada: desarchívala para comprobarla",
	"machine_required":        "Falta la máquina",
	"invalid_threshold":       "El umbral necesita métrica, valor, ventana (1–240 min) y gravedad",
}

func monitorErr(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, 404, "not_found", "Esa comprobación ya no existe")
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
	s.Audit.Record(r.Context(), c.actor(), "monitor.create", fmt.Sprintf("monitor:%d", v.ID), "Comprobación «"+v.Name+"» creada",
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
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(&next); err != nil {
		writeErr(w, 400, "bad_request", "El cuerpo de la petición no es JSON válido")
		return
	}
	next.ID = id
	v, err := s.Engine.Update(r.Context(), next)
	if err != nil {
		monitorErr(w, err)
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "monitor.update", fmt.Sprintf("monitor:%d", id), "Comprobación «"+v.Name+"» editada",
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
	s.Audit.Record(r.Context(), c.actor(), "monitor.delete", fmt.Sprintf("monitor:%d", id), "Comprobación «"+prev.Name+"» borrada",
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
	verb := "reanudada"
	if body.Paused {
		verb = "en pausa"
	}
	s.Audit.Record(r.Context(), c.actor(), "monitor.pause", fmt.Sprintf("monitor:%d", id), "Comprobación «"+v.Name+"» "+verb,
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
		action, verb := "monitor.archive", "archivada (no se comprueba ni avisa; su historial se conserva)"
		if !archived {
			action, verb = "monitor.unarchive", "desarchivada"
		}
		s.Audit.Record(r.Context(), c.actor(), action, fmt.Sprintf("monitor:%d", id), "Comprobación «"+v.Name+"» "+verb,
			audit.NewUndo("monitor.restore", monitorSnap{prev, tok}))
	}
	writeJSON(w, 200, v)
}

func (s *Server) monitorsCheck(w http.ResponseWriter, r *http.Request, c *req) {
	id, _ := pathID(r)
	hb, err := s.Engine.CheckNow(r.Context(), id)
	if err != nil {
		if err.Error() == "push_cannot_check" {
			writeErr(w, 400, "push_cannot_check", "Las comprobaciones push esperan a que el servicio llame; no se pueden lanzar a mano")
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

func (s *Server) incidentsList(w http.ResponseWriter, r *http.Request, c *req) {
	mid, _ := strconv.ParseInt(r.URL.Query().Get("monitorId"), 10, 64)
	list, err := uptime.Incidents(r.Context(), s.Store.DB, mid, 200)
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
		writeErr(w, 400, "invalid_recurrence", "La repetición debe ser ninguna, diaria o semanal")
		return
	}
	id, err := s.Engine.OpenWindow(r.Context(), win)
	if err != nil {
		writeErr(w, 400, "invalid_window", "El final debe ser posterior al inicio")
		return
	}
	win.ID = id
	s.Audit.Record(r.Context(), c.actor(), "maintenance.create", fmt.Sprintf("maintenance:%d", id), "Ventana de mantenimiento «"+win.Name+"» programada",
		audit.NewUndo("maintenance.remove", map[string]int64{"id": id}))
	s.Hub.Publish("monitor", map[string]any{"maintenance": id})
	writeJSON(w, 201, win)
}

func (s *Server) maintenanceDelete(w http.ResponseWriter, r *http.Request, c *req) {
	id, _ := pathID(r)
	prev, err := s.Engine.CloseWindow(r.Context(), id)
	if err != nil {
		writeErr(w, 404, "not_found", "Esa ventana ya no existe")
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "maintenance.delete", fmt.Sprintf("maintenance:%d", id), "Ventana de mantenimiento «"+prev.Name+"» quitada",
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
		writeErr(w, 404, "unknown_token", "Ese enlace push no existe")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) uptimeSummary(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, s.Engine.Summary(r.Context()))
}
