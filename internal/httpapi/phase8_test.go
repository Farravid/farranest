package httpapi

import (
	"context"
	"strconv"
	"sync"
	"testing"

	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/review"
)

func monitorIDs(c *client, path string) map[int64]map[string]any {
	c.t.Helper()
	code, list := c.doList("GET", path)
	if code != 200 {
		c.t.Fatalf("GET %s: %d", path, code)
	}
	out := map[int64]map[string]any{}
	for _, m := range list {
		out[int64(m["id"].(float64))] = m
	}
	return out
}

func newMonitor(t *testing.T, c *client, body map[string]any) int64 {
	t.Helper()
	resp, out := c.do("POST", "/api/v1/monitors", body, true)
	if resp.StatusCode != 201 {
		t.Fatalf("create monitor: %d %v", resp.StatusCode, out)
	}
	return int64(out["id"].(float64))
}

func id64(id int64) string { return strconv.FormatInt(id, 10) }

// lastAudit returns the newest audit entry with that action.
func lastAudit(t *testing.T, c *client, action string) map[string]any {
	t.Helper()
	_, entries := c.doList("GET", "/api/v1/audit?limit=50")
	for _, e := range entries {
		if e["action"] == action {
			return e
		}
	}
	t.Fatalf("no audit entry %s: %v", action, entries)
	return nil
}

func undoAudit(t *testing.T, c *client, e map[string]any) {
	t.Helper()
	if e["undoable"] != true {
		t.Fatalf("entry not undoable: %v", e)
	}
	if resp, out := c.do("POST", "/api/v1/audit/"+itoa(int(e["id"].(float64)))+"/undo", nil, true); resp.StatusCode != 204 {
		t.Fatalf("undo %v: %d %v", e["action"], resp.StatusCode, out)
	}
}

func TestMonitorArchiveHiddenAuditedAndUndone(t *testing.T) {
	c := newServer(t)
	c.setup()
	id := newMonitor(t, c, httpMonitor)

	read := c.newKey("lector", []string{"read"}, false)
	if code, out := c.bearer(read, "POST", "/api/v1/monitors/"+id64(id)+"/archive", nil); code != 403 || out["required"] != "admin" {
		t.Fatalf("read key archiving: %d %v", code, out)
	}

	resp, out := c.do("POST", "/api/v1/monitors/"+id64(id)+"/archive", nil, true)
	if resp.StatusCode != 200 || out["archivedAt"] == nil {
		t.Fatalf("archive: %d %v", resp.StatusCode, out)
	}
	if _, ok := monitorIDs(c, "/api/v1/monitors")[id]; ok {
		t.Fatal("an archived monitor must be hidden from /monitors")
	}
	m, ok := monitorIDs(c, "/api/v1/monitors?archived=1")[id]
	if !ok || m["archivedAt"] == nil {
		t.Fatalf("?archived=1 must list it with archivedAt: %v", m)
	}
	if v, _ := c.srv.Engine.View(id); v.ArchivedAt == nil {
		t.Fatal("engine view not archived")
	}
	// Archiving twice changes nothing and writes no second entry.
	first := lastAudit(t, c, "monitor.archive")
	c.do("POST", "/api/v1/monitors/"+id64(id)+"/archive", nil, true)
	if again := lastAudit(t, c, "monitor.archive"); again["id"] != first["id"] {
		t.Fatalf("second archive recorded again: %v", again)
	}
	if resp, out := c.do("POST", "/api/v1/monitors/"+id64(id)+"/check", nil, true); resp.StatusCode != 400 || out["error"] != "archived" {
		t.Fatalf("checking an archived monitor must be refused: %d %v", resp.StatusCode, out)
	}

	// Undo brings it back.
	undoAudit(t, c, first)
	m, ok = monitorIDs(c, "/api/v1/monitors")[id]
	if !ok || m["archivedAt"] != nil {
		t.Fatalf("after undo: %v", m)
	}

	// Archive and unarchive by route.
	c.do("POST", "/api/v1/monitors/"+id64(id)+"/archive", nil, true)
	resp, out = c.do("POST", "/api/v1/monitors/"+id64(id)+"/unarchive", nil, true)
	if resp.StatusCode != 200 || out["archivedAt"] != nil {
		t.Fatalf("unarchive: %d %v", resp.StatusCode, out)
	}
	if _, ok := monitorIDs(c, "/api/v1/monitors")[id]; !ok {
		t.Fatal("unarchived monitor must be listed again")
	}
	if e := lastAudit(t, c, "monitor.unarchive"); e["undoable"] != true {
		t.Fatalf("unarchive audit: %v", e)
	}
	if code, _ := c.bearer(read, "POST", "/api/v1/monitors/"+id64(id)+"/unarchive", nil); code != 403 {
		t.Fatalf("read key unarchiving: %d", code)
	}
	if resp, _ := c.do("POST", "/api/v1/monitors/999/archive", nil, true); resp.StatusCode != 404 {
		t.Fatalf("unknown monitor: %d", resp.StatusCode)
	}
}

