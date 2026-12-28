package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/farravid/farranest/internal/housereview"
	"github.com/farravid/farranest/internal/l10n"
)

// The house review (internal/housereview).

func (s *Server) houseReviewRoutes() []Route {
	return []Route{
		r("GET", "/house-review", "Automation", "houseReviewGet", "What the house review found and is still there, what went away in the last week, how the last review went, with what it could not look at, and when the next one is. Without the logs permission, what was found in a log comes without proof, why and todo, and with needsScope", "read").with(s.houseReviewGet).io("", "Object"),
		r("POST", "/house-review/run", "Automation", "houseReviewRun", "Reviews the whole house now, in the background", "admin").with(s.houseReviewRun).io("", "Object"),
		r("POST", "/house-review/findings/{id}/known", "Automation", "houseReviewKnow", "Marks a finding as known: it is not told again while it lasts", "admin").with(s.houseReviewKnow).io("", "Object"),
		r("DELETE", "/house-review/findings/{id}/known", "Automation", "houseReviewUnknow", "A known finding counts again", "admin").with(s.houseReviewKnow).io("", "Object"),
	}
}

func (s *Server) houseReviewGet(w http.ResponseWriter, r *http.Request, c *req) {
	ctx := r.Context()
	// Read before the findings: a review that ends in between would give the
	// findings without its judgement as final, and the page stops asking.
	running := s.HouseReview.Running()
	open, err := s.HouseReview.Store.Open(ctx)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	ended, err := s.HouseReview.Store.Ended(ctx, s.clock().Add(-7*24*time.Hour))
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	for _, list := range [][]housereview.Finding{open, ended} {
		for i := range list {
			list[i] = forScope(c, list[i])
		}
	}
	l10n.Keys(r, "title", "detail", "action", "last.error", "last.unread.why")
	writeJSON(w, 200, map[string]any{"ai": s.HouseReview.On(), "running": running, "next": s.HouseReview.Next(ctx), "last": s.HouseReview.Last(ctx),
		"findings": open, "ended": ended})
}

// forScope leaves out what quotes a log for whoever may not read logs.
func forScope(c *req, f housereview.Finding) housereview.Finding {
	if f.FromLog() && !c.has("logs") {
		f.Proof, f.Why, f.Todo, f.NeedsScope = "", "", "", "logs"
	}
	return f
}

func (s *Server) houseReviewRun(w http.ResponseWriter, r *http.Request, c *req) {
	switch err := s.HouseReview.ReviewNow(); {
	case errors.Is(err, housereview.ErrNoModel):
		writeErr(w, 409, "no_ai", err.Error())
		return
	case err != nil:
		writeErr(w, 409, "conflict", err.Error())
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "house-review.run", "house-review", "Reviews the house now", nil)
	writeJSON(w, 202, map[string]any{"started": true})
}

func (s *Server) houseReviewKnow(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "bad_request", "Invalid id")
		return
	}
	on := r.Method == http.MethodPost
	f, err := s.HouseReview.Store.Know(r.Context(), id, c.actor(), on, s.clock())
	if errors.Is(err, housereview.ErrNotFound) {
		writeErr(w, 404, "not_found", err.Error())
		return
	}
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	what := "Marks as known: %s"
	if !on {
		what = "No longer known: %s"
	}
	s.Audit.Record(r.Context(), c.actor(), "house-review.known", fmt.Sprintf("finding:%d", id), fmt.Sprintf(what, f.Title), nil)
	l10n.Keys(r, "title", "detail", "action")
	writeJSON(w, 200, forScope(c, f))
}
