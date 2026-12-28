package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/farravid/farranest/internal/appedit"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/review"
)

// Destructive requests made with an API key wait here for a person
// (ARCHITECTURE.md, "Destructive actions requested by a key").

const approvalTTL = 24 * time.Hour

// Approval is the API view.
type Approval struct {
	ID      int64  `json:"id"`
	Action  string `json:"action"`
	Summary string `json:"summary"`
	// Detail is what a person needs to see to decide, when a sentence is
	// not enough: the script a task would run as root, as a diff.
	Detail      string          `json:"detail,omitempty"`
	RequestedBy string          `json:"requestedBy"`
	RequestedAt time.Time       `json:"requestedAt"`
	ExpiresAt   time.Time       `json:"expiresAt"`
	Status      string          `json:"status"`
	DecidedBy   *string         `json:"decidedBy"`
	DecidedAt   *time.Time      `json:"decidedAt"`
	Result      *ApprovalResult `json:"result"`
}

type ApprovalResult struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

type approvalRow struct {
	Approval
	keyID        int64
	method, path string
	body         string
	headers      map[string]string
	reviewID     int64
	approveHash  []byte
	rejectHash   []byte
}

// Only these request headers travel with a stored request.
var approvalHeaders = []string{"Idempotency-Key", "X-Farranest-Incident"}

func newToken() (plain string, hash []byte) {
	b := make([]byte, 32)
	rand.Read(b)
	plain = base64.RawURLEncoding.EncodeToString(b)
	h := sha256.Sum256([]byte(plain))
	return plain, h[:]
}

