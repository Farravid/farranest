package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/farravid/farranest/internal/handsoff"
)

func (s *Server) handsOffRoutes() []Route {
	return []Route{
		r("GET", "/hands-off", "Overview", "handsOffList", "What a person marked as hands off: nothing changes it without asking", "read").with(s.handsOffList).io("", "[]HandsOff"),
		r("PUT", "/hands-off/{kind}/{ref}", "Overview", "handsOffSet", "Marks a service, container, machine or monitor as hands off (kind: service, container, machine, monitor)", "admin").person().with(s.handsOffSet).io("", ""),
		r("DELETE", "/hands-off/{kind}/{ref}", "Overview", "handsOffRemove", "Removes a hands off mark", "admin").person().with(s.handsOffRemove).io("", ""),
	}
}

// touched is the mark this request would touch.
func (s *Server) touched(r *http.Request, body []byte) *handsoff.Mark {
	keys, _ := handsoff.Touches(r.Method, r.URL.EscapedPath(), body)
	return s.HandsOff.Touched(r.Context(), keys)
}

// heldOff stops what nobody has said yes to: a key's request waits for a
// person, and an agent's, or the assistant's without a card, is refused. The
// pilot and the automatic updates act as the system and are stopped at the
// pilot's gate.
func (s *Server) heldOff(w http.ResponseWriter, r *http.Request, c *req, rt Route) bool {
	alone := c.Unasked || c.Agent != "" || c.Key != nil && !c.approved && !c.handsOn
	if !alone || !mutating(r) || s.HandsOff == nil {
		return false
	}
	m := s.touched(r, readBody(r))
	if m == nil {
		return false
	}
	if c.Key != nil {
		if rt.OperationID == "updatesApply" {
			var in struct{ Tag string }
			json.Unmarshal(readBody(r), &in)
			s.pinUpdate(r, in.Tag)
		}
		s.requestApproval(w, r, c, rt)
	} else {
		writeErr(w, http.StatusConflict, "hands_off", m.Note())
	}
	return true
}

func (s *Server) handsOffList(w http.ResponseWriter, r *http.Request, _ *req) {
	list, err := s.HandsOff.List(r.Context())
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, list)
}

func (s *Server) handsOffSet(w http.ResponseWriter, r *http.Request, c *req) {
	s.handsOffChange(w, r, c, "handsoff.set", "Marked %s as hands off",
		func(kind, ref string) error { return s.HandsOff.Set(r.Context(), kind, ref, c.actor()) })
}

func (s *Server) handsOffRemove(w http.ResponseWriter, r *http.Request, c *req) {
	s.handsOffChange(w, r, c, "handsoff.remove", "Removed the hands off mark of %s",
		func(kind, ref string) error { return s.HandsOff.Remove(r.Context(), kind, ref) })
}

func (s *Server) handsOffChange(w http.ResponseWriter, r *http.Request, c *req, action, summary string, change func(kind, ref string) error) {
	kind, ref := r.PathValue("kind"), r.PathValue("ref")
	name := s.HandsOff.Name(r.Context(), kind, ref)
	switch err := change(kind, ref); {
	case errors.Is(err, handsoff.ErrNotFound):
		writeErr(w, 404, "not_found", "")
		return
	case err != nil:
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.Audit.Record(r.Context(), c.actor(), action, kind+":"+ref, fmt.Sprintf(summary, name), nil)
	s.Hub.Publish("handsoff", map[string]any{"kind": kind, "ref": ref})
	w.WriteHeader(204)
}
