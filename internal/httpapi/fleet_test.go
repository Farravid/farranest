package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/secrets"
)

// fakeHost is the hub's own Docker with one container.
type fakeHost struct {
	mu      sync.Mutex
	actions []string
	state   string
	looked  agentproto.LookLogsArgs
	fail    error
}

func (h *fakeHost) Snapshot(context.Context) ([]agentproto.Container, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return []agentproto.Container{{Name: "web", Image: "nginx", State: h.state}}, nil
}
func (h *fakeHost) Action(_ context.Context, id, action string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.actions = append(h.actions, action+":"+id)
	if h.fail != nil {
		return h.fail
	}
	h.state = map[string]string{"stop": "exited", "start": "running", "restart": "running"}[action]
	return nil
}
func (h *fakeHost) Logs(context.Context, string, int) ([]agentproto.LogLine, error) {
	return []agentproto.LogLine{{T: 1, Line: "hello"}, {T: 2, Line: "error: something"}}, nil
}
func (h *fakeHost) Follow(ctx context.Context, _ string, _ int, _ int64, fn func(agentproto.LogLine)) error {
	<-ctx.Done()
	return nil
}

func (h *fakeHost) Search(_ context.Context, q agentproto.LookLogsArgs) (agentproto.LookLogs, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.looked = q
	return agentproto.LookLogs{Lines: []agentproto.LookLine{{T: 1, Line: "hello"}}}, nil
}
func (h *fakeHost) Detail(_ context.Context, name string) (*agentproto.LookContainer, error) {
	return &agentproto.LookContainer{Name: name, Restart: "always"}, nil
}
func (h *fakeHost) Declared(context.Context, string) (compose, mounts []string, err error) {
	return []string{"/srv/web/compose.yml"}, nil, nil
}

func newFleetServer(t *testing.T, extra ...func(*Server)) (*client, *fakeHost, int64) {
	host := &fakeHost{state: "running"}
	var local int64
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		s.Review = review.New(s.Store.DB, s.Hub)
		f := &fleet.Fleet{DB: s.Store.DB, Hub: s.Hub, Audit: s.Audit, Review: s.Review, Engine: s.Engine, Box: mustBox(), Log: s.Log, Host: host}
		if err := f.Start(ctx); err != nil {
			t.Fatal(err)
		}
		// hostLoop creates the local machine and takes the first snapshot.
		for i := 0; i < 100 && len(f.Containers(0)) == 0; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		local = f.LocalID()
		s.Fleet = f
		for _, e := range extra {
			e(s)
		}
	})
	if local == 0 || len(c.srv.Fleet.Containers(0)) == 0 {
		t.Fatal("the hub's own host and its container should exist")
	}
	fleet.VerifyTimeout = 3 * time.Second
	return c, host, local
}

func TestContainerActionIdempotentAndAudited(t *testing.T) {
	c, host, local := newFleetServer(t)
	c.setup()
	id := strconv.FormatInt(local, 10) + "%3Aweb"
	post := func(key string) (*http.Response, map[string]any) {
		req, _ := http.NewRequest("POST", c.base+"/api/v1/containers/"+id+"/restart", nil)
		req.Header.Set("X-Farranest-CSRF", c.csrf)
		req.Header.Set("Idempotency-Key", key)
		resp, err := c.hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp, nil
	}
	r1, _ := post("k-1")
	r2, _ := post("k-1")
	if r1.StatusCode != 200 || r2.StatusCode != 200 || r2.Header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("restart: %d, replay %d %q", r1.StatusCode, r2.StatusCode, r2.Header.Get("Idempotent-Replayed"))
	}
	if len(host.actions) != 1 {
		t.Fatalf("the replay must not act again: %v", host.actions)
	}
	_, list := c.doList("GET", "/api/v1/audit?limit=50")
	n := 0
	for _, e := range list {
		if e["action"] == "container.restart" {
			n++
			if e["actor"] != "sam" || e["actorKind"] != "user" {
				t.Fatalf("audit actor: %v", e)
			}
		}
	}
	if n != 1 {
		t.Fatalf("audit entries for the restart: %d", n)
	}
	// A new key acts again.
	post("k-2")
	if len(host.actions) != 2 {
		t.Fatalf("second key: %v", host.actions)
	}
	// Logs filter on the hub.
	resp, out := c.do("GET", "/api/v1/containers/"+id+"/logs?q=error", nil, false)
	if resp.StatusCode != 200 || len(out["lines"].([]any)) != 1 || out["untrusted"] != true {
		t.Fatalf("logs: %d %v", resp.StatusCode, out)
	}
}

