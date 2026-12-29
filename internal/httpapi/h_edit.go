package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/appedit"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/pilotgate"
)

// Changes of an app's files (internal/appedit).

// editAnswer is how long a request waits for the app to be checked. The
// chat gives up at three minutes.
const editAnswer = 150 * time.Second

func (s *Server) editErr(w http.ResponseWriter, err error) {
	var refused *fleet.LookError
	switch {
	case errors.Is(err, appedit.ErrOwn):
		writeErr(w, 403, "own_file", err.Error())
	case errors.Is(err, appedit.ErrBusy):
		writeErr(w, 409, "busy", err.Error())
	case errors.Is(err, appedit.ErrMoved), errors.Is(err, appedit.ErrGitDiffers):
		writeErr(w, 409, "moved", err.Error())
	case errors.Is(err, appedit.ErrOnly):
		writeErr(w, 403, "read_only", "Farranest is in read-only mode (FARRANEST_READ_ONLY)")
	case errors.As(err, &refused):
		writeErr(w, 409, "refused", err.Error())
	default:
		s.fleetErr(w, err)
	}
}

func (s *Server) editInput(w http.ResponseWriter, r *http.Request) (in appedit.Input, ok bool) {
	if s.Edits == nil {
		writeErr(w, 404, "not_found", "Not found")
		return in, false
	}
	return in, decode(w, r, &in)
}

func (s *Server) containerFilePreview(w http.ResponseWriter, r *http.Request, c *req) {
	in, ok := s.editInput(w, r)
	if !ok {
		return
	}
	p, err := s.Edits.Preview(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.editErr(w, err)
		return
	}
	writeJSON(w, 200, p)
}

func (s *Server) containerFileEdit(w http.ResponseWriter, r *http.Request, c *req) {
	in, ok := s.editInput(w, r)
	if !ok {
		return
	}
	if in.Version == "" {
		writeErr(w, 400, "bad_version", "The version of the file as it was read is missing")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), editAnswer)
	defer cancel()
	e, err := s.Edits.Apply(ctx, r.PathValue("id"), in, c.actor(), s.editSeen(r, c))
	var ask *appedit.ApprovalError
	switch {
	case errors.As(err, &ask) && c.Key != nil:
		// Approved is this preview, whatever happens to the files meanwhile.
		in.State = ask.Preview.State
		body, _ := json.Marshal(in)
		r.Body = io.NopCloser(bytes.NewReader(body))
		s.requestApproval(w, r, c, s.routeByOp("containerFileEdit"))
	case errors.As(err, &ask):
		writeErr(w, 409, "approval_required", err.Error())
	case e.Status == appedit.Reverted, e.Status == appedit.RevertFailed:
		writeErr(w, 409, e.Status, e.Message)
	case err != nil:
		s.editErr(w, err)
	default:
		writeJSON(w, 200, e)
	}
}

// editSeen: a person has seen what this change does. The pilot applies one
// that someone approved; its journal says so, not the header.
func (s *Server) editSeen(r *http.Request, c *req) bool {
	if c.User != nil {
		return !c.Unasked
	}
	if c.approved {
		return true
	}
	if c.Key != nil || c.Agent != "" {
		return false
	}
	var one int
	return s.Store.DB.QueryRowContext(r.Context(), `SELECT 1 FROM pilot_actions WHERE id=? AND action=? AND mode='ask' AND state='applying'`,
		r.Header.Get("X-Farranest-Pilot-Action"), pilotgate.ConfigEdit).Scan(&one) == nil
}

// editApprovalDetail is what the person decides on.
func (s *Server) editApprovalDetail(ctx context.Context, r *http.Request, body []byte) string {
	var in appedit.Input
	json.Unmarshal(body, &in)
	p, err := s.Edits.Preview(ctx, r.PathValue("id"), in)
	if err != nil {
		return err.Error()
	}
	if p.State != in.State {
		return appedit.ErrMoved.Error()
	}
	return strings.Join(p.Says(), "\n") + "\n" + agentproto.DiffText(p.Diff)
}
