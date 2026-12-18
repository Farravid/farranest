package httpapi

import (
	"errors"
	"net/http"

	"github.com/farravid/farranest/internal/overview"
)

func (s *Server) overviewPrefs() *overview.Prefs { return &overview.Prefs{DB: s.Store.DB} }

func (s *Server) overviewLayoutGet(w http.ResponseWriter, r *http.Request, c *req) {
	l, err := s.overviewPrefs().Get(r.Context(), c.User.ID)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, l)
}

func (s *Server) overviewLayoutPut(w http.ResponseWriter, r *http.Request, c *req) {
	var body struct {
		Sections []overview.Section `json:"sections"`
	}
	if !decode(w, r, &body) {
		return
	}
	l, err := s.overviewPrefs().Save(r.Context(), c.User.ID, body.Sections)
	switch {
	case errors.Is(err, overview.ErrInvalid):
		writeErr(w, 400, "invalid", err.Error())
	case err != nil:
		writeErr(w, 500, "internal", err.Error())
	default:
		writeJSON(w, 200, l)
	}
}

func (s *Server) overviewLayoutReset(w http.ResponseWriter, r *http.Request, c *req) {
	if err := s.overviewPrefs().Reset(r.Context(), c.User.ID); err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, overview.Default())
}
