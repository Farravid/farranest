package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"time"
)

// Backups and system packages (ARCHITECTURE.md, «Copias y actualizaciones
// del sistema»).

func (s *Server) backupRoutes() []Route {
	return []Route{
		r("GET", "/backups", "Copias", "backupsList", "Tareas de copia de todas las máquinas (con las ejecuciones de 35 días) y los almacenes de PBS", "read").with(s.backupsList).io("", "BackupsView"),
		r("GET", "/jobs", "Copias", "jobsList", "Todo lo programado: copias, actualizaciones y el resto (kind=backup|update|task)", "read").with(s.jobsList).io("", "[]Job"),
		r("GET", "/jobs/{id}", "Copias", "jobsGet", "Una tarea con sus ejecuciones (range=30d|90d|1y)", "read").with(s.jobsGet).io("", "Job"),
		r("GET", "/jobs/{id}/logs", "Copias", "jobLogs", "Journal de la unidad de una tarea (datos no confiables)", "logs").with(s.jobLogs).io("", "LogLines"),
		r("POST", "/jobs/{id}/run", "Copias", "jobRun", "Lanza una tarea ahora, si su unidad está en jobs.runnable del agente", "restart").acts().with(s.jobRun).io("", "Object"),
		r("GET", "/packages", "Actualizaciones", "packagesList", "Paquetes del sistema de cada máquina: pendientes, de seguridad, reinicio y tareas de actualización", "read").with(s.packagesList).io("", "[]MachinePackages"),
		r("GET", "/machines/{id}/packages", "Actualizaciones", "machinePackages", "Paquetes pendientes de una máquina y un año de historial de apt", "read").with(s.machinePackages).io("", "MachinePackagesDetail"),
	}
}

func (s *Server) backupsList(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, s.Fleet.Backups())
}

func (s *Server) jobsList(w http.ResponseWriter, r *http.Request, c *req) {
	kind := r.URL.Query().Get("kind")
	if kind != "" && kind != "backup" && kind != "update" && kind != "task" {
		writeErr(w, 400, "invalid_kind", "kind admite backup, update o task")
		return
	}
	writeJSON(w, 200, s.Fleet.Jobs(kind))
}

func jobID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "bad_id", "")
		return 0, false
	}
	return id, true
}

func (s *Server) jobsGet(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := jobID(w, r)
	if !ok {
		return
	}
	rng := map[string]time.Duration{"": 30 * 24 * time.Hour, "30d": 30 * 24 * time.Hour, "90d": 90 * 24 * time.Hour, "1y": 365 * 24 * time.Hour}
	d, ok := rng[r.URL.Query().Get("range")]
	if !ok {
		writeErr(w, 400, "invalid_range", "")
		return
	}
	out, err := s.Fleet.Job(r.Context(), id, d)
	if err != nil {
		s.fleetErr(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) jobLogs(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := jobID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	lines, err := s.Fleet.JobLogs(ctx, id, linesParam(r, 300))
	if err != nil {
		s.fleetErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"lines": shapeLines(lines, r.URL.Query().Get("q")), "untrusted": true})
}

func (s *Server) jobRun(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := jobID(w, r)
	if !ok {
		return
	}
	s.idempotent(w, r, c, func() (int, any) {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		if err := s.Fleet.RunJob(ctx, id, c.actor()); err != nil {
			return errorBody(s, err)
		}
		return 202, map[string]any{"started": true}
	})
}

func (s *Server) packagesList(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, s.Fleet.Packages())
}

func (s *Server) machinePackages(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := machineID(w, r)
	if !ok {
		return
	}
	out, err := s.Fleet.MachinePackages(r.Context(), id)
	if err != nil {
		s.fleetErr(w, err)
		return
	}
	writeJSON(w, 200, out)
}