// requestApproval stores the request instead of running it and answers 202.
func (s *Server) requestApproval(w http.ResponseWriter, r *http.Request, c *req, rt Route) {
	ctx := r.Context()
	body := readBody(r)
	hdr := map[string]string{}
	for _, k := range approvalHeaders {
		if v := r.Header.Get(k); v != "" {
			hdr[k] = v
		}
	}
	hb, _ := json.Marshal(hdr)
	now := timeNow()
	summary := s.describe(ctx, rt, r, body)
	detail := s.approvalDetail(ctx, rt, r, body)
	if m := s.touched(r, body); m != nil {
		detail = strings.TrimSpace(m.Note() + "\n" + detail)
	}
	okTok, okHash := newToken()
	noTok, noHash := newToken()
	res, err := s.Store.DB.ExecContext(ctx, `INSERT INTO approvals(key_id,key_name,method,path,body,headers,summary,detail,requested_at,expires_at,approve_token,reject_token) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		c.Key.ID, c.Key.Name, r.Method, r.URL.RequestURI(), string(body), string(hb), summary, detail, now.UnixMilli(), now.Add(approvalTTL).UnixMilli(), okHash, noHash)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	id, _ := res.LastInsertId()
	if s.Review != nil {
		rid := s.Review.NeedsApproval(ctx, "action", id, fmt.Sprintf("Allow %s to do this?", c.actor()), summary,
			review.NewAction("approval", map[string]int64{"approvalId": id}))
		s.Store.DB.ExecContext(ctx, `UPDATE approvals SET review_id=? WHERE id=?`, rid, id)
	}
	s.Audit.Record(ctx, c.actor(), "approval.request", fmt.Sprintf("approval:%d", id), fmt.Sprintf("Approval requested: %s", summary), nil)
	a, _ := s.approval(ctx, id)
	s.notifyApproval(a.Approval, okTok, noTok)
	s.Hub.Publish("approval", map[string]any{"id": id, "status": "pending"})
	writeJSON(w, http.StatusAccepted, map[string]any{"approval": map[string]any{"id": id, "status": "pending", "expiresAt": a.ExpiresAt, "summary": summary}})
}

// describe says in a sentence what the stored request would do.
func (s *Server) describe(ctx context.Context, rt Route, r *http.Request, body []byte) string {
	who := ""
	id, _ := pathID(r)
	switch rt.OperationID {
	case "servicesDelete":
		var name string
		s.Store.DB.QueryRowContext(ctx, `SELECT name FROM services WHERE id=?`, id).Scan(&name)
		who = fmt.Sprintf("remove the service “%s” from Overview", name)
	case "monitorsDelete":
		if v, ok := s.Engine.View(id); ok {
			who = fmt.Sprintf("delete the monitor “%s” and its history", v.Name)
			if deps := s.Engine.Dependents(id); len(deps) > 0 {
				who = fmt.Sprintf("delete the monitor “%s” and its history (these stop depending on it: %s)", v.Name, strings.Join(deps, ", "))
			}
		}
	case "devicesDelete":
		if s.Network != nil {
			if d, ok := s.Network.Device(ctx, r.PathValue("mac")); ok {
				name := firstNonEmptyStr(d.Name, d.Hostname, d.MAC)
				who = fmt.Sprintf("forget the device “%s” and its IP history", name)
			}
		}
	case "containerFileEdit":
		var in appedit.Input
		json.Unmarshal(body, &in)
		_, name := s.Fleet.ParseContainerID(r.PathValue("id"))
		who = fmt.Sprintf("change %s of “%s”", in.Path, name)
	case "updatesApply":
		var in struct {
			Tag string `json:"tag"`
		}
		json.Unmarshal(body, &in)
		if s.Updates != nil {
			if it, _, err := s.Updates.Item(ctx, r.PathValue("containerId")); err == nil {
				to := in.Tag
				if to == "" && it.Available != nil {
					to = it.Available.Tag
				}
				switch {
				case it.Available == nil || it.Available.Tag != to:
					who = fmt.Sprintf("update “%s” from %s to %s", it.Name, it.CurrentTag, to)
				case it.Assessment != nil && it.Assessment.Risk == "low":
					who = fmt.Sprintf("update “%s” from %s to %s (%s, low risk)", it.Name, it.CurrentTag, to, it.Available.Change)
				case it.Assessment != nil && it.Assessment.Risk == "medium":
					who = fmt.Sprintf("update “%s” from %s to %s (%s, medium risk)", it.Name, it.CurrentTag, to, it.Available.Change)
				case it.Assessment != nil && it.Assessment.Risk == "high":
					who = fmt.Sprintf("update “%s” from %s to %s (%s, high risk)", it.Name, it.CurrentTag, to, it.Available.Change)
				default:
					who = fmt.Sprintf("update “%s” from %s to %s (%s)", it.Name, it.CurrentTag, to, it.Available.Change)
				}
				if db := it.DatabaseFor(to); db != nil {
					who += ". " + db.Why + " " + db.Text
				}
			}
		}
	case "updateRunsRevert":
		if s.Updates != nil {
			if run, err := s.Updates.Run(ctx, id); err == nil {
				if it, _, err := s.Updates.Item(ctx, run.ContainerID); err == nil {
					who = fmt.Sprintf("revert “%s” from %s to %s", it.Name, it.CurrentTag, run.From.Tag)
				}
			}
		}
	case "tasksCreate", "tasksScript", "tasksDelete", "tasksRestore":
		who = s.describeTask(ctx, rt.OperationID, id, r, body)
	case "agentsUpdate", "agentsRestore":
		who = s.describeAgent(ctx, rt.OperationID, r, body)
	case "updateFixPR":
		if s.Updates != nil {
			if f, err := s.Updates.GetFix(ctx, id); err == nil {
				who = fmt.Sprintf("apply the fix the AI proposes for “%s”", f.ContainerID)
			}
		}
	case "dockerPrune":
		var in struct {
			What string `json:"what"`
		}
		json.Unmarshal(body, &in)
		switch in.What {
		case "images":
			who = fmt.Sprintf("prune unused Docker images")
		case "builder":
			who = fmt.Sprintf("clear the Docker build cache")
		}
	}
	if who == "" {
		who = strings.ToLower(rt.Summary[:1]) + rt.Summary[1:]
	}
	return fmt.Sprintf("%s (request: %s %s)", who, r.Method, r.URL.Path)
}

func (s *Server) notifyApproval(a Approval, okTok, noTok string) {
	if s.Notify == nil {
		return
	}
	base := strings.TrimRight(s.Settings.Get().General.PublicURL, "/")
	n := notify.Notification{
		Kind: "approval", Title: "Farranest: approval pending",
		Message:  fmt.Sprintf("%s wants to %s. Expires in 24 h.", a.RequestedBy, a.Summary),
		Severity: notify.SeverityWarning, Tags: []string{"warning", "key"},
	}
	if base != "" {
		u := fmt.Sprintf("%s/api/v1/approvals/%d", base, a.ID)
		n.Click = base + "/#/settings/approvals"
		n.Actions = []notify.Action{
			{Action: "http", Label: "Approve", URL: u + "/approve?t=" + okTok, Method: "POST", Clear: true},
			{Action: "http", Label: "Reject", URL: u + "/reject?t=" + noTok, Method: "POST", Clear: true},
			{Action: "view", Label: "See it in Farranest", URL: n.Click},
		}
		// A detail (a script, an AI fix as a diff) has to be read before
		// deciding, and a notice can't show it: only the link to the web.
		if a.Detail != "" {
			n.Actions = n.Actions[2:]
		}
	}
	// The webhook goes to the agent that asked: it must not carry the tokens.
	b, _ := json.Marshal(map[string]any{
		"version": 1, "event": "approval.requested", "approvalId": a.ID, "action": a.Action, "summary": a.Summary,
		"requestedBy": a.RequestedBy, "expiresAt": a.ExpiresAt,
		"links": map[string]string{"approval": fmt.Sprintf("%s/api/v1/approvals/%d", base, a.ID)},
	})
	n.Webhook = &notify.WebhookEvent{ID: fmt.Sprintf("approval-%d-requested", a.ID), Body: b}
	s.Notify.Send(n)
}

const approvalCols = `id,key_id,key_name,method,path,body,headers,summary,detail,requested_at,expires_at,status,decided_by,decided_at,result_status,result_body,coalesce(review_id,0),approve_token,reject_token`

func scanApproval(row interface{ Scan(...any) error }) (*approvalRow, error) {
	a := &approvalRow{}
	var req, exp int64
	var hdr string
	var decidedBy, resultBody sql.NullString
	var decidedAt, resultStatus sql.NullInt64
	if err := row.Scan(&a.ID, &a.keyID, &a.RequestedBy, &a.method, &a.path, &a.body, &hdr, &a.Summary, &a.Detail, &req, &exp, &a.Status, &decidedBy, &decidedAt, &resultStatus, &resultBody, &a.reviewID, &a.approveHash, &a.rejectHash); err != nil {
		return nil, err
	}
	a.RequestedBy = "key:" + a.RequestedBy
	a.Action = a.method + " " + a.path
	a.RequestedAt, a.ExpiresAt = time.UnixMilli(req), time.UnixMilli(exp)
	json.Unmarshal([]byte(hdr), &a.headers)
	if decidedBy.Valid {
		a.DecidedBy = &decidedBy.String
	}
	if decidedAt.Valid {
		t := time.UnixMilli(decidedAt.Int64)
		a.DecidedAt = &t
	}
	if resultStatus.Valid {
		body := json.RawMessage(resultBody.String)
		if !json.Valid(body) {
			body, _ = json.Marshal(resultBody.String)
		}
		a.Result = &ApprovalResult{Status: int(resultStatus.Int64), Body: body}
	}
	return a, nil
}

func (s *Server) approval(ctx context.Context, id int64) (*approvalRow, error) {
	s.expireApprovals(ctx)
	return scanApproval(s.Store.DB.QueryRowContext(ctx, `SELECT `+approvalCols+` FROM approvals WHERE id=?`, id))
}

// expireApprovals closes pending approvals past their 24 h.
func (s *Server) expireApprovals(ctx context.Context) {
	now := timeNow().UnixMilli()
	rows, err := s.Store.DB.QueryContext(ctx, `SELECT id,coalesce(review_id,0) FROM approvals WHERE status='pending' AND expires_at<=?`, now)
	if err != nil {
		return
	}
	type exp struct{ id, review int64 }
	var list []exp
	for rows.Next() {
		var e exp
		rows.Scan(&e.id, &e.review)
		list = append(list, e)
	}
	rows.Close()
	for _, e := range list {
		s.closeApproval(ctx, e.id, e.review, "expired")
	}
	s.closeAppliedTaskApprovals(ctx)
}

func (s *Server) closeApproval(ctx context.Context, id, review int64, by string) {
	s.Store.DB.ExecContext(ctx, `UPDATE approvals SET status='expired', decided_at=?, decided_by=?, approve_token=NULL, reject_token=NULL WHERE id=? AND status='pending'`, timeNow().UnixMilli(), by, id)
	s.closeApprovalReview(ctx, review, "rejected", by)
	s.Hub.Publish("approval", map[string]any{"id": id, "status": "expired"})
}

// closeAppliedTaskApprovals closes a pending change to a task that the task
// already has (sent again and applied directly, or by a person): approving it
// would only save the same version again. Also one for a task that is gone.
func (s *Server) closeAppliedTaskApprovals(ctx context.Context) {
	rows, err := s.Store.DB.QueryContext(ctx, `SELECT id,coalesce(review_id,0),path,body FROM approvals WHERE status='pending' AND method='PUT' AND path LIKE '/api/v1/tasks/%/script'`)
	if err != nil {
		return
	}
	type pend struct {
		id, review int64
		path, body string
	}
	var list []pend
	for rows.Next() {
		var p pend
		rows.Scan(&p.id, &p.review, &p.path, &p.body)
		list = append(list, p)
	}
	rows.Close()
	for _, p := range list {
		id, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(p.path, "/api/v1/tasks/"), "/script"), 10, 64)
		if err != nil {
			continue
		}
		var n int
		if s.Store.DB.QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE id=?`, id).Scan(&n) != nil {
			continue
		}
		want, now := s.requestedTask(ctx, "tasksScript", id, nil, []byte(p.body))
		switch {
		case n == 0:
			s.closeApproval(ctx, p.id, p.review, "The task no longer exists")
		case want != nil && now != nil && want.Script == now.Script:
			s.closeApproval(ctx, p.id, p.review, "Already applied")
		}
	}
}

