package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
)

// assistant uses the tools over the real API, as the person of the session.
type assistant struct {
	c   *client
	mcp *mcp.Server
	who caller.Caller
}

func newAssistant(c *client) assistant {
	return assistant{c, &mcp.Server{Doer: c.srv}, caller.Caller{Kind: "user", Name: "sam", Actor: "sam", UserID: 1, Via: "chat", Unasked: true,
		Scopes: []string{"read", "logs", "restart", "update", "destructive", "admin"}}}
}

func (a assistant) raw(name string, args map[string]any) mcp.Result {
	a.c.t.Helper()
	b, _ := json.Marshal(args) // numbers as a client sends them
	args = nil
	json.Unmarshal(b, &args)
	res, err := a.mcp.Invoke(context.Background(), a.who, name, args)
	if err != nil {
		a.c.t.Fatalf("%s: %v", name, err)
	}
	return res
}

func (a assistant) do(name string, args map[string]any) map[string]any {
	a.c.t.Helper()
	res := a.raw(name, args)
	if res.IsError {
		a.c.t.Fatalf("%s %v: %s", name, args, res.Text)
	}
	return res.Structured
}

func (a assistant) list(name string, args map[string]any) (out []map[string]any) {
	a.c.t.Helper()
	items, _ := a.do(name, args)["items"].([]any)
	for _, it := range items {
		out = append(out, it.(map[string]any))
	}
	return out
}

func (a assistant) inCase(said, name string, args map[string]any) bool {
	b, _ := json.Marshal(args)
	args = nil
	json.Unmarshal(b, &args)
	v := a.mcp.Judge(context.Background(), a.who, name, args, mcp.Case{Said: []string{said}})
	return v.Class == mcp.Reversible && v.InCase
}

// "The Library monitor is lost": from the name alone to having it back.
func TestLostMonitorIsFoundAndRecovered(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	id := a.do("create_monitor", map[string]any{"name": "Library", "type": "http", "target": "https://library.example.com"})["id"]
	a.do("set_monitor_state", map[string]any{"monitorId": id, "action": "archive"})

	res := a.raw("list_monitors", map[string]any{"query": "library"})
	if !strings.Contains(res.Text, "1 archived monitor (list_monitors state=archived)") {
		t.Fatalf("the empty list does not say where it is: %s", res.Text)
	}
	found := a.list("list_monitors", map[string]any{"query": "library", "state": "archived"})
	if len(found) != 1 || found[0]["id"] != id {
		t.Fatalf("archived: %v", found)
	}
	back := map[string]any{"monitorId": found[0]["id"], "action": "recover"}
	if !a.inCase("the Library monitor is lost", "set_monitor_state", back) {
		t.Fatal("recovering what the person named should not need a card")
	}
	a.do("set_monitor_state", back)
	if got := a.list("list_monitors", map[string]any{"query": "library"}); len(got) != 1 {
		t.Fatalf("it is not back: %v", got)
	}
	who := a.list("list_audit", map[string]any{"target": fmt.Sprintf("monitor:%v", id)})
	if len(who) != 3 || who[0]["action"] != "monitor.unarchive" || !strings.Contains(who[0]["actor"].(string), "sam") {
		t.Fatalf("audit: %v", who)
	}
}