func TestServiceArchiveCascadesAndRestoresOnlyItsMonitors(t *testing.T) {
	c := newServer(t)
	c.setup()
	resp, svc := c.do("POST", "/api/v1/services", map[string]any{"name": "Grafana", "url": "https://grafana.home.arpa", "createMonitor": true}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("service: %d %v", resp.StatusCode, svc)
	}
	sid := int64(svc["id"].(float64))
	m1 := int64(svc["monitorId"].(float64))
	m2 := newMonitor(t, c, map[string]any{"name": "Grafana API", "type": "http", "target": "http://grafana.invalid/api/health", "serviceId": sid})
	// Archived on its own before the service: must stay archived afterwards.
	m3 := newMonitor(t, c, map[string]any{"name": "Grafana TCP", "type": "tcp", "target": "grafana.invalid:3000", "serviceId": sid})
	other := newMonitor(t, c, httpMonitor)
	if resp, _ := c.do("POST", "/api/v1/monitors/"+id64(m3)+"/archive", nil, true); resp.StatusCode != 200 {
		t.Fatalf("archive m3: %d", resp.StatusCode)
	}

	read := c.newKey("lector", []string{"read"}, false)
	if code, out := c.bearer(read, "POST", "/api/v1/services/"+id64(sid)+"/archive", nil); code != 403 || out["required"] != "admin" {
		t.Fatalf("read key archiving a service: %d %v", code, out)
	}

	archived := func(id int64) bool {
		t.Helper()
		v, ok := c.srv.Engine.View(id)
		if !ok {
			t.Fatalf("monitor %d gone", id)
		}
		return v.ArchivedAt != nil
	}
	wantArchived := func(stage string, want map[int64]bool) {
		t.Helper()
		listed := monitorIDs(c, "/api/v1/monitors")
		for id, w := range want {
			if archived(id) != w {
				t.Errorf("%s: monitor %d archived=%v, want %v", stage, id, !w, w)
			}
			if _, ok := listed[id]; ok == w {
				t.Errorf("%s: monitor %d listed=%v with archived=%v", stage, id, ok, w)
			}
		}
	}

	resp, out := c.do("POST", "/api/v1/services/"+id64(sid)+"/archive", nil, true)
	if resp.StatusCode != 200 || out["archived"] != true {
		t.Fatalf("archive service: %d %v", resp.StatusCode, out)
	}
	wantArchived("archived", map[int64]bool{m1: true, m2: true, m3: true, other: false})
	if serviceExists(c, sid) {
		t.Fatal("an archived service must be hidden from /services")
	}
	_, all := c.doList("GET", "/api/v1/services?archived=1")
	found := false
	for _, s := range all {
		if int64(s["id"].(float64)) == sid {
			found = s["archived"] == true
		}
	}
	if !found {
		t.Fatalf("?archived=1 must list it as archived: %v", all)
	}

	// Undo the archive from the audit log.
	undoAudit(t, c, lastAudit(t, c, "service.archive"))
	wantArchived("undo", map[int64]bool{m1: false, m2: false, m3: true, other: false})
	if !serviceExists(c, sid) {
		t.Fatal("undo must bring the service back")
	}

	// Again, by route both ways.
	c.do("POST", "/api/v1/services/"+id64(sid)+"/archive", nil, true)
	wantArchived("archived again", map[int64]bool{m1: true, m2: true, m3: true, other: false})
	resp, out = c.do("POST", "/api/v1/services/"+id64(sid)+"/unarchive", nil, true)
	if resp.StatusCode != 200 || out["archived"] != false {
		t.Fatalf("unarchive service: %d %v", resp.StatusCode, out)
	}
	wantArchived("unarchived", map[int64]bool{m1: false, m2: false, m3: true, other: false})
	if !serviceExists(c, sid) {
		t.Fatal("unarchived service must be listed")
	}
	// Undoing the unarchive archives it again.
	undoAudit(t, c, lastAudit(t, c, "service.unarchive"))
	wantArchived("undo unarchive", map[int64]bool{m1: true, m2: true, m3: true, other: false})
	if serviceExists(c, sid) {
		t.Fatal("undoing the unarchive must hide the service again")
	}
	if resp, _ := c.do("POST", "/api/v1/services/999/archive", nil, true); resp.StatusCode != 404 {
		t.Fatalf("unknown service: %d", resp.StatusCode)
	}
}

// fakeGate answers every Decide with mode and records the calls.
type fakeGate struct {
	mu      sync.Mutex
	mode    pilotgate.Mode
	next    int64
	decided []pilotgate.Request
	done    map[int64]error
}

