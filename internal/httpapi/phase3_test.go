package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/uptime"
)

// captured collects what would be sent by ntfy/webhook.
type captured struct {
	mu sync.Mutex
	ns []notify.Notification
}

func (c *captured) hook(n *notify.Notification) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ns = append(c.ns, *n)
}

func (c *captured) find(kind string) *notify.Notification {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := len(c.ns) - 1; i >= 0; i-- {
		if c.ns[i].Kind == kind {
			n := c.ns[i]
			return &n
		}
	}
	return nil
}

func (c *client) keyID(name string) int64 {
	c.t.Helper()
	_, list := c.doList("GET", "/api/v1/apikeys")
	for _, k := range list {
		if k["name"] == name {
			return int64(k["id"].(float64))
		}
	}
	c.t.Fatalf("no key %q", name)
	return 0
}

func TestOpenAPIMatchesRoutes(t *testing.T) {
	c, _, _ := newFleetServer(t)
	extra := Route{Method: "GET", Path: "/api/v1/runbooks", Scopes: []string{"read"}, Tag: "Runbooks", OperationID: "runbooksList", Summary: "Runbooks", Response: "[]Runbook",
		Handle: func(w http.ResponseWriter, r *http.Request, cl caller.Caller) { writeJSON(w, 200, []any{}) }}
	// AddRoutes after Handler() is too late: build a fresh server to prove the contract.
	c2 := newServerWith(t, func(ctx context.Context, s *Server) { s.AddRoutes(extra) })
	c2.setup()
	resp, err := http.Get(c2.base + "/api/v1/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	json.NewDecoder(resp.Body).Decode(&doc)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("openapi: %d", resp.StatusCode)
	}
	if code, _ := c2.do("GET", "/api/v1/runbooks", nil, false); code.StatusCode != 200 {
		t.Fatalf("extra route not served: %d", code.StatusCode)
	}
	checkSpec(t, doc, c2.srv)

	// The fleet server has more routes: same rules.
	resp, _ = http.Get(c.base + "/api/v1/openapi.json")
	doc = nil
	json.NewDecoder(resp.Body).Decode(&doc)
	resp.Body.Close()
	checkSpec(t, doc, c.srv)
}