func TestMonitorTools(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	id := a.do("create_monitor", map[string]any{"name": "Router", "type": "ping", "target": "192.0.2.1", "retries": 5})["id"]
	m := a.do("get_monitor", map[string]any{"monitorId": id})
	if m["retries"] != 5.0 || m["type"] != "ping" || m["notify"] != true {
		t.Fatalf("created: %v", m)
	}
	m = a.do("edit_monitor", map[string]any{"monitorId": id, "target": "192.0.2.2", "notify": false})
	if m["target"] != "192.0.2.2" || m["notify"] != false || m["retries"] != 5.0 || m["name"] != "Router" {
		t.Fatalf("edited: %v", m)
	}
	if got := a.list("list_monitors", map[string]any{"query": "192.0.2.2"}); len(got) != 1 {
		t.Fatalf("by address: %v", got)
	}
	a.do("set_monitor_state", map[string]any{"monitorId": id, "action": "pause"})
	if p, on := a.list("list_monitors", map[string]any{"state": "paused"}), a.list("list_monitors", map[string]any{"state": "active"}); len(p) != 1 || len(on) != 0 {
		t.Fatalf("paused %v, active %v", p, on)
	}
	a.do("set_monitor_state", map[string]any{"monitorId": id, "action": "resume"})
	if a.do("get_monitor", map[string]any{"monitorId": id})["paused"] != false {
		t.Fatal("still paused")
	}
	a.do("check_monitor", map[string]any{"monitorId": id})
	if hb := a.list("monitor_history", map[string]any{"monitorId": id}); len(hb) == 0 || hb[0]["status"] == nil {
		t.Fatalf("latest: %v", hb)
	}
	if h := a.do("monitor_history", map[string]any{"monitorId": id, "range": "7d"}); h["items"] != nil {
		t.Fatalf("7d: %v", h)
	}
	for name, args := range map[string]map[string]any{
		"get_monitor":       {"monitorId": 99},
		"monitor_history":   {"monitorId": 99},
		"set_monitor_state": {"monitorId": 99, "action": "pause"},
		"create_monitor":    {"name": "Wiki", "type": "http"},
	} {
		if res := a.raw(name, args); !res.IsError || strings.Contains(res.Text, "Error 500") {
			t.Errorf("%s: %s", name, res.Text)
		}
	}
	if resp, out := c.do("GET", "/api/v1/monitors?state=lost", nil, true); resp.StatusCode != 400 || out["error"] != "invalid_state" {
		t.Errorf("unknown state: %d %v", resp.StatusCode, out)
	}
}

