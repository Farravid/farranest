package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/review"
)

// Phase 2 routes (ARCHITECTURE.md).

func machineID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "bad_id", "")
		return 0, false
	}
	return id, true
}

// machineChanged: SQLite gives the id of a pending machine that gave up its
// place to the next one, so the id alone could approve another agent.
const machineChanged = "This is no longer the machine you were looking at: another agent took its place in the queue. Reload and check its fingerprint again"

func (s *Server) fleetErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, fleet.ErrNotFound):
		writeErr(w, 404, "not_found", "Not found")
	case errors.Is(err, fleet.ErrNotRestartable):
		writeErr(w, 403, "not_restartable", "This unit is not in the units.restartable list of that machine's agent")
	case errors.Is(err, fleet.ErrNotRunnable):
		writeErr(w, 403, "not_runnable", "This task's unit is not in the jobs.runnable list of that machine's agent")
	case errors.Is(err, fleet.ErrMachineChanged):
		writeErr(w, 409, "machine_changed", machineChanged)
	case fleet.NoAnswer(err):
		writeErr(w, 504, "no_answer", "The machine did not answer in time or its connection was lost: this may have been done")
	case errors.Is(err, fleet.ErrNotConnected):
		writeErr(w, 409, "not_connected", "The machine is not connected right now")
	case errors.Is(err, fleet.ErrLookOff):
		writeErr(w, 403, "look_off", "This machine does not let Farranest look inside it: allow.look is false in its agent.yml")
	case errors.Is(err, fleet.ErrLookOld):
		writeErr(w, 409, "look_old", "The agent on this machine is too old to do this: update it")
	case errors.Is(err, fleet.ErrEditOff):
		writeErr(w, 403, "edit_off", "This machine does not let Farranest change its apps' files: allow.edit is not true in its agent.yml")
	case errors.Is(err, fleet.ErrEditOld):
		writeErr(w, 409, "edit_old", "The agent on this machine is too old to do this: update it")
	case errors.Is(err, fleet.ErrCommandsOff):
		writeErr(w, 403, "commands_off", "This machine does not run commands: allow.commands is not true in its agent.yml")
	case errors.Is(err, fleet.ErrCommandsOld):
		writeErr(w, 409, "commands_old", "The agent on this machine is too old to do this: update it")
	case errors.Is(err, fleet.ErrMeasureOnly):
		writeErr(w, 409, "measure_only", "This machine runs Windows, where the agent only measures")
	case errors.Is(err, fleet.ErrLookArgs):
		writeErr(w, 400, "invalid_look", "Something in the request is not valid")
	case errors.Is(err, fleet.ErrLookSlow):
		writeErr(w, 504, "look_slow", "The machine did not answer in time")
	case errors.Is(err, fleet.ErrLookAnswer):
		writeErr(w, 502, "look_answer", "The machine sent an answer Farranest does not understand")
	case errors.Is(err, fleet.ErrBadAction):
		writeErr(w, 400, "bad_action", "Action not allowed")
	case err != nil && err.Error() == "unit_not_watched":
		writeErr(w, 404, "not_found", "That unit is not among those the agent watches (units.match)")
	case err != nil && (err.Error() == "invalid_power" || err.Error() == "invalid_threshold" || err.Error() == "invalid_range"):
		writeErr(w, 400, err.Error(), "")
	case err != nil && err.Error() == "invalid_name":
		writeErr(w, 400, "invalid_name", "Enter a name")
	default:
		writeErr(w, 502, "agent", err.Error())
	}
}

func (s *Server) machinesList(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, s.Fleet.Machines())
}

func (s *Server) machinesGet(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := machineID(w, r)
	if !ok {
		return
	}
	m, found := s.Fleet.Machine(id)
	if !found {
		writeErr(w, 404, "not_found", "That machine does not exist")
		return
	}
	writeJSON(w, 200, m)
}