// checkSpec is a small structural validator for OpenAPI 3.1 plus the
// route ↔ spec correspondence.
func checkSpec(t *testing.T, doc map[string]any, s *Server) {
	t.Helper()
	if doc["openapi"] != "3.1.0" {
		t.Fatalf("openapi version: %v", doc["openapi"])
	}
	info, _ := doc["info"].(map[string]any)
	if info["title"] == nil || info["version"] == nil {
		t.Fatalf("info: %v", info)
	}
	paths, _ := doc["paths"].(map[string]any)
	comps, _ := doc["components"].(map[string]any)
	schemas, _ := comps["schemas"].(map[string]any)
	if len(paths) == 0 || len(schemas) == 0 {
		t.Fatal("paths and components.schemas are required")
	}
	// Every $ref resolves.
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if ref, ok := x["$ref"].(string); ok {
				name := strings.TrimPrefix(ref, "#/components/schemas/")
				if _, ok := schemas[name]; !ok {
					t.Errorf("unresolved $ref %s", ref)
				}
			}
			for _, e := range x {
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(doc)
	// Routes → spec.
	served := map[string]bool{}
	ops := map[string]bool{}
	for _, rt := range s.mounted {
		key := strings.ToLower(rt.Method) + " " + rt.Path
		served[key] = true
		item, _ := paths[rt.Path].(map[string]any)
		op, _ := item[strings.ToLower(rt.Method)].(map[string]any)
		if op == nil {
			t.Errorf("route not documented: %s", key)
			continue
		}
		id, _ := op["operationId"].(string)
		if id == "" || ops[id] {
			t.Errorf("operationId missing or repeated: %q (%s)", id, key)
		}
		ops[id] = true
		if _, ok := op["responses"].(map[string]any); !ok {
			t.Errorf("no responses: %s", key)
		}
		if !rt.Public {
			if _, ok := op["x-farranest-scopes"]; !ok {
				t.Errorf("no x-farranest-scopes: %s", key)
			}
		}
		for _, m := range pathParam.FindAllStringSubmatch(rt.Path, -1) {
			found := false
			params, _ := op["parameters"].([]any)
			for _, p := range params {
				if pm, _ := p.(map[string]any); pm["name"] == m[1] && pm["in"] == "path" {
					found = true
				}
			}
			if !found {
				t.Errorf("%s: path parameter %s not declared", key, m[1])
			}
		}
	}
	// Spec → routes.
	for p, item := range paths {
		for m := range item.(map[string]any) {
			if !served[m+" "+p] {
				t.Errorf("documented but not served: %s %s", m, p)
			}
		}
	}
}

func TestDoUsesScopesAndAuditsTheCaller(t *testing.T) {
	c, host, local := newFleetServer(t)
	c.setup()
	c.newKey("lector", []string{"read"}, false)
	c.newKey("hermes", []string{"read", "restart"}, false)
	ctx := context.Background()
	path := fmt.Sprintf("/api/v1/containers/%d:web/restart", local)

	st, _, err := c.srv.Do(ctx, caller.Caller{Kind: "apikey", KeyID: c.keyID("lector")}, "POST", path, nil, nil)
	if err != nil || st != 403 {
		t.Fatalf("read-only caller must get 403: %d %v", st, err)
	}
	st, body, err := c.srv.Do(ctx, caller.Caller{Kind: "apikey", KeyID: c.keyID("hermes")}, "POST", path, nil, nil)
	if err != nil || st != 200 || len(host.actions) != 1 {
		t.Fatalf("restart via Do: %d %s %v %v", st, body, err, host.actions)
	}
	_, list := c.doList("GET", "/api/v1/audit?limit=20")
	if list[0]["action"] != "container.restart" || list[0]["actor"] != "key:hermes" || list[0]["actorKind"] != "apikey" {
		t.Fatalf("audit: %v", list[0])
	}
	// A system caller acts as "system".
	st, _, _ = c.srv.Do(ctx, caller.System("read"), "GET", "/api/v1/services", nil, nil)
	if st != 200 {
		t.Fatalf("system read: %d", st)
	}
	// A revoked key stops working at once.
	c.do("DELETE", fmt.Sprintf("/api/v1/apikeys/%d", c.keyID("hermes")), nil, true)
	if _, _, err := c.srv.Do(ctx, caller.Caller{Kind: "apikey", KeyID: 999}, "GET", "/api/v1/services", nil, nil); err == nil {
		t.Fatal("unknown key must fail")
	}
	// Streams can't run in-process.
	if _, _, err := c.srv.Do(ctx, caller.System("read"), "GET", "/api/v1/events", nil, nil); err == nil {
		t.Fatal("stream routes are refused by Do")
	}
}

func newService(t *testing.T, c *client, name string) int64 {
	t.Helper()
	resp, out := c.do("POST", "/api/v1/services", map[string]any{"name": name, "url": "http://" + strings.ToLower(name) + ".lan"}, true)
	if resp.StatusCode != 201 && resp.StatusCode != 200 {
		t.Fatalf("service: %d %v", resp.StatusCode, out)
	}
	return int64(out["id"].(float64))
}

func serviceExists(c *client, id int64) bool {
	_, list := c.doList("GET", "/api/v1/services")
	for _, s := range list {
		if int64(s["id"].(float64)) == id {
			return true
		}
	}
	return false
}

func TestDestructiveByKeyWaitsForApproval(t *testing.T) {
	c, _, _ := newFleetServer(t)
	c.setup()
	cap := &captured{}
	c.srv.Notify.Decorate = cap.hook
	c.do("PUT", "/api/v1/settings/general", map[string]any{"publicUrl": "https://farranest.home.arpa", "timezone": "Europe/Berlin"}, true)
	tok := c.newKey("hermes", []string{"read", "destructive"}, false)

	// 1. Asked with a key: 202, nothing deleted, a review item, an ntfy notice with buttons.
	id := newService(t, c, "Jellyfin")
	st, out := c.bearer(tok, "DELETE", fmt.Sprintf("/api/v1/services/%d", id), nil)
	if st != 202 {
		t.Fatalf("want 202, got %d %v", st, out)
	}
	ap := out["approval"].(map[string]any)
	apID := int64(ap["id"].(float64))
	if ap["status"] != "pending" || !strings.Contains(ap["summary"].(string), "Jellyfin") || !serviceExists(c, id) {
		t.Fatalf("approval: %v exists=%v", ap, serviceExists(c, id))
	}
	n := cap.find("approval")
	if n == nil || len(n.Actions) != 3 || !strings.HasPrefix(n.Actions[0].URL, "https://farranest.home.arpa/api/v1/approvals/") || n.Webhook == nil || strings.Contains(string(n.Webhook.Body), "?t=") {
		t.Fatalf("ntfy buttons and token-free webhook expected: %+v", n)
	}
	_, items := c.doList("GET", "/api/v1/review")
	foundReview := false
	for _, it := range items {
		if it["kind"] == "approval" && it["resource"] == "action" {
			foundReview = true
		}
	}
	if !foundReview {
		t.Fatalf("review item missing: %v", items)
	}
	// The key can't approve its own request.
	if st, _ := c.bearer(tok, "POST", fmt.Sprintf("/api/v1/approvals/%d/approve", apID), nil); st != 403 {
		t.Fatalf("a key must not approve: %d", st)
	}
	// 2. A person approves from the web: executed as the key, audited with both names.
	resp, got := c.do("POST", fmt.Sprintf("/api/v1/approvals/%d/approve", apID), nil, true)
	if resp.StatusCode != 200 || got["status"] != "approved" || serviceExists(c, id) {
		t.Fatalf("approve: %d %v", resp.StatusCode, got)
	}
	_, list := c.doList("GET", "/api/v1/audit?limit=20")
	both := false
	for _, e := range list {
		if e["action"] == "service.delete" && e["actor"] == "key:hermes, approved by sam" && e["actorKind"] == "apikey" {
			both = true
		}
	}
	if !both {
		t.Fatalf("audit should name the key and the approver: %v", list)
	}

	// 3. The ntfy button: works once, the second use is refused.
	id2 := newService(t, c, "Radarr")
	_, out = c.bearer(tok, "DELETE", fmt.Sprintf("/api/v1/services/%d", id2), nil)
	ap2 := int64(out["approval"].(map[string]any)["id"].(float64))
	btn := cap.find("approval").Actions[0].URL
	u := strings.TrimPrefix(btn, "https://farranest.home.arpa")
	post := func(path string) int {
		r, err := http.Post(c.base+path, "application/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	if !strings.Contains(u, fmt.Sprintf("/approvals/%d/approve?t=", ap2)) {
		t.Fatalf("button url: %s", u)
	}
	if st := post(u); st != 200 || serviceExists(c, id2) {
		t.Fatalf("ntfy approve: %d", st)
	}
	if st := post(u); st != 403 {
		t.Fatalf("second use must be 403, got %d", st)
	}
	if st := post(fmt.Sprintf("/api/v1/approvals/%d/approve?t=wrong", ap2)); st != 403 {
		t.Fatalf("bad token: %d", st)
	}

	// 4. Reject.
	id3 := newService(t, c, "Sonarr")
	_, out = c.bearer(tok, "DELETE", fmt.Sprintf("/api/v1/services/%d", id3), nil)
	ap3 := int64(out["approval"].(map[string]any)["id"].(float64))
	resp, got = c.do("POST", fmt.Sprintf("/api/v1/approvals/%d/reject", ap3), nil, true)
	if resp.StatusCode != 200 || got["status"] != "rejected" || !serviceExists(c, id3) {
		t.Fatalf("reject: %d %v", resp.StatusCode, got)
	}
	if resp, _ := c.do("POST", fmt.Sprintf("/api/v1/approvals/%d/approve", ap3), nil, true); resp.StatusCode != 409 {
		t.Fatalf("a decided approval can't change: %d", resp.StatusCode)
	}

	// 5. Expiry.
	_, out = c.bearer(tok, "DELETE", fmt.Sprintf("/api/v1/services/%d", id3), nil)
	ap4 := int64(out["approval"].(map[string]any)["id"].(float64))
	c.srv.Store.DB.Exec(`UPDATE approvals SET expires_at=? WHERE id=?`, time.Now().Add(-time.Minute).UnixMilli(), ap4)
	resp, got = c.do("GET", fmt.Sprintf("/api/v1/approvals/%d", ap4), nil, false)
	if got["status"] != "expired" {
		t.Fatalf("expiry: %v", got)
	}
	if resp, _ := c.do("POST", fmt.Sprintf("/api/v1/approvals/%d/approve", ap4), nil, true); resp.StatusCode != 409 {
		t.Fatalf("an expired approval can't be approved: %d", resp.StatusCode)
	}

	// 6. The key lost "destructive" before the approval: failed, nothing deleted.
	tok2 := c.newKey("efimera", []string{"read", "destructive"}, false)
	_, out = c.bearer(tok2, "DELETE", fmt.Sprintf("/api/v1/services/%d", id3), nil)
	ap5 := int64(out["approval"].(map[string]any)["id"].(float64))
	c.do("DELETE", fmt.Sprintf("/api/v1/apikeys/%d", c.keyID("efimera")), nil, true)
	resp, got = c.do("POST", fmt.Sprintf("/api/v1/approvals/%d/approve", ap5), nil, true)
	if got["status"] != "failed" || !serviceExists(c, id3) {
		t.Fatalf("key gone: %d %v", resp.StatusCode, got)
	}

	// 7. Through Do (MCP, runbooks) the gate is the same.
	st, body, _ := c.srv.Do(context.Background(), caller.Caller{Kind: "apikey", KeyID: c.keyID("hermes")}, "DELETE", fmt.Sprintf("/api/v1/services/%d", id3), nil, nil)
	if st != 202 || !strings.Contains(string(body), "pending") || !serviceExists(c, id3) {
		t.Fatalf("Do must also wait: %d %s", st, body)
	}
	// A person with destructive still acts directly.
	if resp, _ := c.do("DELETE", fmt.Sprintf("/api/v1/services/%d", id3), nil, true); resp.StatusCode >= 300 || serviceExists(c, id3) {
		t.Fatalf("person delete: %d", resp.StatusCode)
	}
	// The review panel decides approvals too.
	id4 := newService(t, c, "Prowlarr")
	_, out = c.bearer(tok, "DELETE", fmt.Sprintf("/api/v1/services/%d", id4), nil)
	ap6 := int64(out["approval"].(map[string]any)["id"].(float64))
	_, items = c.doList("GET", "/api/v1/review")
	var rid int64
	for _, it := range items {
		if it["kind"] == "approval" && it["resource"] == "action" && fmt.Sprint(it["resourceId"]) == strconv.FormatInt(ap6, 10) {
			rid = int64(it["id"].(float64))
		}
	}
	// Not even an admin key: approving is a person's job.
	boss := c.newKey("jefe", []string{"admin", "destructive"}, false)
	if st, _ := c.bearer(boss, "POST", fmt.Sprintf("/api/v1/review/%d/approve", rid), nil); st != 403 || !serviceExists(c, id4) {
		t.Fatalf("an admin key must not approve through the review panel: %d", st)
	}
	if resp, out := c.do("POST", fmt.Sprintf("/api/v1/review/%d/approve", rid), nil, true); resp.StatusCode != 200 || serviceExists(c, id4) {
		t.Fatalf("review approve: %d %v", resp.StatusCode, out)
	}
	_, got = c.do("GET", fmt.Sprintf("/api/v1/approvals/%d", ap6), nil, false)
	if got["status"] != "approved" || got["decidedBy"] != "sam" {
		t.Fatalf("decided via review: %v", got)
	}
}

func TestDockerPruneScopeAndHostOnly(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	c.srv.Cfg.Demo = true // canned prune result
	read := c.newKey("lector", []string{"read"}, false)
	if st, _ := c.bearer(read, "POST", fmt.Sprintf("/api/v1/machines/%d/docker/prune", local), map[string]any{"what": "images"}); st != 403 {
		t.Fatalf("read key: %d", st)
	}
	resp, out := c.do("POST", fmt.Sprintf("/api/v1/machines/%d/docker/prune", local+1000), map[string]any{"what": "images"}, true)
	if resp.StatusCode != 400 {
		t.Fatalf("not the host: %d %v", resp.StatusCode, out)
	}
	resp, out = c.do("POST", fmt.Sprintf("/api/v1/machines/%d/docker/prune", local), map[string]any{"what": "volumes"}, true)
	if resp.StatusCode != 400 {
		t.Fatalf("volumes must be refused: %d %v", resp.StatusCode, out)
	}
	resp, out = c.do("POST", fmt.Sprintf("/api/v1/machines/%d/docker/prune", local), map[string]any{"what": "images"}, true)
	if resp.StatusCode != 200 || out["spaceReclaimed"] == nil {
		t.Fatalf("prune: %d %v", resp.StatusCode, out)
	}
	tok := c.newKey("hermes", []string{"read", "destructive"}, false)
	if st, _ := c.bearer(tok, "POST", fmt.Sprintf("/api/v1/machines/%d/docker/prune", local), map[string]any{"what": "builder"}); st != 202 {
		t.Fatalf("prune by a key waits for approval: %d", st)
	}
}

// openIncident makes a monitor with an open incident.
func openIncident(t *testing.T, c *client) int64 {
	t.Helper()
	resp, out := c.do("POST", "/api/v1/monitors", httpMonitor, true)
	if resp.StatusCode != 201 && resp.StatusCode != 200 {
		t.Fatalf("monitor: %d %v", resp.StatusCode, out)
	}
	mid := int64(out["id"].(float64))
	res, err := c.srv.Store.DB.Exec(`INSERT INTO incidents(monitor_id,status,started_at,cause,message) VALUES(?,?,?,?,?)`, mid, "down", time.Now().UnixMilli(), "check", "down")
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func TestRemediationResolvedOrEscalated(t *testing.T) {
	c, host, local := newFleetServer(t)
	c.setup()
	cap := &captured{}
	c.srv.Notify.Decorate = cap.hook
	var mu sync.Mutex
	var pending []func()
	c.srv.after = func(d time.Duration, fn func()) {
		mu.Lock()
		pending = append(pending, fn)
		mu.Unlock()
	}
	runPending := func() {
		mu.Lock()
		fs := pending
		pending = nil
		mu.Unlock()
		for _, f := range fs {
			f()
		}
	}
	tok := c.newKey("hermes", []string{"read", "restart"}, false)
	restart := func(inc int64) int {
		req, _ := http.NewRequest("POST", fmt.Sprintf("%s/api/v1/containers/%d:web/restart", c.base, local), nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("X-Farranest-Incident", strconv.FormatInt(inc, 10))
		req.Header.Set("X-Farranest-Verify-Seconds", "30")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	// Resolved: the incident closes before the check.
	inc := openIncident(t, c)
	if st := restart(inc); st != 200 {
		t.Fatalf("restart: %d", st)
	}
	_, got := c.do("GET", fmt.Sprintf("/api/v1/incidents/%d", inc), nil, false)
	rem := got["remediations"].([]any)
	if len(rem) != 1 || rem[0].(map[string]any)["outcome"] != "pending" || rem[0].(map[string]any)["actor"] != "key:hermes" {
		t.Fatalf("pending remediation: %v", got["remediations"])
	}
	c.srv.Store.DB.Exec(`UPDATE incidents SET ended_at=? WHERE id=?`, time.Now().UnixMilli(), inc)
	runPending()
	_, got = c.do("GET", fmt.Sprintf("/api/v1/incidents/%d", inc), nil, false)
	if got["remediations"].([]any)[0].(map[string]any)["outcome"] != "resolved" || got["escalated"] != false {
		t.Fatalf("resolved: %v", got)
	}
	// The recovery notice names who fixed it.
	n := notify.Notification{Event: "alert.resolved", AlertIDs: []int64{inc}, Message: "Vuelve a responder"}
	c.srv.decorate(&n)
	if !strings.Contains(n.Message, "key:hermes") {
		t.Fatalf("recovery should mention the fix: %q", n.Message)
	}

	// Unresolved: still open after the window → escalated once, the person is told.
	inc2 := openIncident(t, c)
	restart(inc2)
	runPending()
	_, got = c.do("GET", fmt.Sprintf("/api/v1/incidents/%d", inc2), nil, false)
	if got["escalated"] != true || got["remediations"].([]any)[0].(map[string]any)["outcome"] != "unresolved" {
		t.Fatalf("escalation: %v", got)
	}
	e := cap.find("escalated")
	if e == nil || e.Severity != notify.SeverityCritical || e.Webhook == nil || !strings.Contains(string(e.Webhook.Body), "alert.escalated") {
		t.Fatalf("person must be told: %+v", e)
	}

	// At most 3 attempts per incident and actor: the 4th is 429.
	inc3 := openIncident(t, c)
	for i := 0; i < 3; i++ {
		if st := restart(inc3); st != 200 {
			t.Fatalf("attempt %d: %d", i+1, st)
		}
	}
	before := len(host.actions)
	if st := restart(inc3); st != 429 || len(host.actions) != before {
		t.Fatalf("4th attempt: %d acted=%v", st, len(host.actions) != before)
	}
	_, got = c.do("GET", fmt.Sprintf("/api/v1/incidents/%d", inc3), nil, false)
	if got["escalated"] != true {
		t.Fatalf("the 4th attempt escalates: %v", got)
	}
	// A person acting doesn't count as an agent attempt.
	inc4 := openIncident(t, c)
	req, _ := http.NewRequest("POST", fmt.Sprintf("%s/api/v1/containers/%d:web/restart", c.base, local), nil)
	req.Header.Set("X-Farranest-CSRF", c.csrf)
	req.Header.Set("X-Farranest-Incident", strconv.FormatInt(inc4, 10))
	resp, _ := c.hc.Do(req)
	resp.Body.Close()
	_, got = c.do("GET", fmt.Sprintf("/api/v1/incidents/%d", inc4), nil, false)
	if len(got["remediations"].([]any)) != 0 {
		t.Fatalf("person actions aren't remediations: %v", got["remediations"])
	}
	// The list shows the same fields.
	_, list := c.doList("GET", "/api/v1/incidents")
	for _, in := range list {
		if int64(in["id"].(float64)) == inc2 && in["escalated"] != true {
			t.Fatalf("list: %v", in)
		}
	}
}

// An approval with a detail (a root script, an AI fix as a diff) has to be
// read before deciding: its notice carries only the link to the web, not the
// one-tap approve button that anyone reading the topic could press.
func TestApprovalWithDetailHasNoButtons(t *testing.T) {
	c := newServer(t)
	c.setup()
	cap := &captured{}
	c.srv.Notify.Decorate = cap.hook
	c.do("PUT", "/api/v1/settings/general", map[string]any{"publicUrl": "https://farranest.home.arpa", "timezone": "Europe/Berlin"}, true)
	c.srv.notifyApproval(Approval{ID: 7, RequestedBy: "key:hermes", Summary: "apply a fix", Detail: "+ privileged: true\n"}, "ok", "no")
	n := cap.find("approval")
	if n == nil || len(n.Actions) != 1 || n.Actions[0].Action != "view" {
		t.Fatalf("only the link expected: %+v", n)
	}
}

// The ntfy topic receives the approve buttons: a key can't read it.
func TestNotificationSettingsArePersonOnly(t *testing.T) {
	c := newServer(t)
	c.setup()
	tok := c.newKey("hermes", []string{"read", "admin"}, false)
	if st, out := c.bearer(tok, "GET", "/api/v1/settings/notifications", nil); st != 403 {
		t.Fatalf("a key reading the ntfy topic: %d %v", st, out)
	}
	if resp, _ := c.do("GET", "/api/v1/settings/notifications", nil, false); resp.StatusCode != 200 {
		t.Fatalf("a person: %d", resp.StatusCode)
	}
}

// The monitor list asks once for every monitor's latest checks, keyed by id,
// and only for the monitors GET /monitors lists (not system or archived ones).
func TestMonitorsHeartbeatsAll(t *testing.T) {
	c := newServer(t)
	c.setup()
	mk := func(name string) int64 {
		m := map[string]any{}
		for k, v := range httpMonitor {
			m[k] = v
		}
		m["name"] = name
		resp, out := c.do("POST", "/api/v1/monitors", m, true)
		if resp.StatusCode != 201 && resp.StatusCode != 200 {
			t.Fatalf("monitor: %d %v", resp.StatusCode, out)
		}
		return int64(out["id"].(float64))
	}
	shown, archived := mk("shown"), mk("archived")
	if resp, out := c.do("POST", "/api/v1/monitors/"+strconv.FormatInt(archived, 10)+"/archive", nil, true); resp.StatusCode != 200 {
		t.Fatalf("archive: %d %v", resp.StatusCode, out)
	}
	sys, err := c.srv.Engine.Create(context.Background(), uptime.Config{Name: "sys", Type: "tcp", Target: "sys.invalid:80", System: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	for _, id := range []int64{shown, archived, sys.ID} {
		for i := 0; i < 5; i++ {
			if _, err := c.srv.Store.DB.Exec(`INSERT INTO heartbeats(monitor_id,t,status,latency,message) VALUES(?,?,?,?,?)`, id, now+int64(i), "up", 5, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	resp, out := c.do("GET", "/api/v1/monitors/heartbeats?limit=3", nil, false)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %v", resp.StatusCode, out)
	}
	key := func(id int64) string { return strconv.FormatInt(id, 10) }
	if list, _ := out[key(shown)].([]any); len(list) != 3 {
		t.Fatalf("monitor %d: %d checks, want 3: %v", shown, len(list), out)
	}
	if _, ok := out[key(archived)]; ok {
		t.Error("an archived monitor is not in the list, so not here")
	}
	if _, ok := out[key(sys.ID)]; ok {
		t.Error("a system monitor is not in the list, so not here")
	}
	_, out = c.do("GET", "/api/v1/monitors/heartbeats?limit=3&archived=1&all=1", nil, false)
	if _, ok := out[key(archived)]; !ok {
		t.Error("?archived=1 must include the archived monitor")
	}
	if _, ok := out[key(sys.ID)]; !ok {
		t.Error("?all=1 must include the system monitor")
	}
}

// Approved from ntfy while a person rejects it on the web: the review item
// closes as what really happened (approved), not as the losing «reject».
func TestReviewRejectAfterNtfyApprovedKeepsApproved(t *testing.T) {
	c, _, _ := newFleetServer(t)
	c.setup()
	tok := c.newKey("hermes", []string{"read", "destructive"}, false)
	id := newService(t, c, "Jellyfin")
	_, out := c.bearer(tok, "DELETE", fmt.Sprintf("/api/v1/services/%d", id), nil)
	apID := int64(out["approval"].(map[string]any)["id"].(float64))
	var rid int64
	c.srv.Store.DB.QueryRow(`SELECT review_id FROM approvals WHERE id=?`, apID).Scan(&rid)
	// ntfy won: the approval is decided, its item is still open (it was claimed).
	c.srv.Store.DB.Exec(`UPDATE approvals SET status='approved', decided_by='ntfy' WHERE id=?`, apID)
	if resp, _ := c.do("POST", fmt.Sprintf("/api/v1/review/%d/reject", rid), nil, true); resp.StatusCode != 409 {
		t.Fatalf("reject of a decided approval: %d", resp.StatusCode)
	}
	var state, by string
	c.srv.Store.DB.QueryRow(`SELECT state, decided_by FROM review_items WHERE id=?`, rid).Scan(&state, &by)
	if state != "approved" || by != "ntfy" {
		t.Fatalf("review item closed as %s by %s", state, by)
	}
	var n int
	c.srv.Store.DB.QueryRow(`SELECT count(*) FROM audit WHERE action='review.reject'`).Scan(&n)
	if n != 0 {
		t.Fatal("the web's losing reject was audited as a decision")
	}
}