func TestPhase2Scopes(t *testing.T) {
	c, host, local := newFleetServer(t)
	c.setup()
	read := c.newKey("lector", []string{"read", "logs"}, false)
	ops := c.newKey("hermes", []string{"read", "restart"}, false)
	id := strconv.FormatInt(local, 10) + "%3Aweb"

	if code, _ := c.bearer(read, "GET", "/api/v1/containers", nil); code != 200 {
		t.Fatalf("read containers: %d", code)
	}
	if code, out := c.bearer(read, "POST", "/api/v1/containers/"+id+"/restart", nil); code != 403 || out["required"] != "restart" {
		t.Fatalf("read key restart: %d %v", code, out)
	}
	if code, out := c.bearer(ops, "POST", "/api/v1/machines/"+strconv.FormatInt(local, 10)+"/approve", nil); code != 403 || out["required"] != "session" {
		t.Fatalf("restart key approving: %d %v", code, out)
	}
	if code, out := c.bearer(ops, "GET", "/api/v1/containers/"+id+"/logs", nil); code != 403 || out["required"] != "logs" {
		t.Fatalf("logs need their scope: %d %v", code, out)
	}
	if code, _ := c.bearer(ops, "POST", "/api/v1/containers/"+id+"/stop", nil); code != 200 {
		t.Fatalf("restart key stop: %d", code)
	}
	if len(host.actions) != 1 || host.actions[0] != "stop:web" {
		t.Fatalf("actions: %v", host.actions)
	}
	_, list := c.doList("GET", "/api/v1/audit?limit=50")
	for _, e := range list {
		if e["action"] == "container.stop" && (e["actor"] != "key:hermes" || e["actorKind"] != "apikey") {
			t.Fatalf("audit for a key: %v", e)
		}
	}
	if code, _ := c.bearer(read, "POST", "/api/v1/review/1/ack", nil); code != 403 {
		t.Fatalf("read key deciding review: %d", code)
	}
}

func TestDiscoveredServicesIncorporatedAndUndoRemembered(t *testing.T) {
	c, _, _ := newFleetServer(t)
	c.setup()
	ctx := context.Background()
	db := c.srv.Store.DB
	insert := func() {
		db.ExecContext(ctx, `INSERT INTO discovered(name,url,grp,icon,source,source_ref,image,ports,first_seen,last_seen,check_url,protected,unit,container) VALUES('Wiki','https://wiki.home.arpa','','','proxy','wiki.home.arpa','','[]',1,unixepoch()*1000,'http://bookstack:80',1,'','')
			ON CONFLICT(source,source_ref) DO UPDATE SET state='pending'`)
	}
	insert()
	c.srv.AutoIncorporate(ctx)
	_, svcs := c.doList("GET", "/api/v1/services")
	if len(svcs) != 1 || svcs[0]["name"] != "Wiki" || svcs[0]["monitorId"] == nil {
		t.Fatalf("services: %v", svcs)
	}
	mon, _ := c.srv.Engine.View(int64(svcs[0]["monitorId"].(float64)))
	if mon.Target != "http://bookstack:80" {
		t.Fatalf("protected route must be checked from the inside: %s", mon.Target)
	}
	_, items := c.doList("GET", "/api/v1/review")
	var rid float64
	for _, it := range items {
		if it["resource"] == "service" && it["undoable"] == true {
			rid = it["id"].(float64)
		}
	}
	if rid == 0 {
		t.Fatalf("review: %v", items)
	}
	if resp, out := c.do("POST", "/api/v1/review/"+strconv.Itoa(int(rid))+"/undo", nil, true); resp.StatusCode != 200 {
		t.Fatalf("undo: %d %v", resp.StatusCode, out)
	}
	if _, svcs := c.doList("GET", "/api/v1/services"); len(svcs) != 0 {
		t.Fatalf("undo left: %v", svcs)
	}
	// Found again by the next scan: not added back.
	insert()
	c.srv.AutoIncorporate(ctx)
	if _, svcs := c.doList("GET", "/api/v1/services"); len(svcs) != 0 {
		t.Fatalf("undone service came back: %v", svcs)
	}
}

func mustBox() *secrets.Box {
	var key [32]byte
	key[5] = 9
	b, _ := secrets.New(secrets.Keys{Seal: key})
	return b
}