func TestServiceTools(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	s := a.do("create_service", map[string]any{"name": "Recipes", "url": "https://recipes.example.com", "createMonitor": true})
	id, mon := s["id"], s["monitorId"]
	if mon == nil {
		t.Fatalf("no monitor: %v", s)
	}
	if s = a.do("edit_service", map[string]any{"serviceId": id, "group": "Kitchen"}); s["group"] != "Kitchen" || s["url"] != "https://recipes.example.com" || s["monitorId"] != mon {
		t.Fatalf("edited: %v", s)
	}
	a.do("set_service_state", map[string]any{"serviceId": id, "action": "archive"})
	if res := a.raw("list_services", map[string]any{"query": "recipes"}); !strings.Contains(res.Text, "1 archived service (list_services archived=true)") {
		t.Fatalf("hint: %s", res.Text)
	}
	if got := a.list("list_services", map[string]any{"query": "recipes", "archived": true}); len(got) != 1 || got[0]["id"] != id {
		t.Fatalf("archived: %v", got)
	}
	a.do("set_service_state", map[string]any{"serviceId": id, "action": "recover"})
	if a.list("list_services", nil)[0]["archived"] != false || a.do("get_monitor", map[string]any{"monitorId": mon})["archivedAt"] != nil {
		t.Fatal("not recovered with its monitor")
	}

	for _, n := range []string{"Wiki", "Notes"} {
		if _, err := c.srv.Store.DB.Exec(`INSERT INTO discovered(name,url,grp,icon,source,source_ref,image,ports,first_seen,last_seen,check_url,protected,unit,container)
			VALUES(?,?,'','','proxy',?,'','[]',1,unixepoch()*1000,'',0,'','')`, n, "https://"+strings.ToLower(n)+".home.arpa", n); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range a.list("list_discovered", nil) {
		act := map[string]any{"discoveredId": d["id"], "action": "accept", "createMonitor": false}
		if d["name"] == "Notes" {
			act = map[string]any{"discoveredId": d["id"], "action": "dismiss"}
		}
		a.do("decide_discovered", act)
	}
	if got := a.list("list_services", map[string]any{"query": "wiki"}); len(got) != 1 || got[0]["monitorId"] != nil {
		t.Fatalf("accepted: %v", got)
	}
	if res := a.raw("list_discovered", nil); !strings.Contains(res.Text, "Nothing waits here") {
		t.Fatalf("discovered: %s", res.Text)
	}
	if res := a.raw("scan_services", nil); res.IsError {
		t.Fatalf("scan: %s", res.Text)
	}
}

// A container whose monitor a person removed: found by its name, watched again,
// and the undo leaves it as it was.
func TestIgnoredContainerIsFoundAndWatchedAgain(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	a := newAssistant(c)
	ctx := context.Background()
	seen := func() {
		c.srv.Fleet.SetContainers(ctx, local, []agentproto.Container{{Name: "web", Image: "nginx", State: "running"}, {Name: "grafana", Image: "grafana", State: "running"}})
	}
	watched := func() []map[string]any { return a.list("list_monitors", map[string]any{"query": "grafana"}) }
	seen()
	mon := watched()
	if len(mon) != 1 {
		t.Fatalf("setup: %v", mon)
	}
	ref := fmt.Sprintf("%d:grafana", local)
	data, _ := json.Marshal(map[string]any{"items": []map[string]any{{"ref": ref, "monitorId": mon[0]["id"]}}})
	if err := c.srv.Fleet.ForgetContainers(ctx, data); err != nil {
		t.Fatal(err)
	}
	seen()
	if res := a.raw("list_monitors", map[string]any{"query": "grafana"}); !strings.Contains(res.Text, "1 ignored (list_ignored)") {
		t.Fatalf("hint: %s", res.Text)
	}
	got := a.list("list_ignored", map[string]any{"query": "grafana"})
	if len(got) != 1 || got[0]["ref"] != ref || got[0]["name"] != "grafana" || got[0]["machine"] == "" {
		t.Fatalf("ignored: %v", got)
	}
	stop := map[string]any{"kind": got[0]["kind"], "ref": got[0]["ref"]}
	if !a.inCase("why does grafana have no monitor?", "stop_ignoring", stop) {
		t.Fatal("it was named: no card needed")
	}
	a.do("stop_ignoring", stop)
	seen()
	if len(watched()) != 1 || len(a.list("list_ignored", nil)) != 0 {
		t.Fatalf("watched %v", watched())
	}
	if res := a.raw("stop_ignoring", stop); !res.IsError || !strings.Contains(res.Text, "ignored list") {
		t.Fatalf("again: %s", res.Text)
	}

	e := a.list("list_audit", map[string]any{"action": "ignored.stop"})
	if len(e) != 1 || e[0]["undoable"] != true {
		t.Fatalf("audit: %v", e)
	}
	a.do("undo_change", map[string]any{"auditId": e[0]["id"]})
	seen()
	if len(watched()) != 0 || len(a.list("list_ignored", nil)) != 1 {
		t.Fatalf("undone: %v", watched())
	}
}

func TestIgnoredServiceAndThreshold(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	a := newAssistant(c)
	ctx := context.Background()
	db := c.srv.Store.DB
	if _, err := db.Exec(`INSERT INTO discovered(name,url,grp,icon,source,source_ref,image,ports,first_seen,last_seen,check_url,protected,unit,container)
		VALUES('Wiki','https://wiki.home.arpa','','','proxy','wiki.home.arpa','','[]',1,unixepoch()*1000,'',0,'','')`); err != nil {
		t.Fatal(err)
	}
	c.srv.AutoIncorporate(ctx)
	svc := a.list("list_services", nil)
	mon := int64(a.list("list_monitors", map[string]any{"query": "wiki"})[0]["id"].(float64))
	data, _ := json.Marshal(map[string]any{"items": []autoItem{{Ref: "proxy:wiki.home.arpa", DiscoveredID: 1, ServiceID: int64(svc[0]["id"].(float64)), MonitorIDs: []int64{mon}}}})
	if err := c.srv.forgetServices(ctx, data); err != nil {
		t.Fatal(err)
	}
	db.Exec(`INSERT INTO ignored(resource,ref,at) VALUES('threshold',?,2),('machine','fp',3),('provider','docker',4)`, fmt.Sprintf("%d:disk:/mnt/a:b:warning", local))

	var th, sv map[string]any
	list := a.list("list_ignored", nil)
	for _, it := range list {
		switch it["kind"] {
		case "threshold":
			th = it
		case "service":
			sv = it
		}
	}
	if len(list) != 2 || th == nil || sv == nil || th["target"] != "/mnt/a:b" || th["metric"] != "disk" || sv["name"] != "Wiki" {
		t.Fatalf("ignored: %v", list)
	}
	a.do("stop_ignoring", map[string]any{"kind": "service", "ref": sv["ref"]})
	c.srv.AutoIncorporate(ctx)
	if got := a.list("list_services", map[string]any{"query": "wiki"}); len(got) != 1 {
		t.Fatalf("it is not back: %v", got)
	}
	if got := a.list("list_monitors", map[string]any{"query": "wiki"}); len(got) != 1 {
		t.Fatalf("back without its monitor: %v", got)
	}
	e := a.list("list_audit", map[string]any{"action": "ignored"})
	a.do("undo_change", map[string]any{"auditId": e[0]["id"]})
	c.srv.AutoIncorporate(ctx)
	if got := a.list("list_monitors", map[string]any{"query": "wiki", "state": "any"}); len(got) != 0 || len(a.list("list_services", nil)) != 0 || len(a.list("list_ignored", nil)) != 2 {
		t.Fatalf("undone: %v", got)
	}
}

func TestAuditToolsFilterAndUndo(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	id := a.do("create_monitor", map[string]any{"name": "Router", "type": "ping", "target": "192.0.2.1"})["id"]
	a.do("create_monitor", map[string]any{"name": "Printer 100%", "type": "ping", "target": "192.0.2.3"})
	a.do("edit_monitor", map[string]any{"monitorId": id, "name": "Gateway"})
	for what, x := range map[string]struct {
		args map[string]any
		n    int
	}{
		"one thing":        {map[string]any{"target": fmt.Sprintf("monitor:%v", id)}, 2},
		"a kind":           {map[string]any{"target": "monitor"}, 3},
		"part of a kind":   {map[string]any{"target": "mon"}, 0},
		"an action":        {map[string]any{"action": "monitor.create"}, 2},
		"all its actions":  {map[string]any{"action": "monitor"}, 3},
		"a text as it is":  {map[string]any{"query": "100%"}, 1},
		"both":             {map[string]any{"action": "monitor.create", "query": "router"}, 1},
		"before all of it": {map[string]any{"target": "monitor", "until": "2020-01-31"}, 0},
		"since long ago":   {map[string]any{"target": "monitor", "since": "2020-01-31T18:00:00Z"}, 3},
		"the first":        {map[string]any{"target": "monitor", "limit": 1}, 1},
	} {
		if got := a.list("list_audit", x.args); len(got) != x.n {
			t.Errorf("%s: %d entries, want %d", what, len(got), x.n)
		}
	}
	if res := a.raw("list_audit", map[string]any{"since": "yesterday"}); !res.IsError || !strings.Contains(res.Text, "2026-01-31") {
		t.Errorf("bad date: %s", res.Text)
	}

	edit := a.list("list_audit", map[string]any{"action": "monitor.update"})[0]
	undo := map[string]any{"auditId": edit["id"]}
	if !a.inCase("Gateway was called Router", "undo_change", undo) {
		t.Error("undoing an edit of what was named should not need a card")
	}
	// Neither a key nor an agent undoes, by the tool or by the route.
	path := fmt.Sprintf("/api/v1/audit/%v/undo", edit["id"])
	for _, who := range []caller.Caller{{Kind: "apikey", Name: "bot", Actor: "key:bot", Scopes: a.who.Scopes}, caller.Agent("watchdog", a.who.Scopes...), caller.System(a.who.Scopes...)} {
		if st, _, err := c.srv.Do(context.Background(), who, "POST", path, map[string]any{}, nil); err == nil && st != 403 {
			t.Errorf("%s undid it: %d", who.Kind, st)
		}
	}
	a.do("undo_change", undo)
	if m := a.do("get_monitor", map[string]any{"monitorId": id}); m["name"] != "Router" {
		t.Fatalf("not undone: %v", m)
	}
	for what, n := range map[string]any{"twice": edit["id"], "unknown": 9999} {
		if res := a.raw("undo_change", map[string]any{"auditId": n}); !res.IsError || strings.Contains(res.Text, "sql:") {
			t.Errorf("%s: %s", what, res.Text)
		}
	}
}

// The machine's name is asked of the fleet, which reads the monitors' uptimes
// again: with the ignored rows still open, that needs a second connection.
func TestIgnoredNeedsOneConnection(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.DB.Exec(`INSERT INTO ignored(resource,ref,at) VALUES('container','1:web',1)`); err != nil {
		t.Fatal(err)
	}
	s := &Server{Store: st, Fleet: &fleet.Fleet{DB: st.DB, Engine: &uptime.Engine{DB: st.DB}}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	list, err := s.ignored(ctx)
	if err != nil || ctx.Err() != nil || len(list) != 1 || list[0].Name != "web" {
		t.Fatalf("ignored: %+v %v %v", list, err, ctx.Err())
	}
}