func (s *Server) closeApprovalReview(ctx context.Context, reviewID int64, state, by string) {
	if reviewID == 0 {
		return
	}
	res, err := s.Store.DB.ExecContext(ctx, `UPDATE review_items SET state=?, decided_at=?, decided_by=? WHERE id=? AND state='open' AND NOT `+review.Claimed, state, timeNow().UnixMilli(), by, reviewID)
	if err != nil {
		s.Log.Error("closing the review item of an approval", "review", reviewID, "err", err)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.Hub.Publish("review", map[string]any{"id": reviewID, "state": state})
	}
}

func (s *Server) approvalsList(w http.ResponseWriter, r *http.Request, c *req) {
	ctx := r.Context()
	s.expireApprovals(ctx)
	q := `SELECT ` + approvalCols + ` FROM approvals`
	args := []any{}
	if st := r.URL.Query().Get("status"); st != "" {
		q += ` WHERE status=?`
		args = append(args, st)
	}
	q += ` ORDER BY id DESC LIMIT 200`
	rows, err := s.Store.DB.QueryContext(ctx, q, args...)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	defer rows.Close()
	var list []*approvalRow
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			writeErr(w, 500, "internal", err.Error())
			return
		}
		list = append(list, a)
	}
	rows.Close()
	out := []Approval{}
	for _, a := range list {
		out = append(out, s.approvalFor(ctx, c, a))
	}
	writeJSON(w, 200, out)
}

