package httpapi

import (
	"context"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/appedit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/pilotgate"
)

// editor is a machine whose agent changes files.
type editor struct {
	*fleet.Fleet
	free     bool
	approved []bool
}

type noTurns struct{}

func (noTurns) Turn(context.Context, string) (string, error) { return "x", nil }
func (noTurns) Hold(string) (func(), bool)                   { return func() {}, true }

func (e *editor) EditPreview(_ context.Context, _ string, q agentproto.EditArgs) (agentproto.EditPreview, error) {
	p := agentproto.EditPreview{Path: q.Path, Kind: "compose", Version: "v", State: "s1", Free: e.free, Diff: []agentproto.DiffLine{{Op: "+", Text: q.New}}}
	if !e.free {
		p.Why = []string{"it changes services.web.ports"}
	}
	if q.Version == "old" {
		return p, &fleet.LookError{Msg: "the file has changed since it was read: read it again"}
	}
	return p, nil
}

// EditApply writes nothing: what these tests look at is who gets this far.
func (e *editor) EditApply(_ context.Context, _ string, q agentproto.EditArgs) (agentproto.EditPreview, error) {
	e.approved = append(e.approved, q.Approved)
	return agentproto.EditPreview{}, &fleet.LookError{Msg: "stop here"}
}

func TestEditRoute(t *testing.T) {
	c, _, local := newFleetServer(t)
	e := &editor{Fleet: c.srv.Fleet}
	c.srv.Edits = &appedit.Manager{DB: c.srv.Store.DB, Fleet: e, Turns: noTurns{}, Audit: c.srv.Audit, Log: c.srv.Log, Times: appedit.DefaultTimes}
	if err := c.srv.Edits.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.setup()
	looker := c.newKey("looker", []string{"read", "logs"}, false)
	admin := c.newKey("admin", []string{"read", "logs", "admin"}, false)
	web := "/api/v1/containers/" + strconv.FormatInt(local, 10) + "%3Aweb/files/"
	in := map[string]any{"path": "/srv/web/compose.yaml", "old": "a", "new": "80:80", "version": "v"}

	// Docker Compose reads the text to tell what it does, so looking takes the
	// permission to change it.
	if st, out := c.bearer(looker, "POST", web+"preview", in); st != 403 {
		t.Errorf("preview with a key that only reads: %d %v", st, out)
	}
	if st, out := c.bearer(admin, "POST", web+"preview", in); st != 200 || out["free"] != false {
		t.Errorf("preview: %d %v", st, out)
	}
	if st, out := c.bearer(looker, "POST", web+"content", in); st != 403 {
		t.Errorf("a key that only reads: %d %v", st, out)
	}
	if st, out := c.bearer(admin, "POST", web+"content", map[string]any{"path": "/x", "old": "a", "new": "b"}); st != 400 {
		t.Errorf("without version: %d %v", st, out)
	}
	if st, out := c.bearer(admin, "POST", web+"content", map[string]any{"path": "/x", "old": "a", "new": "b", "version": "old"}); st != 409 || out["error"] != "refused" {
		t.Errorf("changed meanwhile: %d %v", st, out)
	}
	// A key's dangerous change waits for a person, who sees the diff.
	if st, out := c.bearer(admin, "POST", web+"content", in); st != 202 {
		t.Errorf("a key: %d %v", st, out)
	}
	var detail, body string
	c.srv.Store.DB.QueryRow(`SELECT detail, body FROM approvals`).Scan(&detail, &body)
	if !strings.Contains(body, `"state":"s1"`) {
		t.Errorf("the approval is not tied to what was seen: %s", body)
	}
	if len(e.approved) != 0 {
		t.Fatalf("written without a person: %v", e.approved)
	}
	if !strings.Contains(detail, "80:80") {
		t.Errorf("the person does not see the change: %q", detail)
	}

	do := func(who caller.Caller, h map[string]string) (int, string) {
		st, b, err := c.srv.Do(context.Background(), who, "POST", web+"content", in, h)
		if err != nil {
			t.Fatal(err)
		}
		return st, string(b)
	}
	sam := caller.Caller{Kind: "user", Name: "sam", Actor: "sam", UserID: 1, Via: "chat", Scopes: []string{"read", "logs", "admin"}, Unasked: true}
	if st, b := do(sam, nil); st != 409 || !strings.Contains(b, "approval_required") {
		t.Errorf("the assistant without asking: %d %s", st, b)
	}
	// The header alone is worth nothing: the journal has to say that action was approved.
	pilot := caller.System("read", "logs", "admin")
	db := c.srv.Store.DB
	for id, r := range map[int][3]string{
		1: {pilotgate.ConfigEdit, "ask", "awaiting"}, 2: {pilotgate.ConfigEdit, "auto", "applying"}, 3: {pilotgate.RunbooksOnAlert, "ask", "applying"},
	} {
		if _, err := db.Exec(`INSERT INTO pilot_actions(id,action,target,title,params,mode,state,created_at) VALUES(?,?,'incident:1','x','{}',?,?,0)`, id, r[0], r[1], r[2]); err != nil {
			t.Fatal(err)
		}
		if st, b := do(pilot, map[string]string{"X-Farranest-Pilot-Action": strconv.Itoa(id)}); st == 200 || len(e.approved) != 0 {
			t.Errorf("%v: %d %s", r, st, b)
		}
	}
	db.Exec(`UPDATE pilot_actions SET state='applying' WHERE id=1`)
	// Without the state of what the person saw, nothing says it is still that.
	if st, b := do(pilot, map[string]string{"X-Farranest-Pilot-Action": "1"}); st != 409 || !strings.Contains(b, "approval_required") || len(e.approved) != 0 {
		t.Errorf("approved, but not this: %d %s", st, b)
	}
	in["state"] = "s1"
	do(pilot, map[string]string{"X-Farranest-Pilot-Action": "1"})
	sam.Unasked = false
	do(sam, nil)
	if len(e.approved) != 2 || !e.approved[0] || !e.approved[1] {
		t.Errorf("approved by a person: %v", e.approved)
	}
	e.free, sam.Unasked = true, true
	do(sam, nil)
	if len(e.approved) != 3 || e.approved[2] {
		t.Errorf("harmless, without asking: %v", e.approved)
	}
}

func TestEditErrors(t *testing.T) {
	c, _, _ := newFleetServer(t)
	for err, want := range map[error]int{fleet.ErrEditOff: 403, fleet.ErrEditOld: 409, appedit.ErrOwn: 403, appedit.ErrBusy: 409, fleet.ErrNotFound: 404} {
		w := httptest.NewRecorder()
		if c.srv.editErr(w, err); w.Code != want {
			t.Errorf("%v: %d", err, w.Code)
		}
	}
}
