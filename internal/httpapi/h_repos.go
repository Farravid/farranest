package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
)

// restic repositories (plan-copias-farranest.md, step 1): Farranest reads them through
// the agent of their machine; the password stays there.

func (s *Server) repoRoutes() []Route {
	return []Route{
		r("GET", "/backups/repos", "Copias", "reposList", "Repositorios de restic con lo último que Farranest leyó de ellos (instantáneas, tamaño, comprobación, restauraciones)", "read").with(s.reposList).io("", "[]Repo"),
		r("POST", "/backups/repos", "Copias", "reposCreate", "Añade un repositorio de restic que Farranest leerá por el agente de su máquina (solo rutas: la contraseña no sale de la máquina)", "admin").with(s.reposCreate).io("RepoInput", "Repo"),
		r("GET", "/backups/repos/{id}", "Copias", "reposGet", "Un repositorio", "read").with(s.reposGet).io("", "Repo"),
		r("DELETE", "/backups/repos/{id}", "Copias", "reposDelete", "Quita un repositorio de Farranest (el repositorio no se toca)", "admin").with(s.reposDelete).io("", "Object"),
		r("POST", "/backups/repos/{id}/refresh", "Copias", "reposRefresh", "Vuelve a leer instantáneas y tamaño (en segundo plano)", "admin").acts().with(s.reposRefresh).io("", "Object"),
		r("GET", "/backups/repos/{id}/snapshots", "Copias", "reposSnapshots", "Instantáneas del repositorio, la más reciente primero (lo último leído)", "read").with(s.reposSnapshots).io("", "[]Object"),
		r("GET", "/backups/repos/{id}/ls", "Copias", "reposLs", "Contenido de una carpeta de una instantánea (snapshot=, path=)", "admin").with(s.reposLs).io("", "[]Object"),
		r("POST", "/backups/repos/{id}/check", "Copias", "reposCheck", "«Doctor»: restic check en segundo plano, y con unlock quita antes los cerrojos viejos", "admin").acts().with(s.reposCheck).io("Object", "Object"),
		r("POST", "/backups/repos/{id}/restore", "Copias", "reposRestore", "Restaura ficheros de una instantánea en una carpeta nueva de /var/lib/farranest/restores de su máquina (nunca encima de los originales)", "admin").acts().with(s.reposRestore).io("Object", "Object"),
	}
}

func repoID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "bad_id", "")
		return 0, false
	}
	return id, true
}

func (s *Server) reposList(w http.ResponseWriter, r *http.Request, c *req) {
	out, err := s.Fleet.Repos(r.Context())
	if err != nil {
		s.taskErr(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) reposCreate(w http.ResponseWriter, r *http.Request, c *req) {
	var in fleet.RepoInput
	if !decode(w, r, &in) {
		return
	}
	out, err := s.Fleet.CreateRepo(r.Context(), in, c.actor())
	if err != nil {
		s.taskErr(w, err)
		return
	}
	writeJSON(w, 201, out)
}

func (s *Server) reposGet(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := repoID(w, r)
	if !ok {
		return
	}
	out, err := s.Fleet.Repo(r.Context(), id)
	if err != nil {
		s.taskErr(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) reposDelete(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := repoID(w, r)
	if !ok {
		return
	}
	if err := s.Fleet.DeleteRepo(r.Context(), id, c.actor()); err != nil {
		s.taskErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": true})
}

func (s *Server) reposRefresh(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := repoID(w, r)
	if !ok {
		return
	}
	if _, err := s.Fleet.Repo(r.Context(), id); err != nil {
		s.taskErr(w, err)
		return
	}
	go s.Fleet.RefreshRepo(context.WithoutCancel(r.Context()), id)
	writeJSON(w, 202, map[string]any{"refreshing": true})
}

func (s *Server) reposSnapshots(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := repoID(w, r)
	if !ok {
		return
	}
	out, err := s.Fleet.RepoSnapshots(r.Context(), id)
	if err != nil {
		s.taskErr(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) reposLs(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := repoID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 11*time.Minute)
	defer cancel()
	out, err := s.Fleet.RepoLs(ctx, id, r.URL.Query().Get("snapshot"), r.URL.Query().Get("path"))
	if err != nil {
		s.taskErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"nodes": out, "untrusted": true})
}

func (s *Server) reposCheck(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := repoID(w, r)
	if !ok {
		return
	}
	var in struct {
		Unlock bool `json:"unlock"`
	}
	if r.ContentLength != 0 && !decode(w, r, &in) {
		return
	}
	op, err := s.Fleet.StartRepoOp(r.Context(), id, "check", agentproto.ResticArgs{Unlock: in.Unlock}, c.actor())
	if err != nil {
		s.taskErr(w, err)
		return
	}
	writeJSON(w, 202, op)
}

func (s *Server) reposRestore(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := repoID(w, r)
	if !ok {
		return
	}
	var in struct {
		Snapshot string   `json:"snapshot"`
		Include  []string `json:"include"`
	}
	if !decode(w, r, &in) {
		return
	}
	op, err := s.Fleet.StartRepoOp(r.Context(), id, "restore", agentproto.ResticArgs{Snapshot: in.Snapshot, Include: in.Include}, c.actor())
	if err != nil {
		s.taskErr(w, err)
		return
	}
	writeJSON(w, 202, op)
}