func (s *Server) approvalsGet(w http.ResponseWriter, r *http.Request, c *req) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, 400, "bad_id", "")
		return
	}
	a, err := s.approval(r.Context(), id)
	if err != nil {
		writeErr(w, 404, "not_found", "That approval does not exist")
		return
	}
	writeJSON(w, 200, s.approvalFor(r.Context(), c, a))
}

// approvalDecide is public at the router: it accepts either the ntfy button's
// one-time token (?t=) or a person's session with "admin" (and CSRF).
func (s *Server) approvalDecide(w http.ResponseWriter, r *http.Request) {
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
	by := ""
	if tok := r.URL.Query().Get("t"); tok != "" {
		a, err := s.approval(ctx, id)
		h := sha256.Sum256([]byte(tok))
		var want []byte
		if err == nil {
			want = a.approveHash
			if verb == "reject" {
				want = a.rejectHash
			}
		}
		if err != nil || a.Status != "pending" || len(want) == 0 || subtle.ConstantTimeCompare(h[:], want) != 1 {
			writeErr(w, http.StatusForbidden, "bad_token", "This link is no longer valid: it expired or was already used")
			return
		}
		by = "ntfy"
	} else {
		c := s.identify(r)
		switch {
		case c.User == nil:
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "required": "session", "message": "Only a person can approve or reject, from the web or from the ntfy notice"})
			return
		case c.CSRF == "" || r.Header.Get("X-Farranest-CSRF") != c.CSRF:
			writeErr(w, http.StatusForbidden, "csrf", "The request has no valid CSRF token; reload the page")
			return
		case !c.User.Has("admin"):
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "required": "admin", "message": "The \"admin\" permission is needed to do this"})
			return
		}
		by = c.actor()
	}
	a, err := s.decideApproval(ctx, id, verb, by)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeErr(w, 404, "not_found", "That approval does not exist")
	case errors.Is(err, errDecided):
		writeErr(w, 409, "already_decided", "This approval was already decided")
	case err != nil:
		writeErr(w, 500, "internal", err.Error())
	default:
		writeJSON(w, 200, a)
	}
}