func (s *Server) machinesPatch(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := machineID(w, r)
	if !ok {
		return
	}
	var in struct {
		Name  *string `json:"name"`
		Power *string `json:"power"`
	}
	if !decode(w, r, &in) {
		return
	}
	m, undo, err := s.Fleet.Patch(r.Context(), id, in.Name, in.Power)
	if err != nil {
		s.fleetErr(w, err)
		return
	}
	what := "Machine edited"
	if in.Power != nil {
		what = map[string]string{"always": "Marked as always on", "intermittent": "Marked as on now and then: no alert when it is off"}[*in.Power]
	}
	s.Audit.Record(r.Context(), c.actor(), "machine.update", fmt.Sprintf("machine:%d", id), m.Name+": "+what, undo)
	writeJSON(w, 200, m)
}

func (s *Server) machinesMetrics(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := machineID(w, r)
	if !ok {
		return
	}
	out, err := s.Fleet.Series(r.Context(), id, r.URL.Query().Get("range"), fleet.ParseKeys(r.URL.Query().Get("metrics")))
	if err != nil {
		s.fleetErr(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) machinesSmart(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := machineID(w, r)
	if !ok {
		return
	}
	rng := map[string]time.Duration{"": 7 * 24 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour, "1y": 365 * 24 * time.Hour}
	d, ok := rng[r.URL.Query().Get("range")]
	if !ok {
		writeErr(w, 400, "invalid_range", "")
		return
	}
	out, err := s.Fleet.Smart(r.Context(), id, d)
	if err != nil {
		s.fleetErr(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) thresholdsGet(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := machineID(w, r)
	if !ok {
		return
	}
	if _, found := s.Fleet.Machine(id); !found {
		writeErr(w, 404, "not_found", "")
		return
	}
	writeJSON(w, 200, s.Fleet.Thresholds(id))
}

func (s *Server) thresholdsPut(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := machineID(w, r)
	if !ok {
		return
	}
	var in []fleet.Threshold
	if !decode(w, r, &in) {
		return
	}
	if in == nil { // no list is not an empty one, which deletes them all
		s.fleetErr(w, errors.New("invalid_threshold"))
		return
	}
	out, undo, err := s.Fleet.PutThresholds(r.Context(), id, in)
	if undo != nil {
		m, _ := s.Fleet.Machine(id)
		s.Audit.Record(r.Context(), c.actor(), "thresholds.update", fmt.Sprintf("machine:%d", id), fmt.Sprintf("Thresholds of “%s” changed", m.Name), undo)
	}
	if err != nil {
		s.fleetErr(w, err)
		return
	}
	writeJSON(w, 200, out)
}

// decided is the answer to a decision on an item somebody or something else
// closed first: a person, the end of its alert, or a change in its resource.
func (s *Server) decided(ctx context.Context, reviewID int64) string {
	var action, result string
	if s.Store.DB.QueryRowContext(ctx, `SELECT action, coalesce(result,'') FROM pilot_actions WHERE review_id=? AND state='skipped'`, reviewID).Scan(&action, &result) != nil {
		return "This was already decided"
	}
	if action == pilotgate.CommandRun && result != "" {
		return result
	}
	if result == pilot.ErrChanged.Error() {
		return "It changed since this was prepared, so the approval expired and nothing was done"
	}
	return "The alert had already closed, so nothing was done"
}

// isCommand: the item asks for a command, by the action that points at it or by
// what approving it does.
func (s *Server) isCommand(ctx context.Context, reviewID int64) bool {
	var one int
	err := s.Store.DB.QueryRowContext(ctx, `SELECT 1 FROM pilot_actions a JOIN review_items i ON i.id=? WHERE a.action=? AND (a.review_id=i.id OR i.resource='pilot' AND i.resource_id=a.id)`,
		reviewID, pilotgate.CommandRun).Scan(&one)
	return !errors.Is(err, sql.ErrNoRows) // unknown is treated as one
}

func (s *Server) unitsList(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := machineID(w, r)
	if !ok {
		return
	}
	list, err := s.Fleet.Units(id)
	if err != nil {
		s.fleetErr(w, err)
		return
	}
	writeJSON(w, 200, list)
}

func linesParam(r *http.Request, def int) int {
	n := def
	if v, err := strconv.Atoi(r.URL.Query().Get("lines")); err == nil {
		n = min(max(v, 1), 2000)
	}
	return n
}

// logLine is a log line as the API returns it: no timestamp when the source has none.
type logLine struct {
	T      *int64 `json:"t,omitempty"`
	Stream string `json:"stream,omitempty"`
	Line   string `json:"line"`
}

const maxStreamLine = 2000

func shapeLines(in []agentproto.LogLine, q string) []logLine {
	q = strings.ToLower(q)
	out := []logLine{}
	for _, l := range in {
		if q != "" && !strings.Contains(strings.ToLower(l.Line), q) {
			continue
		}
		out = append(out, shapeLine(l))
	}
	return out
}

func shapeLine(l agentproto.LogLine) logLine {
	ll := logLine{Stream: l.Stream, Line: l.Line}
	if len(ll.Line) > maxStreamLine {
		ll.Line = ll.Line[:maxStreamLine] + "…"
	}
	if l.T > 0 {
		t := l.T
		ll.T = &t
	}
	return ll
}

func (s *Server) unitLogs(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := machineID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	lines, err := s.Fleet.UnitLogs(ctx, id, r.PathValue("unit"), linesParam(r, 200))
	if err != nil {
		s.fleetErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"unit": r.PathValue("unit"), "lines": shapeLines(lines, r.URL.Query().Get("q")), "untrusted": true})
}

func (s *Server) unitRestart(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := machineID(w, r)
	if !ok {
		return
	}
	unit := r.PathValue("unit")
	s.idempotent(w, r, c, func() (int, any) {
		ctx, cancel := context.WithTimeout(r.Context(), 100*time.Second)
		defer cancel()
		u, err := s.Fleet.UnitRestart(ctx, id, unit, c.actor())
		if err != nil {
			return errorBody(s, err)
		}
		return 200, u
	})
}

func (s *Server) machineApprove(w http.ResponseWriter, r *http.Request, c *req) {
	s.machineDecide(w, r, c, "approve")
}
func (s *Server) machineReject(w http.ResponseWriter, r *http.Request, c *req) {
	s.machineDecide(w, r, c, "reject")
}

// machineDecide resolves the machine's open approval through the review
// store, so the review list and the machine stay consistent.
func (s *Server) machineDecide(w http.ResponseWriter, r *http.Request, c *req, verb string) {
	id, ok := machineID(w, r)
	if !ok {
		return
	}
	var in struct {
		Fingerprint string `json:"fingerprint"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Fingerprint == "" {
		writeErr(w, 400, "missing_fingerprint", "The fingerprint of the machine you are deciding on is missing: reload the page")
		return
	}
	if m, ok := s.Fleet.Machine(id); ok && m.Fingerprint != in.Fingerprint {
		s.fleetErr(w, fleet.ErrMachineChanged)
		return
	}
	ctx := r.Context()
	var rid int64
	s.Store.DB.QueryRowContext(ctx, `SELECT id FROM review_items WHERE kind='approval' AND resource='machine' AND resource_id=? AND state='open'`, strconv.FormatInt(id, 10)).Scan(&rid)
	var err error
	if rid != 0 {
		_, err = s.Review.Decide(ctx, rid, verb, c.actor())
	} else if verb == "approve" {
		err = s.Fleet.Approve(ctx, id, in.Fingerprint)
	} else {
		err = s.Fleet.Reject(ctx, id, in.Fingerprint)
	}
	if err != nil {
		s.fleetErr(w, err)
		return
	}
	s.Audit.Record(ctx, c.actor(), "machine."+verb, fmt.Sprintf("machine:%d", id), map[string]string{"approve": "Machine approved", "reject": "Machine rejected"}[verb], nil)
	m, _ := s.Fleet.Machine(id)
	writeJSON(w, 200, m)
}

func (s *Server) agentsEnroll(w http.ResponseWriter, r *http.Request, c *req) {
	e, err := s.Fleet.Enroll(r.Context(), c.actor(), s.Settings.Get().General.PublicURL)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "agent.enroll", "", "Agent enrollment token created (24 h, single use)", nil)
	writeJSON(w, 201, e)
}

// --- containers ---

func (s *Server) containersList(w http.ResponseWriter, r *http.Request, c *req) {
	var mid int64
	if v := r.URL.Query().Get("machine"); v != "" {
		mid, _ = strconv.ParseInt(v, 10, 64)
	}
	writeJSON(w, 200, s.Fleet.Containers(mid))
}

func (s *Server) containersGet(w http.ResponseWriter, r *http.Request, c *req) {
	v, err := s.Fleet.Container(r.PathValue("id"))
	if err != nil {
		s.fleetErr(w, err)
		return
	}
	writeJSON(w, 200, v)
}

// containerLogs serves GET /containers/{id}/logs, where id is "<machine>:<name>"
// or a bare name on the hub's own host (the links in agent webhooks).
func (s *Server) containerLogs(w http.ResponseWriter, r *http.Request, c *req) {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var lines []agentproto.LogLine
	var err error
	if s.Fleet != nil {
		lines, err = s.Fleet.ContainerLogs(ctx, id, linesParam(r, 200))
	} else {
		var raw []string
		raw, err = s.Docker.Logs(ctx, id, linesParam(r, 200))
		for _, l := range raw {
			lines = append(lines, agentproto.LogLine{Line: l})
		}
	}
	if err != nil {
		if strings.Contains(err.Error(), ": 404") {
			err = fleet.ErrNotFound
		}
		s.fleetErr(w, err)
		return
	}
	_, name := s.Fleet.ParseContainerID(id)
	writeJSON(w, 200, map[string]any{"container": name, "lines": shapeLines(lines, r.URL.Query().Get("q")), "untrusted": true})
}

// containerLogStream is GET /containers/{id}/logs/stream?q=: SSE, one
// "message" event per line (LogLine JSON), filtered by q on the hub.
func (s *Server) containerLogStream(w http.ResponseWriter, r *http.Request, c *req) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, "no_stream", "")
		return
	}
	id := r.PathValue("id")
	if _, err := s.Fleet.Container(id); err != nil {
		s.fleetErr(w, err)
		return
	}
	q := strings.ToLower(r.URL.Query().Get("q"))
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	fmt.Fprint(w, ": farranest logs\n\n")
	fl.Flush()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	var mu sync.Mutex
	send := func(l agentproto.LogLine) {
		if q != "" && !strings.Contains(strings.ToLower(l.Line), q) {
			return
		}
		b, _ := json.Marshal(shapeLine(l))
		mu.Lock()
		defer mu.Unlock()
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
			cancel()
			return
		}
		fl.Flush()
	}
	go func() {
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				mu.Lock()
				_, err := fmt.Fprint(w, ": ping\n\n")
				if err == nil {
					fl.Flush()
				}
				mu.Unlock()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	// Only new lines: the page already loaded the recent ones with GET /logs.
	if err := s.Fleet.FollowContainer(ctx, id, 0, send); err != nil && ctx.Err() == nil {
		b, _ := json.Marshal(map[string]string{"error": err.Error()})
		mu.Lock()
		fmt.Fprintf(w, "event: error\ndata: %s\n\n", b)
		fl.Flush()
		mu.Unlock()
	}
}

func (s *Server) containerAction(w http.ResponseWriter, r *http.Request, c *req) {
	action := r.PathValue("action")
	if action != "start" && action != "stop" && action != "restart" {
		writeErr(w, 404, "not_found", "")
		return
	}
	id := r.PathValue("id")
	s.idempotent(w, r, c, func() (int, any) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
		defer cancel()
		res, err := s.Fleet.ContainerAction(ctx, id, action, c.actor())
		if err != nil {
			return errorBody(s, err)
		}
		return 200, res
	})
}

// errorBody turns a fleet error into the status and body fleetErr would write.
func errorBody(s *Server, err error) (int, any) {
	rec := &bodyRecorder{h: http.Header{}}
	s.fleetErr(rec, err)
	var body any
	json.Unmarshal(rec.buf.Bytes(), &body)
	return rec.status, body
}

type bodyRecorder struct {
	h      http.Header
	buf    bytes.Buffer
	status int
}

func (b *bodyRecorder) Header() http.Header         { return b.h }
func (b *bodyRecorder) Write(p []byte) (int, error) { return b.buf.Write(p) }
func (b *bodyRecorder) WriteHeader(code int)        { b.status = code }

// --- idempotency ---

var idemLocks sync.Map // key → *sync.Mutex

// idempotent runs fn once per Idempotency-Key: a repeat with the same key,
// caller and route gets the stored answer (header Idempotent-Replayed: true)
// for 24 h; the same key on another route or from another caller is refused.
func (s *Server) idempotent(w http.ResponseWriter, r *http.Request, c *req, fn func() (int, any)) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		st, body := fn()
		writeJSON(w, st, body)
		return
	}
	if len(key) > 200 {
		writeErr(w, 400, "bad_idempotency_key", "The Idempotency-Key is too long")
		return
	}
	lk, _ := idemLocks.LoadOrStore(key, &sync.Mutex{})
	mu := lk.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	ctx := r.Context()
	route := r.Method + " " + r.URL.Path
	var actor, stRoute, body string
	var status int
	err := s.Store.DB.QueryRowContext(ctx, `SELECT actor,route,status,body FROM idempotency WHERE key=? AND created_at>?`, key, time.Now().Add(-24*time.Hour).UnixMilli()).Scan(&actor, &stRoute, &status, &body)
	if err == nil {
		if actor != c.actor() || stRoute != route {
			writeErr(w, 422, "idempotency_conflict", "That Idempotency-Key was already used for another request")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Idempotent-Replayed", "true")
		w.WriteHeader(status)
		w.Write([]byte(body))
		return
	}
	st, out := fn()
	b, _ := json.Marshal(out)
	// A client that left still did what it asked for: its retry must find it. An
	// error may come only from its leaving, so that one can be tried again.
	if ctx.Err() == nil || st < 400 {
		s.Store.DB.ExecContext(context.WithoutCancel(ctx), `INSERT OR REPLACE INTO idempotency(key,actor,route,status,body,created_at) VALUES(?,?,?,?,?,?)`, key, c.actor(), route, st, string(b), time.Now().UnixMilli())
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(st)
	w.Write(b)
}

// --- review ---

func (s *Server) reviewList(w http.ResponseWriter, r *http.Request, c *req) {
	l10n.Keys(r, "title")
	list, err := s.Review.List(r.Context(), r.URL.Query().Get("all") == "1")
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, list)
}

func (s *Server) reviewDecide(w http.ResponseWriter, r *http.Request, c *req) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, 400, "bad_id", "")
		return
	}
	verb := r.PathValue("verb")
	// Approvals exist so that a person decides: a key (even an admin one)
	// approving its own destructive request would defeat them.
	if (verb == "approve" || verb == "reject") && c.User == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "required": "session", "message": "Only a person can approve or reject"})
		return
	}
	// Undoing "machine added" deletes the machine's tasks, versions and
	// repositories for good: only a person.
	if verb == "undo" && c.User == nil {
		if _, act, err := s.Review.Get(r.Context(), id); err == nil && act != nil && act.Kind == "machine.forget" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "required": "session", "message": "Only a person can remove a machine"})
			return
		}
	}
	ctx := context.WithValue(r.Context(), deciderKey{}, c.actor())
	if verb == "approve" && s.isCommand(ctx, id) {
		// The chat decides on its own cards, never on this.
		if !c.person() {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "required": "session", "message": "Only an administrator signed in on the web can approve a command"})
			return
		}
		// Without a body, or with another card, the pilot refuses it.
		var card struct{ SHA256, Seen string }
		json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&card)
		ctx = pilot.WithCard(ctx, card.SHA256, card.Seen)
		// It takes minutes: closing the phone doesn't cut it halfway.
		ctx = context.WithoutCancel(ctx)
	}
	it, err := s.Review.Decide(ctx, id, verb, c.actor())
	var notNow pilot.NotNow
	switch {
	case errors.As(err, &notNow):
		writeErr(w, 409, "not_now", notNow.Msg)
		return
	case errors.Is(err, sql.ErrNoRows):
		writeErr(w, 404, "not_found", "")
		return
	case errors.Is(err, review.ErrDecided):
		writeErr(w, 409, "already_decided", s.decided(r.Context(), id))
		return
	case errors.Is(err, fleet.ErrMachineChanged):
		s.fleetErr(w, err)
		return
	case errors.Is(err, review.ErrWrongKind):
		writeErr(w, 400, "wrong_kind", err.Error())
		return
	case err != nil:
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "review."+verb, fmt.Sprintf("review:%d", id), map[string]string{
		"ack": "Visto", "undo": "Removed (it will not be added again)", "approve": "Aprobado", "reject": "Rechazado"}[verb]+": "+it.Title, nil)
	writeJSON(w, 200, it)
}

// machineItem is what a review item about a machine keeps.
type machineItem struct {
	MachineID   int64  `json:"machineId"`
	Fingerprint string `json:"fingerprint"`
}

// registerReview wires what undo/approve/reject do for each kind of item.
func (s *Server) registerReview() {
	s.Review.HandleApprove("machine", func(ctx context.Context, data json.RawMessage) error {
		var d machineItem
		json.Unmarshal(data, &d)
		return s.Fleet.Approve(ctx, d.MachineID, d.Fingerprint)
	})
	s.Review.HandleReject("machine", func(ctx context.Context, data json.RawMessage) error {
		var d machineItem
		json.Unmarshal(data, &d)
		return s.Fleet.Reject(ctx, d.MachineID, d.Fingerprint)
	})
	s.Review.HandleUndo("machine.forget", func(ctx context.Context, data json.RawMessage) error {
		var d machineItem
		json.Unmarshal(data, &d)
		if d.Fingerprint != "" {
			review.Ignore(ctx, s.Store.DB, "machine", d.Fingerprint)
		}
		return s.Fleet.Forget(ctx, d.MachineID)
	})
	s.Review.HandleUndo("container.forget", s.Fleet.ForgetContainers)
	s.Review.HandleUndo("service.forget", s.forgetServices)
}

// agentScript serves the embedded install script.
func (s *Server) agentScript(w http.ResponseWriter, r *http.Request) {
	name := path.Base(r.URL.Path)
	if s.AgentScript == nil {
		writeErr(w, http.StatusNotFound, "not_found", "This Farranest does not include the install scripts")
		return
	}
	b, err := s.AgentScript(name)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "Unknown script")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

var agentBinaries = map[string]string{
	"linux-amd64":   "farranest-agent-linux-amd64",
	"linux-arm64":   "farranest-agent-linux-arm64",
	"windows-amd64": "farranest-agent-windows-amd64.exe",
}

// agentDownload serves an agent binary from FARRANEST_AGENT_DIST (the hub image
// ships them all). Only the fixed names above are served.
func (s *Server) agentDownload(w http.ResponseWriter, r *http.Request) {
	file, ok := agentBinaries[r.PathValue("platform")]
	if !ok {
		writeErr(w, http.StatusNotFound, "not_found", "Unknown platform: linux-amd64, linux-arm64 or windows-amd64")
		return
	}
	f, err := os.Open(filepath.Join(s.Cfg.AgentDist, file))
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "This Farranest has no agent binary for that platform; use --binary with one built by hand")
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "io", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+file+`"`)
	http.ServeContent(w, r, file, st.ModTime(), f)
}
