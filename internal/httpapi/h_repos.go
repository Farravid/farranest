package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
)

// restic repositories (step 1 of the backup plan): Farranest reads them through
// the agent of their machine; the password stays there.

func (s *Server) repoRoutes() []Route {
	return []Route{
		r("GET", "/backups/repos", "Backups", "reposList", "Restic repositories with the latest Farranest read from them (snapshots, size, check, restores)", "read").with(s.reposList).io("", "[]Repo"),
		r("POST", "/backups/repos", "Backups", "reposCreate", "Adds a restic repository that Farranest reads through its machine's agent (paths only: the password never leaves the machine)", "admin").with(s.reposCreate).io("RepoInput", "Repo"),
		r("POST", "/backups/repos/init", "Backups", "reposInit", "Creates a restic repository with restic init on its machine and adds it. Never touches a repository that already exists (409)", "admin").person().acts().with(s.reposInit).io("InitRepoInput", "Repo"),
		r("GET", "/backups/repos/{id}", "Backups", "reposGet", "A repository", "read").with(s.reposGet).io("", "Repo"),
		r("DELETE", "/backups/repos/{id}", "Backups", "reposDelete", "Removes a repository from Farranest (the repository itself is untouched)", "admin").with(s.reposDelete).io("", "Object"),
		r("POST", "/backups/repos/{id}/refresh", "Backups", "reposRefresh", "Reads snapshots and size again (in the background)", "admin").acts().with(s.reposRefresh).io("", "Object"),
		r("GET", "/backups/repos/{id}/snapshots", "Backups", "reposSnapshots", "Snapshots of the repository, newest first (what was last read)", "read").with(s.reposSnapshots).io("", "[]Object"),
		r("GET", "/backups/repos/{id}/ls", "Backups", "reposLs", "Contents of a folder in a snapshot (snapshot=, path=)", "admin").with(s.reposLs).io("", "[]Object"),
		r("POST", "/backups/repos/{id}/check", "Backups", "reposCheck", "\"Doctor\": restic check in the background; with unlock it first removes stale locks", "admin").acts().with(s.reposCheck).io("Object", "Object"),
		r("POST", "/backups/repos/{id}/restore", "Backups", "reposRestore", "Restores files from a snapshot into a new folder under /var/restores on its machine (never over the originals)", "admin").acts().with(s.reposRestore).io("Object", "Object"),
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

func (s *Server) reposInit(w http.ResponseWriter, r *http.Request, c *req) {
	var in fleet.InitRepoInput
	if !decode(w, r, &in) {
		return
	}
	out, err := s.Fleet.InitRepo(r.Context(), in, c.actor())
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