var errDecided = errors.New("already decided")

// decideApproval approves (running the stored request as the key that asked)
// or rejects. Only one decision wins; the tokens die with it.
func (s *Server) decideApproval(ctx context.Context, id int64, verb, by string) (Approval, error) {
	a, err := s.approval(ctx, id)
	if err != nil {
		return Approval{}, err
	}
	state := map[string]string{"approve": "approved", "reject": "rejected"}[verb]
	now := timeNow()
	res, err := s.Store.DB.ExecContext(ctx, `UPDATE approvals SET status=?, decided_by=?, decided_at=?, approve_token=NULL, reject_token=NULL WHERE id=? AND status='pending'`, state, by, now.UnixMilli(), id)
	if err != nil {
		return Approval{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Approval{}, errDecided
	}
	s.closeApprovalReview(ctx, a.reviewID, state, by)
	if verb == "reject" {
		s.Audit.Record(ctx, by, "approval.reject", fmt.Sprintf("approval:%d", id), fmt.Sprintf("Rejected: %s (requested by %s)", a.Summary, a.RequestedBy), nil)
	} else {
		// Run it and save how it went even if the person leaves meanwhile,
		// since it can't be decided again.
		ctx = context.WithoutCancel(ctx)
		status, body := s.runApproved(ctx, a, by)
		final := "approved"
		if status >= 400 || status == 0 {
			final = "failed"
		}
		s.Store.DB.ExecContext(ctx, `UPDATE approvals SET status=?, result_status=?, result_body=? WHERE id=?`, final, status, string(body), id)
		s.Audit.Record(ctx, by, "approval.approve", fmt.Sprintf("approval:%d", id), fmt.Sprintf("Approved: %s (requested by %s)", a.Summary, a.RequestedBy), nil)
	}
	s.Hub.Publish("approval", map[string]any{"id": id})
	out, err := s.approval(ctx, id)
	if err != nil {
		return Approval{}, err
	}
	return out.Approval, nil
}

// RecoverApprovals fails the approvals left without a result: nobody knows
// whether their action finished, and it is not run again. Call it before
// serving.
func (s *Server) RecoverApprovals(ctx context.Context) {
	if _, err := s.Store.DB.ExecContext(ctx, `UPDATE approvals SET status='failed', result_status=0, result_body=? WHERE status='approved' AND result_status IS NULL`,
		string(errBody("The result was never saved, for example because the hub restarted, so it is unknown whether the action finished"))); err != nil {
		s.Log.Error("recover approvals", "err", err)
	}
}

// runApproved executes the stored request as the key that asked, once. The
// key must still exist, not be expired and still hold "destructive".
func (s *Server) runApproved(ctx context.Context, a *approvalRow, by string) (int, json.RawMessage) {
	k, err := s.Auth.KeyByID(ctx, a.keyID)
	switch {
	case err != nil:
		return 0, errBody("The key that requested it no longer exists")
	case k.ExpiresAt != nil && k.ExpiresAt.Before(timeNow()):
		return 0, errBody("The key that requested it has expired")
	case s.routeDestructive(a.method, a.path) && !k.Has("destructive"):
		return 0, errBody("The key that requested it no longer has the \"destructive\" permission")
	}
	// Other approvals (an update a key asked for that needs a person) re-run
	// through the guard, which checks the route's own scopes again.
	rq := &req{Key: k, IP: "internal", approved: true, approvedBy: by}
	var body any
	if a.body != "" {
		body = json.RawMessage(a.body)
	}
	status, out, err := s.do(ctx, rq, a.method, a.path, body, a.headers)
	if err != nil {
		return 0, errBody(err.Error())
	}
	return status, out
}

// routeDestructive: the stored request's route asks for the "destructive"
// scope (not found counts as destructive, the stricter reading). Routes that
// wait for a person without that scope (a Farranest task's script: root on its
// machine, asked for with "admin") re-run through the guard, which checks
// their own scopes.
func (s *Server) routeDestructive(method, path string) bool {
	if s.mux == nil {
		return true
	}
	r, err := http.NewRequest(method, path, nil)
	if err != nil {
		return true
	}
	_, pattern := s.mux.Handler(r)
	for _, rt := range s.mounted {
		if rt.pattern() == pattern {
			return rt.Destructive && slices.Contains(rt.Scopes, "destructive")
		}
	}
	return true
}

func errBody(msg string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"error": "failed", "message": msg})
	return b
}