// FARRANEST_READ_ONLY: nobody acts on the homelab, not a person, a key or Farranest itself.
func TestReadOnlyRefusesActions(t *testing.T) {
	c, host, local := newFleetServer(t)
	c.setup()
	c.srv.Cfg.ReadOnly = true
	id := strconv.FormatInt(local, 10) + "%3Aweb"
	if resp, out := c.do("POST", "/api/v1/containers/"+id+"/restart", nil, true); resp.StatusCode != 403 || out["error"] != "read_only" {
		t.Fatalf("person restart: %d %v", resp.StatusCode, out)
	}
	ops := c.newKey("hermes", []string{"read", "restart", "destructive"}, true)
	if code, out := c.bearer(ops, "POST", "/api/v1/machines/"+strconv.FormatInt(local, 10)+"/docker/prune", map[string]any{"what": "images"}); code != 403 || out["error"] != "read_only" {
		t.Fatalf("key prune must not even wait for approval: %d %v", code, out)
	}
	if st, _, _ := c.srv.Do(context.Background(), caller.System("restart"), "POST", "/api/v1/containers/"+id+"/stop", nil, nil); st != 403 {
		t.Fatalf("Farranest itself (runbooks, pilot, chat) through Do: %d", st)
	}
	if len(host.actions) != 0 {
		t.Fatalf("docker was asked to act: %v", host.actions)
	}
}

