package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"sync"

	"github.com/farravid/farranest/internal/diagnose"
)

// diagnoser keeps one collector: its limits are for all the diagnoses at once.
type diagnoser struct {
	once sync.Once
	c    *diagnose.Collector
}

func (s *Server) diagnose(w http.ResponseWriter, r *http.Request, c *req) {
	sub, err := diagnose.ParseSubject(r.URL.Query().Get)
	if err != nil {
		writeErr(w, 400, "bad_subject", err.Error())
		return
	}
	s.diagnoser.once.Do(func() { s.diagnoser.c = diagnose.New(s, s.clock) })
	rep, err := s.diagnoser.c.Diagnose(r.Context(), c.caller(), sub)
	var e *diagnose.Error
	switch {
	case errors.As(err, &e):
		writeErr(w, e.Status, e.Code, e.Message)
	case err != nil:
		writeErr(w, 504, "slow", err.Error())
	default:
		if s.Memory != nil && sub.Kind == "incident" {
			id, _ := strconv.ParseInt(sub.ID, 10, 64)
			s.Memory.Used(r.Context(), id, rep.NoteIDs)
		}
		writeJSON(w, 200, rep)
	}
}