// registerApprovalReview lets the review panel's approve/reject decide.
func (s *Server) registerApprovalReview() {
	decide := func(verb string) review.Handler {
		return func(ctx context.Context, data json.RawMessage) error {
			var d struct {
				ApprovalID int64 `json:"approvalId"`
			}
			json.Unmarshal(data, &d)
			by, _ := ctx.Value(deciderKey{}).(string)
			if by == "" {
				by = "web"
			}
			_, err := s.decideApproval(ctx, d.ApprovalID, verb, by)
			if errors.Is(err, errDecided) {
				// Decided elsewhere (ntfy): the item closes with that decision.
				var status, who string
				s.Store.DB.QueryRowContext(ctx, `SELECT status, coalesce(decided_by,'') FROM approvals WHERE id=?`, d.ApprovalID).Scan(&status, &who)
				if status == "approved" || status == "failed" {
					return review.AlreadyDecided{State: "approved", By: who}
				}
				return review.AlreadyDecided{State: "rejected", By: who}
			}
			return err
		}
	}
	s.Review.HandleApprove("approval", decide("approve"))
	s.Review.HandleReject("approval", decide("reject"))
}

// deciderKey carries who decides through review.Decide's handlers.
type deciderKey struct{}

func firstNonEmptyStr(v ...string) string {
	for _, x := range v {
		if x != "" {
			return x
		}
	}
	return ""
}