func (g *fakeGate) Decide(_ context.Context, r pilotgate.Request) pilotgate.Decision {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.decided = append(g.decided, r)
	d := pilotgate.Decision{Mode: g.mode}
	if g.mode != pilotgate.Never {
		g.next++
		d.ID = 100 + g.next
	}
	return d
}

func (g *fakeGate) Done(_ context.Context, id int64, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.done == nil {
		g.done = map[int64]error{}
	}
	g.done[id] = err
}

func TestAutoIncorporateAsksThePilot(t *testing.T) {
	cases := []struct {
		name         string
		gate         *fakeGate
		incorporated bool
	}{
		{"auto", &fakeGate{mode: pilotgate.Auto}, true},
		{"ask", &fakeGate{mode: pilotgate.Ask}, false},
		{"never", &fakeGate{mode: pilotgate.Never}, false},
		{"no pilot", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newServerWith(t, func(ctx context.Context, s *Server) {
				s.Review = review.New(s.Store.DB, s.Hub)
				if tc.gate != nil {
					s.Pilot = tc.gate
				}
			})
			c.setup()
			ctx := context.Background()
			if _, err := c.srv.Store.DB.ExecContext(ctx, `INSERT INTO discovered(name,url,grp,icon,source,source_ref,image,ports,first_seen,last_seen,check_url,protected,unit,container) VALUES('Wiki','https://wiki.home.arpa','','','proxy','wiki.home.arpa','','[]',1,unixepoch()*1000,'',0,'','')`); err != nil {
				t.Fatal(err)
			}
			_, pending := c.doList("GET", "/api/v1/discovered")
			if len(pending) != 1 {
				t.Fatalf("discovered: %v", pending)
			}
			did := int64(pending[0]["id"].(float64))

			c.srv.AutoIncorporate(ctx)

			_, svcs := c.doList("GET", "/api/v1/services")
			_, pending = c.doList("GET", "/api/v1/discovered")
			if tc.incorporated {
				if len(svcs) != 1 || svcs[0]["name"] != "Wiki" || svcs[0]["monitorId"] == nil {
					t.Fatalf("services: %v", svcs)
				}
				if len(pending) != 0 {
					t.Fatalf("still pending: %v", pending)
				}
			} else {
				if len(svcs) != 0 {
					t.Fatalf("nothing must be incorporated: %v", svcs)
				}
				if len(pending) != 1 || int64(pending[0]["id"].(float64)) != did {
					t.Fatalf("must stay pending in Detected: %v", pending)
				}
			}
			g := tc.gate
			if g == nil {
				return
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if len(g.decided) != 1 || g.decided[0].Action != pilotgate.ServicesAccept || g.decided[0].Target != "discovered:"+id64(did) {
				t.Fatalf("decide: %+v", g.decided)
			}
			if tc.incorporated {
				err, ok := g.done[101]
				if !ok || err != nil || len(g.done) != 1 {
					t.Fatalf("Done(101, nil) expected: %v", g.done)
				}
				if e := lastAudit(t, c, "service.incorporate"); e["actor"] != "pilot" {
					t.Errorf("incorporated by: %v", e["actor"])
				}
			} else if len(g.done) != 0 {
				t.Fatalf("Done must not be called: %v", g.done)
			}
		})
	}
}

// A new card needs an address to open; one from before that rule, with none,
// can still be edited.
func TestServiceNeedsAnAddressWhenCreated(t *testing.T) {
	c := newServer(t)
	c.setup()
	if resp, out := c.do("POST", "/api/v1/services", map[string]any{"name": "Grafana", "url": ""}, true); resp.StatusCode != 400 || out["error"] != "invalid_url" {
		t.Fatalf("empty address: %d %v", resp.StatusCode, out)
	}
	if resp, _ := c.do("POST", "/api/v1/services", map[string]any{"name": "Grafana"}, true); resp.StatusCode != 400 {
		t.Fatalf("no address: %d", resp.StatusCode)
	}
	id, err := c.srv.saveService(context.Background(), &serviceRow{Name: "Old card", Source: "manual", Icon: "old"})
	if err != nil {
		t.Fatal(err)
	}
	if resp, out := c.do("PATCH", "/api/v1/services/"+id64(id), map[string]any{"name": "Renamed"}, true); resp.StatusCode != 200 || out["name"] != "Renamed" {
		t.Fatalf("editing a card without address: %d %v", resp.StatusCode, out)
	}
	if resp, _ := c.do("PATCH", "/api/v1/services/"+id64(id), map[string]any{"url": "ftp://x"}, true); resp.StatusCode != 400 {
		t.Fatalf("a bad address is still refused: %d", resp.StatusCode)
	}
}