// Undoing "machine added" deletes its tasks and their versions for good: a
// key (even an admin one) can't do it; a person can.
func TestKeyCannotUndoMachineAdded(t *testing.T) {
	c, _, _ := newFleetServer(t)
	c.setup()
	ctx := context.Background()
	id, err := c.srv.Fleet.PutDemoMachine(ctx, fleet.DemoMachine{Name: "nas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "nas-fp", LastSeen: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	rid := c.srv.Review.Added(ctx, "machine", id, "nas added", "x", review.NewAction("machine.forget", map[string]any{"machineId": id}))
	tok := c.newKey("hermes", []string{"read", "admin"}, false)
	path := "/api/v1/review/" + strconv.FormatInt(rid, 10) + "/undo"
	if st, out := c.bearer(tok, "POST", path, nil); st != 403 {
		t.Fatalf("a key undoing a machine: %d %v", st, out)
	}
	if _, ok := c.srv.Fleet.Machine(id); !ok {
		t.Fatal("the machine must stay")
	}
	if resp, out := c.do("POST", path, nil, true); resp.StatusCode != 200 {
		t.Fatalf("a person undoes: %d %v", resp.StatusCode, out)
	}
}

// The person decides on the fingerprint they saw. Another machine may have
// taken the id since.
func TestMachineDecisionNeedsTheFingerprint(t *testing.T) {
	c, _, _ := newFleetServer(t)
	c.setup()
	ctx := context.Background()
	add := func(name string) string {
		id, err := c.srv.Fleet.PutDemoMachine(ctx, fleet.DemoMachine{Name: name, OS: "linux", Approval: "pending", Power: "always", Fingerprint: name + "-fp"})
		if err != nil {
			t.Fatal(err)
		}
		return "/api/v1/machines/" + strconv.FormatInt(id, 10)
	}
	for verb, state := range map[string]string{"approve": "approved", "reject": "rejected"} {
		m := add(verb)
		if r, out := c.do("POST", m+"/"+verb, nil, true); r.StatusCode != 400 {
			t.Fatalf("%s without a body: %d %v", verb, r.StatusCode, out)
		}
		if r, out := c.do("POST", m+"/"+verb, map[string]string{}, true); r.StatusCode != 400 || out["error"] != "missing_fingerprint" {
			t.Fatalf("%s without a fingerprint: %d %v", verb, r.StatusCode, out)
		}
		if r, out := c.do("POST", m+"/"+verb, map[string]string{"fingerprint": "other"}, true); r.StatusCode != 409 || out["error"] != "machine_changed" {
			t.Fatalf("%s of another fingerprint: %d %v", verb, r.StatusCode, out)
		}
		if r, out := c.do("POST", m+"/"+verb, map[string]string{"fingerprint": verb + "-fp"}, true); r.StatusCode != 200 {
			t.Fatalf("%s: %d %v", verb, r.StatusCode, out)
		}
		var got string
		c.srv.Store.DB.QueryRow(`SELECT approval FROM machines WHERE name=?`, verb).Scan(&got)
		if got != state {
			t.Fatalf("%s left it %q", verb, got)
		}
	}

	// The same from the review list.
	add("nas")
	var rid int64
	c.srv.Store.DB.QueryRow(`SELECT id FROM review_items WHERE resource='machine' AND state='open'`).Scan(&rid)
	c.srv.Store.DB.Exec(`UPDATE review_items SET undo=replace(undo,'nas-fp','gone-fp') WHERE id=?`, rid)
	if r, out := c.do("POST", "/api/v1/review/"+strconv.FormatInt(rid, 10)+"/approve", nil, true); r.StatusCode != 409 || out["error"] != "machine_changed" {
		t.Fatalf("review approval of a machine that changed: %d %v", r.StatusCode, out)
	}
}

// stubPeer is an agent that answers every order the same.
type stubPeer struct{ err error }

func (p stubPeer) Call(context.Context, string, any) (json.RawMessage, error) { return nil, p.err }
func (p stubPeer) Stream(context.Context, string, any, func(agentproto.LogLine)) error {
	return p.err
}

// An order that was sent and got no answer is told apart from one that was refused
// or never sent, whoever's time ran out.
func TestNoAnswerIsNotAFailure(t *testing.T) {
	c, host, local := newFleetServer(t)
	c.setup()
	ctx := context.Background()
	broken := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer broken.Close()
	refuses := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no such container", 404) }))
	defer refuses.Close()
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "", 504) }))
	defer slow.Close()
	docker := func(url string) error { return dockerapi.New(url).Action(ctx, "web", "restart") }
	off := httptest.NewServer(nil)
	off.Close()
	for name, x := range map[string]struct {
		err  error
		want string
	}{
		"hub's time":            {context.DeadlineExceeded, "no_answer"},
		"Docker's lost":         {docker(broken.URL), "no_answer"},
		"Docker's proxy":        {docker(slow.URL), "no_answer"},
		"Docker refuses":        {docker(refuses.URL), "agent"},
		"Docker is not running": {docker(off.URL), "agent"},
	} {
		host.mu.Lock()
		host.fail = x.err
		host.mu.Unlock()
		if _, out := c.do("POST", fmt.Sprintf("/api/v1/containers/%d%%3Aweb/restart", local), nil, true); out["error"] != x.want {
			t.Errorf("container, %s (%v): %v", name, x.err, out)
		}
	}
	f := c.srv.Fleet
	f.SetUnits(ctx, local, []agentproto.Unit{{Name: "copy.service", ActiveState: "active", Restartable: true}})
	for name, x := range map[string]struct {
		err  error
		want string
	}{
		"hub's time":   {fleet.Unanswered(context.DeadlineExceeded), "no_answer"},
		"agent's time": {&fleet.RemoteError{Msg: "context deadline exceeded"}, "no_answer"},
		"agent lost":   {fleet.Unanswered(fleet.ErrNotConnected), "no_answer"},
		"not there":    {fleet.ErrNotConnected, "not_connected"},
		"refused":      {&fleet.RemoteError{Msg: "Unit copy.service is masked"}, "agent"},
	} {
		f.AttachPeer(ctx, local, stubPeer{x.err})
		if _, out := c.do("POST", fmt.Sprintf("/api/v1/machines/%d/units/copy.service/restart", local), nil, true); out["error"] != x.want {
			t.Errorf("unit, %s: %v", name, out)
		}
	}
}

// A client that leaves while its order runs finds the answer when it retries;
// an error that may come from its leaving is tried again.
func TestIdempotentClientThatLeft(t *testing.T) {
	c := newServer(t)
	for status, runs := range map[int]int{200: 1, 502: 2} {
		n := 0
		call := func(ctx context.Context, during func()) *httptest.ResponseRecorder {
			r := httptest.NewRequestWithContext(ctx, "POST", "/api/v1/jobs/1/run", nil)
			r.Header.Set("Idempotency-Key", fmt.Sprint("left-", status))
			w := httptest.NewRecorder()
			c.srv.idempotent(w, r, &req{}, func() (int, any) { n++; during(); return status, map[string]int{"n": n} })
			return w
		}
		ctx, leave := context.WithCancel(context.Background())
		call(ctx, leave)
		w := call(context.Background(), func() {})
		if n != runs || (w.Header().Get("Idempotent-Replayed") == "true") != (runs == 1) {
			t.Errorf("%d: ran %d times, want %d", status, n, runs)
		}
	}
}
