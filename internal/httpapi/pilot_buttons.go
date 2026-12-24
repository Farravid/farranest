package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/review"
)

// pilotButton is public at the router: the ntfy button of an action an agent
// proposed (pilot.askNotify), with its one-time token (?t=). Deciding goes
// through the same review item as the web's "Approve".
func (s *Server) pilotButton(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !s.setupDone(ctx) {
		writeErr(w, http.StatusConflict, "setup_required", "")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, 400, "bad_id", "")
		return
	}
	verb := "approve"
	if strings.HasSuffix(r.URL.Path, "/reject") {
		verb = "reject"
	}
	var state, title string
	var created int64
	var okHash, noHash []byte
	var reviewID sql.NullInt64
	err = s.Store.DB.QueryRowContext(ctx, `SELECT state, title, created_at, approve_token, reject_token, review_id FROM pilot_actions WHERE id=?`, id).Scan(&state, &title, &created, &okHash, &noHash, &reviewID)
	want := okHash
	if verb == "reject" {
		want = noHash
	}
	h := sha256.Sum256([]byte(r.URL.Query().Get("t")))
	if err != nil || state != "awaiting" && state != "skipped" || !reviewID.Valid || len(want) == 0 || subtle.ConstantTimeCompare(h[:], want) != 1 || timeNow().Sub(time.UnixMilli(created)) > pilot.ApprovalTTL {
		writeErr(w, http.StatusForbidden, "bad_token", "This link is no longer valid: it expired or was already used")
		return
	}
	// The tokens die with the decision, whichever way it goes; only the
	// request that clears them decides (two taps at once, a retry).
	res, err := s.Store.DB.ExecContext(ctx, `UPDATE pilot_actions SET approve_token=NULL, reject_token=NULL WHERE id=? AND approve_token IS NOT NULL`, id)
	if n, _ := res.RowsAffected(); err != nil || n != 1 {
		writeErr(w, http.StatusForbidden, "bad_token", "This link is no longer valid: it expired or was already used")
		return
	}
	_, err = s.Review.Decide(ctx, reviewID.Int64, verb, "ntfy")
	switch {
	case errors.Is(err, review.ErrDecided):
		msg, late := s.decided(ctx, reviewID.Int64)
		if late && verb == "approve" {
			// The phone does not show the answer of a button.
			if p, ok := s.Pilot.(interface{ Late(title string) }); ok {
				p.Late(title)
			}
		}
		writeErr(w, 409, "already_decided", msg)
	case err != nil:
		writeErr(w, 500, "internal", err.Error())
	default:
		writeJSON(w, 200, map[string]any{"id": id, "decision": verb})
	}
}

// decided is the answer to a decision on an item somebody or something else
// closed first; late: it was the pilot's, and its alert closed.
func (s *Server) decided(ctx context.Context, reviewID int64) (msg string, late bool) {
	var n int
	s.Store.DB.QueryRowContext(ctx, `SELECT count(*) FROM pilot_actions WHERE review_id=? AND state='skipped'`, reviewID).Scan(&n)
	if n > 0 {
		return "The alert had already closed, so nothing was done", true
	}
	return "This was already decided", false
}
