package runbooks

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/l10n"
)

// Handler is an API handler that already knows who is calling.
type Handler func(w http.ResponseWriter, r *http.Request, c caller.Caller)

// Route is metadata the API registry turns into a mux entry and an OpenAPI
// operation. Request and Response name schemas (the parent's registry owns
// the component definitions: Runbook, RunbookRun, RunbookRunRequest).
type Route struct {
	Method, Path      string
	Scopes            []string
	Summary           string
	OperationID       string
	Request, Response string
	Handler           Handler
}

// Routes are the runbook endpoints. The literal segment "runs" takes
// precedence over {id} in the Go 1.22 mux.
func (rn *Runner) Routes() []Route {
	return []Route{
		{"GET", "/api/v1/runbooks", []string{"read"}, "List the runbooks: 'restart' (any container and the ones that use its network)", "listRunbooks", "", "Runbook[]", rn.ServeList},
		{"GET", "/api/v1/runbooks/runs", []string{"read"}, "Runbook runs, newest first", "listRunbookRuns", "", "RunbookRun[]", rn.ServeRuns},
		{"GET", "/api/v1/runbooks/runs/{id}", []string{"read"}, "One run with the result of each step", "getRunbookRun", "", "RunbookRun", rn.ServeRun},
		// read: a dry run only needs read; a real run checks the runbook's own permissions.
		{"POST", "/api/v1/runbooks/{id}/run", []string{"read"}, "Run a runbook (or simulate it with dryRun)", "runRunbook", "RunbookRunRequest", "RunbookRun", rn.ServeRunNow},
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": code, "message": msg})
}

func (rn *Runner) ServeList(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	l10n.Keys(r, "name", "description")
	writeJSON(w, 200, rn.Views(r.Context()))
}

func (rn *Runner) ServeRuns(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	runs, err := rn.RunsBefore(r.Context(), r.URL.Query().Get("runbook"), limit, before)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, runs)
}

func (rn *Runner) ServeRun(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, 400, "bad_id", "")
		return
	}
	run, err := rn.GetRun(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeErr(w, 404, "not_found", "There is no run with that id")
		return
	}
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, run)
}

// RunRequest is the body of POST /runbooks/{id}/run.
type RunRequest struct {
	DryRun     bool   `json:"dryRun"`
	IncidentID int64  `json:"incidentId"`
	Target     string `json:"target"`
}

func (rn *Runner) ServeRunNow(w http.ResponseWriter, r *http.Request, c caller.Caller) {
	var req RunRequest
	if r.ContentLength != 0 {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, 400, "bad_request", "Invalid body: {dryRun?, incidentId?, target?}")
			return
		}
	}
	if req.IncidentID == 0 {
		req.IncidentID, _ = strconv.ParseInt(r.Header.Get("X-Farranest-Incident"), 10, 64)
	}
	run, err := rn.Launch(r.Context(), c, r.PathValue("id"), Options{DryRun: req.DryRun, IncidentID: req.IncidentID, Target: strings.TrimSpace(req.Target), IdempotencyKey: strings.TrimSpace(r.Header.Get("Idempotency-Key"))})
	var fe *ForbiddenError
	var te *TargetError
	switch {
	case errors.Is(err, ErrNotFound):
		writeErr(w, 404, "not_found", "There is no runbook with that id")
	case errors.As(err, &te):
		writeErr(w, 400, "bad_target", te.Error())
	case errors.As(err, &fe):
		writeJSON(w, 403, map[string]string{"error": "forbidden", "required": strings.Join(fe.Required, ","), "message": fe.Error()})
	case errors.Is(err, ErrReadOnly):
		writeErr(w, 403, "read_only", err.Error())
	case err != nil:
		writeErr(w, 500, "internal", err.Error())
	default:
		writeJSON(w, 200, run)
	}
}
