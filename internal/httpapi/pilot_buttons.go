package httpapi

import (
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
	var state string
	var created int64
	var okHash, noHash []byte
	var reviewID sql.NullInt64
	err = s.Store.DB.QueryRowContext(ctx, `SELECT state, created_at, approve_token, reject_token, review_id FROM pilot_actions WHERE id=?`, id).Scan(&state, &created, &okHash, &noHash, &reviewID)
	want := okHash
	if verb == "reject" {
		want = noHash
	}
	h := sha256.Sum256([]byte(r.URL.Query().Get("t")))
	if err != nil || state != "awaiting" || !reviewID.Valid || len(want) == 0 || subtle.ConstantTimeCompare(h[:], want) != 1 || timeNow().Sub(time.UnixMilli(created)) > pilot.ApprovalTTL {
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
		writeErr(w, 409, "already_decided", "This proposal was already decided")
	case err != nil:
		writeErr(w, 500, "internal", err.Error())
	default:
		writeJSON(w, 200, map[string]any{"id": id, "decision": verb})
	}
}
