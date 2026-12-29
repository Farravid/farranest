package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/l10n"
)

// keyCall is an API key's request with extra headers; it returns the status.
func (c *client) keyCall(token, method, path string, body any, headers map[string]string) int {
	c.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, c.base+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// containerIncident opens an incident on the "web" container's own monitor.
func containerIncident(t *testing.T, c *client, local int64) (monitor, incident int64) {
	t.Helper()
	for _, ct := range c.srv.Fleet.Containers(local) {
		if ct.Name == "web" && ct.MonitorID != nil {
			monitor = *ct.MonitorID
		}
	}
	if monitor == 0 {
		t.Fatal("setup: the web container has no monitor")
	}
	res, err := c.srv.Store.DB.Exec(`INSERT INTO incidents(monitor_id,status,started_at,cause,message) VALUES(?,?,?,?,?)`, monitor, "down", time.Now().UnixMilli(), "check", "down")
	if err != nil {
		t.Fatal(err)
	}
	incident, _ = res.LastInsertId()
	return monitor, incident
}

// the restart runbook opens a maintenance window and then restarts: two acting calls,
// one attempt. Three runs fit in the 3 attempts; the fourth is refused.
func TestRunbookRunIsOneAttempt(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	c.srv.after = func(time.Duration, func()) {}
	tok := c.newKey("hermes", []string{"read", "restart"}, false)
	mon, inc := containerIncident(t, c, local)
	runs := 0
	run := func() (maint, restart int) {
		// The second run was approved by a person: its actor carries that.
		actor := "key:hermes"
		if runs++; runs == 2 {
			actor = "key:hermes, approved by admin"
		}
		res, err := c.srv.Store.DB.Exec(`INSERT INTO runbook_runs(runbook_id,runbook_name,actor,actor_kind,incident_id,status,started_at) VALUES('restart','Restart web',?,'apikey',?,'running',?)`, actor, inc, time.Now().UnixMilli())
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		h := map[string]string{"X-Farranest-Incident": strconv.FormatInt(inc, 10), "X-Farranest-Runbook-Run": strconv.FormatInt(id, 10)}
		now := time.Now()
		maint = c.keyCall(tok, "POST", "/api/v1/maintenance", map[string]any{"name": "Runbook", "monitorIds": []int64{mon}, "startsAt": now, "endsAt": now.Add(3 * time.Minute), "recurrence": "none"}, h)
		restart = c.keyCall(tok, "POST", fmt.Sprintf("/api/v1/containers/%d:web/restart", local), map[string]any{}, h)
		return
	}
	for i := 1; i <= 3; i++ {
		if m, r := run(); m != 201 && m != 200 || r != 200 {
			t.Fatalf("run %d: maintenance %d, restart %d", i, m, r)
		}
	}
	if m, _ := run(); m != 429 {
		t.Fatalf("a 4th run must be refused at its first step, got %d", m)
	}
}

// What was tried reads as a person would say it, on the incident and in the
// notice: not the first step of a runbook, not the address of the API.
func TestAttemptsAreNamedForPeople(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	c.srv.after = func(time.Duration, func()) {}
	_, inc := containerIncident(t, c, local)
	res, err := c.srv.Store.DB.Exec(`INSERT INTO runbook_runs(runbook_id,runbook_name,actor,actor_kind,status,started_at,steps) VALUES('restart','Restart a container','system','system','running',1,?)`,
		`[{"index":0,"type":"maintenance","summary":"Open a 3 min maintenance window for web"},{"index":1,"type":"container","summary":"Restart container web on atlas"}]`)
	if err != nil {
		t.Fatal(err)
	}
	run, _ := res.LastInsertId()
	machine := c.srv.Fleet.Machines()[0].Name
	for _, x := range []struct {
		op, body string
		run      any
		path     map[string]string
		want     string
	}{
		{"maintenanceCreate", "", run, nil, "Restart container web on atlas"},
		{"containerAction", "", nil, map[string]string{"action": "restart"}, "Restart container web on " + machine},
		{"containerFileEdit", `{"path":"/srv/web/compose.yaml"}`, nil, nil, "Change the file /srv/web/compose.yaml of web on " + machine},
		{"unitRestart", "", nil, map[string]string{"unit": "nginx.service"}, "Restart the unit nginx.service"},
	} {
		r, _ := http.NewRequest("POST", "/api/v1/x", strings.NewReader(x.body))
		r.SetPathValue("id", fmt.Sprintf("%d:web", local))
		for k, v := range x.path {
			r.SetPathValue(k, v)
		}
		got := c.srv.actionName(context.Background(), Route{Method: "POST", OperationID: x.op}, r, x.run)
		if got != x.want || l10n.Translate("es", got) == got {
			t.Errorf("%s: %q, in Spanish %q", x.op, got, l10n.Translate("es", got))
		}
	}
	c.srv.Store.DB.Exec(`INSERT INTO incident_remediations(id,incident_id,actor,action,at,check_at) VALUES(99,?,'system','Restart container web on atlas',1,2)`, inc)
	c.srv.verifyRemediation(context.Background(), 99)
	var reason string
	c.srv.Store.DB.QueryRow(`SELECT reason FROM incident_escalations WHERE incident_id=?`, inc).Scan(&reason)
	if reason != "“Restart container web on atlas” by Farranest did not resolve it" {
		t.Errorf("%q", reason)
	}
}

// An API key that leaves out X-Farranest-Incident is still held to 3 attempts on
// the open incident of the container it restarts.
func TestKeyWithoutIncidentHeaderStillCapped(t *testing.T) {
	c, host, local := newFleetServer(t)
	c.setup()
	c.srv.after = func(time.Duration, func()) {}
	tok := c.newKey("hermes", []string{"read", "restart"}, false)
	_, inc := containerIncident(t, c, local)
	path := fmt.Sprintf("/api/v1/containers/%d:web/restart", local)
	for i := 1; i <= 3; i++ {
		if st := c.keyCall(tok, "POST", path, map[string]any{}, nil); st != 200 {
			t.Fatalf("restart %d: %d", i, st)
		}
	}
	before := len(host.actions)
	if st := c.keyCall(tok, "POST", path, map[string]any{}, nil); st != 429 || len(host.actions) != before {
		t.Fatalf("4th restart without the header: %d", st)
	}
	var n int
	c.srv.Store.DB.QueryRow(`SELECT count(*) FROM incident_remediations WHERE incident_id=?`, inc).Scan(&n)
	if n != 3 {
		t.Fatalf("attempts recorded on the container's incident: %d, want 3", n)
	}
}

// A key with restart could silence every alert for good (empty list = all
// monitors, a window to year 9999, weekly). It gets one bounded window over
// named monitors, as through MCP; a person can schedule any window.
func TestKeyMaintenanceIsBounded(t *testing.T) {
	c := newServer(t)
	c.setup()
	_, m := c.do("POST", "/api/v1/monitors", map[string]any{"name": "Web", "type": "http", "target": "https://web.home.arpa"}, true)
	mon := int64(m["id"].(float64))
	tok := c.newKey("hermes", []string{"read", "restart"}, false)
	now := time.Now().UTC()
	win := func(ids []int64, d time.Duration, rec string) map[string]any {
		return map[string]any{"name": "x", "monitorIds": ids, "startsAt": now, "endsAt": now.Add(d), "recurrence": rec}
	}
	for name, body := range map[string]map[string]any{
		"every monitor": win([]int64{}, time.Hour, "none"),
		"30 days":       win([]int64{mon}, 30*24*time.Hour, "none"),
		"weekly":        win([]int64{mon}, time.Hour, "weekly"),
	} {
		if st, out := c.bearer(tok, "POST", "/api/v1/maintenance", body); st != 400 {
			t.Errorf("key, %s: %d %v", name, st, out)
		}
	}
	if st, out := c.bearer(tok, "POST", "/api/v1/maintenance", win([]int64{mon}, time.Hour, "none")); st != 201 {
		t.Fatalf("key, bounded window: %d %v", st, out)
	}
	if resp, out := c.do("POST", "/api/v1/maintenance", win([]int64{}, 30*24*time.Hour, "weekly"), true); resp.StatusCode != 201 {
		t.Fatalf("a person schedules any window: %d %v", resp.StatusCode, out)
	}
}

// S43: citing a closed incident does not open a fresh count of attempts: the
// attempt goes to the open incident of the container, and parallel requests
// can't all slip under the limit.
func TestRemediationClosedIncidentStillCounts(t *testing.T) {
	c, host, local := newFleetServer(t)
	c.setup()
	c.srv.after = func(time.Duration, func()) {}
	tok := c.newKey("hermes", []string{"read", "restart"}, false)
	mon, inc := containerIncident(t, c, local)
	res, _ := c.srv.Store.DB.Exec(`INSERT INTO incidents(monitor_id,status,started_at,ended_at,cause,message) VALUES(?,?,?,?,?,?)`, mon, "down", time.Now().Add(-time.Hour).UnixMilli(), time.Now().Add(-30*time.Minute).UnixMilli(), "check", "down")
	old, _ := res.LastInsertId()
	path := fmt.Sprintf("/api/v1/containers/%d:web/restart", local)
	h := map[string]string{"X-Farranest-Incident": strconv.FormatInt(old, 10)}
	done := make(chan int, 6)
	for i := 0; i < 6; i++ {
		go func() { done <- c.keyCall(tok, "POST", path, map[string]any{}, h) }()
	}
	ok := 0
	for i := 0; i < 6; i++ {
		if <-done == 200 {
			ok++
		}
	}
	if ok != 3 || len(host.actions) != 3 {
		t.Fatalf("%d restarts went through (%d actions), want 3", ok, len(host.actions))
	}
	var n int
	c.srv.Store.DB.QueryRow(`SELECT count(*) FROM incident_remediations WHERE incident_id=?`, inc).Scan(&n)
	if n != 3 {
		t.Fatalf("attempts on the open incident: %d, want 3", n)
	}
}

// Without X-Farranest-Incident, the runbook-run header must not move the
// attempt to another incident: a run of someone else, or one that ended,
// does not count, and the container's own incident stays capped.
func TestBorrowedRunbookRunDoesNotDodgeTheCap(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	c.srv.after = func(time.Duration, func()) {}
	tok := c.newKey("hermes", []string{"read", "restart"}, false)
	mon, _ := containerIncident(t, c, local)
	path := fmt.Sprintf("/api/v1/containers/%d:web/restart", local)
	for i := 1; i <= 3; i++ {
		if st := c.keyCall(tok, "POST", path, map[string]any{}, nil); st != 200 {
			t.Fatalf("restart %d: %d", i, st)
		}
	}
	now := time.Now().UnixMilli()
	other, _ := c.srv.Store.DB.Exec(`INSERT INTO incidents(monitor_id,status,started_at,ended_at,cause,message) VALUES(?,?,?,?,?,?)`, mon, "resolved", now-60000, now-30000, "check", "old")
	otherInc, _ := other.LastInsertId()
	for name, run := range map[string][2]string{"another caller's run": {"key:other", "running"}, "an ended run of this key": {"key:hermes", "succeeded"}} {
		res, err := c.srv.Store.DB.Exec(`INSERT INTO runbook_runs(runbook_id,runbook_name,actor,actor_kind,incident_id,status,started_at) VALUES('restart','Restart web',?,'apikey',?,?,?)`, run[0], otherInc, run[1], now)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		c.srv.Store.DB.Exec(`INSERT INTO incident_remediations(incident_id,actor,action,run_id,at,check_at) VALUES(?,?,?,?,?,?)`, otherInc, run[0], "restart", id, now, now)
		if st := c.keyCall(tok, "POST", path, map[string]any{}, map[string]string{"X-Farranest-Runbook-Run": strconv.FormatInt(id, 10)}); st != 429 {
			t.Errorf("%s: 4th restart got %d, want 429", name, st)
		}
	}
}

// A restart on another machine is not an attempt on the hub's unit of the
// same name.
func TestUnitRestartElsewhereKeepsTheHubsAttempts(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	inc := openIncident(t, c)
	res, err := c.srv.Store.DB.Exec(`INSERT INTO services(name,source,source_ref,created_at) VALUES('Caddy','systemd','caddy.service',1)`)
	if err != nil {
		t.Fatal(err)
	}
	svc, _ := res.LastInsertId()
	if _, err := c.srv.Store.DB.Exec(`UPDATE monitors SET config=json_set(config,'$.serviceId',?) WHERE id=(SELECT monitor_id FROM incidents WHERE id=?)`, svc, inc); err != nil {
		t.Fatal(err)
	}
	tok := c.newKey("hermes", []string{"read", "restart"}, false)
	for range maxAttempts {
		c.srv.Store.DB.Exec(`INSERT INTO incident_remediations(incident_id,actor,action,at,check_at) VALUES(?,'key:hermes','x',1,2)`, inc)
	}
	restart := func(machine int64) int {
		return c.keyCall(tok, "POST", fmt.Sprintf("/api/v1/machines/%d/units/caddy.service/restart", machine), map[string]any{}, nil)
	}
	if st := restart(local); st != http.StatusTooManyRequests {
		t.Fatalf("setup: the hub's own unit is out of attempts, got %d", st)
	}
	if st := restart(local + 1000); st == http.StatusTooManyRequests {
		t.Fatal("another machine's restart was counted against the hub's incident")
	}
}
