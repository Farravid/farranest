package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/farravid/farranest/internal/backup"
)

// Copies of Farranest's own database (Settings › Backup and restore). The
// restore is not a route: it runs as `farranest restore <file>` with the hub
// stopped (ARCHITECTURE.md, "Backing up Farranest").
func (s *Server) selfBackupRoutes() []Route {
	return []Route{
		r("GET", "/system/backup", "System", "selfBackupDownload", "Downloads a consistent copy of Farranest's database, settings included; secrets stay encrypted with FARRANEST_SECRET_KEY", "admin").person().with(s.selfBackupDownload).stream("application/vnd.sqlite3"),
		r("GET", "/system/backup/status", "System", "selfBackupStatus", "Where automatic copies go and how the last one went", "admin").person().with(s.selfBackupStatus).io("", "SelfBackupStatus"),
	}
}

func (s *Server) selfBackupDownload(w http.ResponseWriter, r *http.Request, c *req) {
	b := make([]byte, 8)
	rand.Read(b)
	// In the data directory: the same filesystem as the database, never /tmp.
	tmp := filepath.Join(s.Cfg.DataDir, ".export-"+hex.EncodeToString(b)+".db")
	defer os.Remove(tmp)
	now := timeNow()
	if _, err := backup.Export(r.Context(), s.Store.DB, tmp, s.Version, s.Backup.Box, now); err != nil {
		s.Log.Error("export", "err", err)
		writeErr(w, http.StatusInternalServerError, "export_failed", "The copy could not be made; the log says why")
		return
	}
	f, err := os.Open(tmp)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "export_failed", "The copy could not be made; the log says why")
		return
	}
	defer f.Close()
	// Out of the folder already: it stays readable while open, and nothing is
	// left behind if Farranest stops halfway.
	os.Remove(tmp)
	if fi, err := f.Stat(); err == nil {
		w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	}
	w.Header().Set("Content-Type", "application/vnd.sqlite3")
	w.Header().Set("Content-Disposition", `attachment; filename="`+backup.FileName("", now)+`"`)
	s.Audit.Record(r.Context(), c.actor(), "system.backup", "system:backup", "Downloaded a copy of Farranest", nil)
	io.Copy(w, f)
}

func (s *Server) selfBackupStatus(w http.ResponseWriter, r *http.Request, c *req) {
	out := map[string]any{"dir": s.Backup.Dir(), "last": nil}
	if st, ok := s.Backup.Status(r.Context()); ok {
		out["last"] = st
	}
	writeJSON(w, 200, out)
}
