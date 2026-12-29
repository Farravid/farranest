package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/uptime"
)

// dockerHost is a fake Docker: the shop project (web on 8080, api on
// 8081) and jellyfin (8096). A container can be removed (inspect answers 404)
// or stopped (exited).
type dockerHost struct {
	mu      sync.Mutex
	removed map[string]bool
	stopped map[string]bool
	ports   map[string]string // published port → container
}

func (d *dockerHost) set(m map[string]bool, name string, v bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m[name] = v
}

func (d *dockerHost) up(name string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.removed[name] && !d.stopped[name]
}

type notices struct {
	mu  sync.Mutex
	all []notify.Notification
}

func (n *notices) Send(x notify.Notification) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.all = append(n.all, x)
}

func (n *notices) about(ids ...int64) []notify.Notification {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []notify.Notification
	for _, x := range n.all {
		for _, id := range ids {
			if x.MonitorID == id {
				out = append(out, x)
			}
		}
	}
	return out
}

type retiredWorld struct {
	c      *client
	host   *dockerHost
	sent   *notices
	pilot  *pilot.Pilot
	offset time.Duration // the pilot's clock, ahead of the real one
}

func newRetiredWorld(t *testing.T) *retiredWorld {
	t.Helper()
	w := &retiredWorld{host: &dockerHost{removed: map[string]bool{}, stopped: map[string]bool{}, ports: map[string]string{"8080": "shop-web-1", "8081": "shop-api-1", "8096": "jellyfin"}}, sent: &notices{}}
	ctr := func(project, service, name string, port int) map[string]any {
		return map[string]any{"Id": strings.Repeat(name[:1], 16), "Names": []string{"/" + name}, "Image": service,
			"Labels": map[string]string{"com.docker.compose.project": project, "com.docker.compose.service": service},
			"Ports":  []map[string]any{{"IP": "0.0.0.0", "PrivatePort": port, "PublicPort": port, "Type": "tcp"}}}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/containers/json" {
			var list []map[string]any
			notes := map[string]any{"Id": strings.Repeat("o", 16), "Names": []string{"/repo-notes-1"}, "Image": "notes", "Labels": map[string]string{}}
			for _, c := range []map[string]any{ctr("shop", "web", "shop-web-1", 8080), ctr("shop", "api", "shop-api-1", 8081), ctr("media", "jellyfin", "jellyfin", 8096), notes} {
				w.host.mu.Lock()
				gone := w.host.removed[strings.TrimPrefix(c["Names"].([]string)[0], "/")]
				w.host.mu.Unlock()
				if !gone {
					list = append(list, c)
				}
			}
			json.NewEncoder(rw).Encode(list)
			return
		}
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/containers/"), "/json")
		w.host.mu.Lock()
		removed, stopped := w.host.removed[name], w.host.stopped[name]
		w.host.mu.Unlock()
		switch {
		case removed:
			http.Error(rw, `{"message":"No such container: `+name+`"}`, 404)
		case stopped:
			json.NewEncoder(rw).Encode(map[string]any{"Name": "/" + name, "State": map[string]any{"Status": "exited", "Running": false, "ExitCode": 137}})
		default:
			json.NewEncoder(rw).Encode(map[string]any{"Name": "/" + name, "State": map[string]any{"Status": "running", "Running": true}})
		}
	}))
	t.Cleanup(srv.Close)
	docker := dockerapi.New("tcp://" + srv.Listener.Addr().String())
	checker := uptime.NewChecker(docker)
	w.c = newServerWith(t, func(ctx context.Context, s *Server) {
		s.Review = review.New(s.Store.DB, s.Hub)
		s.Discovery.Docker = docker
		s.Cfg.ReadOnly = true // as in atlas: archiving only changes Farranest's own database
		// An engine whose own check loops never run: the test drives every check.
		s.Engine = &uptime.Engine{DB: s.Store.DB, Hub: s.Hub, Log: s.Log, PublicURL: func() string { return "" }, Notifier: w.sent}
		dead, cancel := context.WithCancel(ctx)
		if err := s.Engine.Start(dead); err != nil {
			t.Fatal(err)
		}
		cancel() // no monitors yet: every loop started from now on exits at once
		s.Engine.Probe = func(ctx context.Context, cfg uptime.Config) uptime.Observation {
			if cfg.Type == "docker" {
				return checker.DockerHealth(ctx, cfg)
			}
			port := cfg.Target[strings.LastIndexByte(cfg.Target, ':')+1:]
			if w.host.up(w.host.ports[port]) {
				return uptime.Observation{At: time.Now(), Outcome: uptime.OutcomeOK, Message: "Responde 200"}
			}
			return uptime.Observation{At: time.Now(), Outcome: uptime.OutcomeFail, NetError: true, Message: "Connection refused"}
		}
		s.Settings.Update(ctx, func(a *settings.All) error {
			a.Discovery.Docker.Enabled = true
			return nil
		})
	})
	w.c.setup()
	w.restartPilot()
	ctx := context.Background()
	w.c.srv.Discovery.Scan(ctx)
	w.c.srv.AutoIncorporate(ctx)
	for _, v := range w.c.srv.Engine.Views() {
		w.check(v.ID)
	}
	return w
}

// containersDoer answers the pilot's GET /api/v1/containers from the fake
// Docker host, as the fleet would (the test server has none), and passes
// everything else to the API.
type containersDoer struct {
	srv  *Server
	host *dockerHost
}

func (d containersDoer) Do(ctx context.Context, c caller.Caller, method, path string, body any, headers map[string]string) (int, json.RawMessage, error) {
	if method != "GET" || path != "/api/v1/containers" {
		return d.srv.Do(ctx, c, method, path, body, headers)
	}
	compose := map[string][2]string{"shop-web-1": {"shop", "web"}, "shop-api-1": {"shop", "api"}, "jellyfin": {"media", "jellyfin"}, "repo-notes-1": {},
		"batch-worker": {}, "shop-catalog-old": {}, "shop-thumbs-1": {}}
	d.host.mu.Lock()
	defer d.host.mu.Unlock()
	var list []map[string]any
	for name, cs := range compose {
		if d.host.removed[name] {
			continue
		}
		c := map[string]any{"name": name, "machineId": 1}
		if cs[0] != "" {
			c["composeProject"], c["composeService"] = cs[0], cs[1]
		}
		list = append(list, c)
	}
	b, _ := json.Marshal(list)
	return 200, b, nil
}

// restartPilot is a new pilot on the same database, as after Farranest restarts.
func (w *retiredWorld) restartPilot() {
	w.pilot = &pilot.Pilot{DB: w.c.srv.Store.DB, Doer: containersDoer{w.c.srv, w.host}, Audit: w.c.srv.Audit, Log: w.c.srv.Log, ReadOnly: true,
		Settings: runningPilot, Now: func() time.Time { return time.Now().Add(w.offset) }}
	w.pilot.Init()
}

// check is a scheduled check: those asked for by hand do not add up.
func (w *retiredWorld) check(id int64) {
	eng := w.c.srv.Engine
	cfg, _, ok := eng.Snapshot(id)
	if !ok {
		w.c.t.Fatalf("no monitor %d", id)
	}
	eng.Apply(id, eng.Probe(context.Background(), cfg))
}

// remove is docker compose down: the HTTP check is the first to notice.
func (w *retiredWorld) remove(name string, mons map[string]uptime.View) {
	w.host.set(w.host.removed, name, true)
	w.check(mons["http"].ID)
	w.check(mons["docker"].ID)
	for i := 0; i < 4; i++ {
		w.check(mons["http"].ID)
	}
}

func (w *retiredWorld) archived(name string) bool {
	_, svcs := w.c.doList("GET", "/api/v1/services?archived=1")
	for _, s := range svcs {
		if s["name"] == name {
			return s["archived"] == true
		}
	}
	w.c.t.Fatalf("no service %q", name)
	return false
}

func TestRemovedContainerIsRetiredQuietlyThenArchived(t *testing.T) {
	w := newRetiredWorld(t)
	ctx := context.Background()
	_, web := serviceMonitors(w.c, "Shop Web")
	_, jelly := serviceMonitors(w.c, "Jellyfin")

	// A container that stops is an outage, as before.
	w.host.set(w.host.stopped, "jellyfin", true)
	for i := 0; i < 3; i++ {
		w.check(jelly["docker"].ID)
		w.check(jelly["http"].ID)
	}
	if v, _ := w.c.srv.Engine.View(jelly["docker"].ID); v.Status != uptime.StatusDown || len(w.sent.about(jelly["docker"].ID)) != 1 {
		t.Fatalf("a stopped container alerts: %s %+v", v.Status, w.sent.about(jelly["docker"].ID))
	}

	// A container that no longer exists is retired, and so is its HTTP check.
	w.remove("shop-web-1", web)
	svc, web := serviceMonitors(w.c, "Shop Web")
	if web["docker"].Status != uptime.StatusRetired || web["http"].Status != uptime.StatusRetired || svc["status"] != "retired" {
		t.Fatalf("retired: %v %+v", svc["status"], web)
	}
	if got := w.sent.about(web["docker"].ID, web["http"].ID); len(got) != 0 {
		t.Fatalf("no alert for a container someone removed: %+v", got)
	}
	_, sum := w.c.do("GET", "/api/v1/uptime/summary", nil, false)
	if sum["retired"] != float64(2) {
		t.Fatalf("the summary counts them apart: %v", sum)
	}

	w.offset = time.Minute
	w.pilot.Detect(ctx)
	if w.archived("Shop Web") {
		t.Fatal("within the margin nothing is archived")
	}
	w.offset = pilot.GoneAfter + time.Minute
	w.pilot.Detect(ctx)
	if !w.archived("Shop Web") || w.archived("Jellyfin") || w.archived("Shop Api") {
		t.Fatal("past the margin the removed one is archived, and only that one")
	}
	for _, m := range web {
		if v, _ := w.c.srv.Engine.View(m.ID); v.ArchivedAt == nil {
			t.Fatalf("with its checks: %+v", v)
		}
	}
	if e := lastAudit(t, w.c, "service.archive"); e["actor"] != "system" {
		t.Fatalf("audit of the archive: %v", e)
	}
	if e := lastAudit(t, w.c, "pilot.monitors.archive"); !strings.Contains(e["summary"].(string), "shop-web-1") {
		t.Fatalf("the pilot says why: %v", e)
	}
}

// docker compose pull && docker compose up -d: removed and created again
// with the same name. Nothing happens.
func TestRecreatedContainerWithinTheMargin(t *testing.T) {
	w := newRetiredWorld(t)
	ctx := context.Background()
	_, api := serviceMonitors(w.c, "Shop Api")
	w.remove("shop-api-1", api)
	w.offset = time.Minute
	w.pilot.Detect(ctx)

	w.host.set(w.host.removed, "shop-api-1", false)
	w.check(api["docker"].ID)
	w.check(api["http"].ID)
	_, api = serviceMonitors(w.c, "Shop Api")
	if api["docker"].Status != uptime.StatusUp || api["http"].Status != uptime.StatusUp {
		t.Fatalf("back up: %+v", api)
	}
	w.offset = time.Hour
	w.pilot.Detect(ctx)
	if w.archived("Shop Api") || len(w.sent.about(api["docker"].ID, api["http"].ID)) != 0 {
		t.Fatalf("no archive and no notice: %+v", w.sent.about(api["docker"].ID, api["http"].ID))
	}
}

// After the upgrade: containers removed hours ago, down with an open incident
// since then. The first pass retires them without a notice and the pilot
// archives them at once, counting from the first time they were seen
// missing. A container monitor Farranest added without a service is archived on
// its own, and what a person edited is archived like the rest.
func TestRemovedHoursAgoBeforeTheUpgrade(t *testing.T) {
	w := newRetiredWorld(t)
	ctx := context.Background()
	eng := w.c.srv.Engine
	orphan, err := eng.Create(ctx, uptime.Config{Name: "repo-notes-1 (container)", Type: "docker", Target: "repo-notes-1", Notify: true})
	if err != nil {
		t.Fatal(err)
	}
	_, web := serviceMonitors(w.c, "Shop Web")
	_, api := serviceMonitors(w.c, "Shop Api")
	removedAt := time.Now().Add(-5 * time.Hour)
	w.c.srv.Store.DB.Exec(`DELETE FROM heartbeats`) // the first checks were now; these are from before
	for _, name := range []string{"shop-web-1", "shop-api-1", "repo-notes-1"} {
		w.host.set(w.host.removed, name, true)
	}
	old := func(id int64, msg string) {
		for i := 0; i < 3; i++ { // what the previous version made of it
			eng.Apply(id, uptime.Observation{At: removedAt.Add(time.Duration(i) * 20 * time.Second), Outcome: uptime.OutcomeFail, Kind: "container_stopped", Message: msg})
		}
	}
	for _, m := range []map[string]uptime.View{web, api} {
		old(m["docker"].ID, "The container no longer exists")
		old(m["http"].ID, "Connection refused")
	}
	old(orphan.ID, "The container no longer exists")
	if v, _ := eng.View(web["docker"].ID); v.Status != uptime.StatusDown {
		t.Fatalf("setup: down since the old version: %+v", v)
	}
	if resp, out := w.c.do("PATCH", "/api/v1/monitors/"+strconv.FormatInt(api["http"].ID, 10), map[string]any{"interval": 120}, true); resp.StatusCode != 200 {
		t.Fatalf("edit by hand: %d %v", resp.StatusCode, out)
	}
	before := len(w.sent.about(web["docker"].ID, web["http"].ID, api["docker"].ID, api["http"].ID, orphan.ID))

	for _, id := range []int64{web["docker"].ID, web["http"].ID, api["docker"].ID, api["http"].ID, orphan.ID} {
		w.check(id)
	}
	_, web = serviceMonitors(w.c, "Shop Web")
	if web["docker"].Status != uptime.StatusRetired || web["http"].Status != uptime.StatusRetired || web["docker"].StatusSince.Sub(removedAt).Abs() > time.Second {
		t.Fatalf("retired since %s: %+v", removedAt, web)
	}
	if n := len(w.sent.about(web["docker"].ID, web["http"].ID, api["docker"].ID, api["http"].ID, orphan.ID)); n != before {
		t.Fatalf("no notice: %+v", w.sent.all[before:])
	}
	var open int
	w.c.srv.Store.DB.QueryRow(`SELECT count(*) FROM incidents WHERE ended_at IS NULL`).Scan(&open)
	if open != 0 {
		t.Fatalf("their incidents are closed: %d open", open)
	}

	w.pilot.Detect(ctx)
	if !w.archived("Shop Web") {
		t.Fatal("five hours missing: archived on the first pass")
	}
	if v, _ := eng.View(orphan.ID); v.ArchivedAt == nil {
		t.Fatalf("a container monitor without a service is archived alone: %+v", v)
	}
	if !w.archived("Shop Api") {
		t.Fatal("a service whose check a person edited is archived too")
	}
}

// An app taken down for longer than the margin and brought back: what the
// pilot archived for it is unarchived and watched again, with its real state.
func TestReturnedContainerIsWatchedAgain(t *testing.T) {
	w := newRetiredWorld(t)
	ctx := context.Background()
	eng := w.c.srv.Engine
	orphan, err := eng.Create(ctx, uptime.Config{Name: "repo-notes-1 (container)", Type: "docker", Target: "repo-notes-1", Notify: true})
	if err != nil {
		t.Fatal(err)
	}
	w.check(orphan.ID)
	_, web := serviceMonitors(w.c, "Shop Web")
	w.remove("shop-web-1", web)
	w.host.set(w.host.removed, "repo-notes-1", true)
	w.check(orphan.ID)
	w.offset = pilot.GoneAfter + time.Minute
	w.pilot.Detect(ctx)
	if v, _ := eng.View(orphan.ID); !w.archived("Shop Web") || v.ArchivedAt == nil {
		t.Fatalf("setup: archived by the pilot: %+v", v)
	}
	before := len(w.sent.about(web["docker"].ID, web["http"].ID, orphan.ID))

	// Back: web running, notes stopped.
	w.offset = 0
	w.host.set(w.host.removed, "shop-web-1", false)
	w.host.set(w.host.removed, "repo-notes-1", false)
	w.host.set(w.host.stopped, "repo-notes-1", true)
	w.pilot.Detect(ctx)
	if w.archived("Shop Web") {
		t.Fatal("its container is back: unarchived")
	}
	for _, id := range []int64{web["docker"].ID, web["http"].ID, orphan.ID} {
		if v, _ := eng.View(id); v.ArchivedAt != nil {
			t.Fatalf("watched again: %+v", v)
		}
	}
	e := lastAudit(t, w.c, "pilot.restore")
	if e["actor"] != "system" || !strings.Contains(e["summary"].(string), "came back") {
		t.Fatalf("the audit says why: %v", e)
	}
	if n := len(w.sent.about(web["docker"].ID, web["http"].ID, orphan.ID)); n != before {
		t.Fatalf("unarchiving tells nobody anything: %+v", w.sent.all[before:])
	}

	w.check(web["docker"].ID)
	w.check(web["http"].ID)
	for i := 0; i < 3; i++ {
		w.check(orphan.ID)
	}
	_, web = serviceMonitors(w.c, "Shop Web")
	if web["docker"].Status != uptime.StatusUp || web["http"].Status != uptime.StatusUp || len(w.sent.about(web["docker"].ID, web["http"].ID)) != before {
		t.Fatalf("running: up, without a recovery notice: %+v %+v", web, w.sent.all[before:])
	}
	if v, _ := eng.View(orphan.ID); v.Status != uptime.StatusDown || len(w.sent.about(orphan.ID)) != 1 {
		t.Fatalf("back but stopped: an outage like any other: %s %+v", v.Status, w.sent.about(orphan.ID))
	}
	w.pilot.Detect(ctx)
	if w.archived("Shop Web") {
		t.Fatal("not archived straight back")
	}
}

// What a person archived stays archived when the container comes back, also
// after the pilot had archived it first.
func TestArchivedByHandStaysArchived(t *testing.T) {
	w := newRetiredWorld(t)
	ctx := context.Background()
	_, web := serviceMonitors(w.c, "Shop Web")
	_, api := serviceMonitors(w.c, "Shop Api")
	w.remove("shop-web-1", web)
	w.remove("shop-api-1", api)
	svc, _ := serviceMonitors(w.c, "Shop Web")
	if resp, out := w.c.do("POST", "/api/v1/services/"+strconv.FormatInt(int64(svc["id"].(float64)), 10)+"/archive", nil, true); resp.StatusCode != 200 {
		t.Fatalf("archive by hand: %d %v", resp.StatusCode, out)
	}
	w.offset = pilot.GoneAfter + time.Minute
	w.pilot.Detect(ctx)
	if !w.archived("Shop Api") {
		t.Fatal("setup: the pilot archives Api")
	}
	svc = nil
	_, all := w.c.doList("GET", "/api/v1/services?archived=1")
	for _, s := range all {
		if s["name"] == "Shop Api" {
			svc = s
		}
	}
	id := strconv.FormatInt(int64(svc["id"].(float64)), 10)
	for _, verb := range []string{"unarchive", "archive"} { // then a person had a say
		if resp, out := w.c.do("POST", "/api/v1/services/"+id+"/"+verb, nil, true); resp.StatusCode != 200 {
			t.Fatalf("%s by hand: %d %v", verb, resp.StatusCode, out)
		}
	}

	w.offset = 0
	w.host.set(w.host.removed, "shop-web-1", false)
	w.host.set(w.host.removed, "shop-api-1", false)
	w.pilot.Detect(ctx)
	w.pilot.RestoreReturned(ctx)
	if !w.archived("Shop Web") || !w.archived("Shop Api") {
		t.Fatal("what a person archived is never unarchived")
	}
	for _, m := range web {
		if v, _ := w.c.srv.Engine.View(m.ID); v.ArchivedAt == nil {
			t.Fatalf("nor its checks: %+v", v)
		}
	}
}

// Farranest adds the monitor of a container that is already stopped paused, so it
// is never checked and never retires. If the container is then removed, the
// pilot counts it missing from Docker's list and archives it like a retired
// one; a container that exists, even stopped, keeps its paused monitor.
func TestPausedMonitorOfRemovedContainer(t *testing.T) {
	w := newRetiredWorld(t)
	ctx := context.Background()
	eng := w.c.srv.Engine
	paused := func(name string) int64 {
		v, err := eng.Create(ctx, uptime.Config{Name: name + " (container)", Type: "docker", Target: name, Notify: true})
		if err != nil {
			t.Fatal(err)
		}
		eng.SetPaused(ctx, v.ID, true) // as the fleet does, without a person
		return v.ID
	}
	oldCatalog := paused("shop-catalog-old")
	worker := paused("batch-worker") // stops on purpose: stopped, but it exists
	thumbs, err := eng.Create(ctx, uptime.Config{Name: "shop-thumbs-1 (container)", Type: "docker", Target: "shop-thumbs-1", Notify: true})
	if err != nil {
		t.Fatal(err)
	}
	if resp, out := w.c.do("POST", "/api/v1/monitors/"+strconv.FormatInt(thumbs.ID, 10)+"/pause", map[string]any{"paused": true}, true); resp.StatusCode != 200 {
		t.Fatalf("pause by hand: %d %v", resp.StatusCode, out)
	}
	w.host.set(w.host.stopped, "batch-worker", true)
	w.host.set(w.host.removed, "shop-catalog-old", true)
	w.host.set(w.host.removed, "shop-thumbs-1", true)
	view := func(id int64) uptime.View { v, _ := eng.View(id); return v }

	w.pilot.Detect(ctx) // first seen missing
	w.offset = time.Minute
	w.pilot.Detect(ctx)
	if view(oldCatalog).ArchivedAt != nil {
		t.Fatal("within the margin nothing is archived")
	}
	w.restartPilot() // the first time missing survives a restart
	w.offset = pilot.GoneAfter + time.Minute
	w.pilot.Detect(ctx)
	if v := view(oldCatalog); v.ArchivedAt == nil || !v.Paused {
		t.Fatalf("missing past the margin: archived, the pause untouched: %+v", v)
	}
	_, entries := w.c.doList("GET", "/api/v1/audit?limit=50")
	var audited bool
	for _, e := range entries {
		audited = audited || e["action"] == "pilot.monitors.archive" && strings.Contains(e["summary"].(string), "shop-catalog-old")
	}
	if !audited {
		t.Fatalf("with its audit: %v", entries)
	}
	if view(thumbs.ID).ArchivedAt == nil {
		t.Fatal("paused by a person: archived too")
	}
	if v := view(worker); v.ArchivedAt != nil || !v.Paused {
		t.Fatalf("a stopped container that exists is left alone: %+v", v)
	}

	// Back: unarchived and still paused, as it was.
	w.host.set(w.host.removed, "shop-catalog-old", false)
	w.pilot.Detect(ctx)
	if v := view(oldCatalog); v.ArchivedAt != nil || !v.Paused {
		t.Fatalf("back: unarchived and still paused: %+v", v)
	}
	w.offset = 50 * time.Hour
	w.pilot.Detect(ctx)
	if view(oldCatalog).ArchivedAt != nil {
		t.Fatal("present: not archived again")
	}
	if got := w.sent.about(oldCatalog, worker, thumbs.ID); len(got) != 0 {
		t.Fatalf("no notice for any of it: %+v", got)
	}
}

// An app found by its proxy route is its container: removing the container
// archives it after the margin even while the route is still there. A route
// that leaves the proxy is archived after the same margin, and comes back
// on its own when the route does (as fast as a container).
func TestRouteAppsLeaveAsFastAsContainers(t *testing.T) {
	w := newRetiredWorld(t)
	ctx := context.Background()
	var mu sync.Mutex
	hosts := map[string]bool{"web.home.arpa": true, "wyl.home.arpa": true}
	route := func(h string, v bool) { mu.Lock(); hosts[h] = v; mu.Unlock() }
	w.pilot.ProxyHosts = func() map[string]bool {
		mu.Lock()
		defer mu.Unlock()
		out := map[string]bool{}
		for h, v := range hosts {
			if v {
				out[h] = true
			}
		}
		return out
	}
	db := w.c.srv.Store.DB
	if _, err := db.Exec(`UPDATE services SET source='proxy', source_ref='web.home.arpa' WHERE name='Shop Web'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO services(name,url,grp,icon,description,source,source_ref,ord,created_at) VALUES('WatchYourLAN','https://wyl.home.arpa','','','','proxy','wyl.home.arpa',0,0)`); err != nil {
		t.Fatal(err)
	}

	// Its container goes; its route stays.
	_, web := serviceMonitors(w.c, "Shop Web")
	w.remove("shop-web-1", web)
	// Its route goes.
	route("wyl.home.arpa", false)
	w.pilot.Detect(ctx) // first seen missing
	w.offset = time.Minute
	w.pilot.Detect(ctx)
	if w.archived("Shop Web") || w.archived("WatchYourLAN") {
		t.Fatal("within the margin nothing is archived")
	}
	w.offset = pilot.GoneAfter + time.Minute
	w.pilot.DetectGone(ctx) // the loop's quick pass is enough
	if !w.archived("Shop Web") || !w.archived("WatchYourLAN") || w.archived("Shop Api") {
		t.Fatal("past the margin both are archived, and only those")
	}

	route("wyl.home.arpa", true)
	w.pilot.DetectGone(ctx)
	if w.archived("WatchYourLAN") {
		t.Fatal("its route is back: unarchived")
	}
	if e := lastAudit(t, w.c, "pilot.restore"); !strings.Contains(e["summary"].(string), "wyl.home.arpa") {
		t.Fatalf("the audit says what came back: %v", e)
	}
}

// docker compose down leaves the compose file on the host: the app is only
// stopped, stays (retired, quiet) and is not archived. Once its compose is
// deleted it is archived like any app that left; when the pilot can't tell
// (agent offline), it counts as deleted.
func TestStoppedAppIsKeptDeletedAppIsArchived(t *testing.T) {
	w := newRetiredWorld(t)
	ctx := context.Background()
	var mu sync.Mutex
	kept := map[string]bool{"/srv/shop/compose.yaml": true}
	known := true
	w.pilot.Composes = func() map[string]pilot.ComposeLoc {
		out := map[string]pilot.ComposeLoc{}
		for _, n := range []string{"shop-web-1", "shop-api-1"} {
			if w.host.up(n) {
				out[n] = pilot.ComposeLoc{MachineID: 1, Files: []string{"/srv/shop/compose.yaml"}}
			}
		}
		return out
	}
	w.pilot.ComposeKept = func(ctx context.Context, loc pilot.ComposeLoc) (bool, bool) {
		mu.Lock()
		defer mu.Unlock()
		return kept[loc.Files[0]], known
	}
	w.pilot.Detect(ctx) // remembers where their compose is
	_, web := serviceMonitors(w.c, "Shop Web")
	_, api := serviceMonitors(w.c, "Shop Api")
	w.remove("shop-web-1", web)
	w.remove("shop-api-1", api)

	w.offset = pilot.GoneAfter + time.Minute
	w.pilot.Detect(ctx)
	if w.archived("Shop Web") || w.archived("Shop Api") {
		t.Fatal("compose down with the compose still there: stopped, not archived")
	}
	if _, web = serviceMonitors(w.c, "Shop Web"); web["docker"].Status != uptime.StatusRetired || len(w.sent.about(web["docker"].ID, web["http"].ID)) != 0 {
		t.Fatalf("stopped is quiet: %+v", web)
	}

	mu.Lock()
	known = false // the agent doesn't answer
	mu.Unlock()
	w.offset = 2*pilot.GoneAfter + time.Minute
	w.pilot.Detect(ctx)
	if !w.archived("Shop Web") {
		t.Fatal("can't tell: archived, it comes back on its own")
	}

	w.host.set(w.host.removed, "shop-web-1", false)
	w.pilot.Detect(ctx)
	if w.archived("Shop Web") {
		t.Fatal("back: unarchived")
	}
	mu.Lock()
	known = true
	delete(kept, "/srv/shop/compose.yaml") // the app deleted
	mu.Unlock()
	w.pilot.Detect(ctx)
	if !w.archived("Shop Api") {
		t.Fatal("its compose deleted: archived")
	}
}

// What the pilot archived is deleted after ArchivedKeep, with its checks. What
// a person archived stays, as do its checks.
func TestPilotArchiveIsDeletedAfterAMonth(t *testing.T) {
	w := newRetiredWorld(t)
	ctx := context.Background()
	svc, byHand := serviceMonitors(w.c, "Shop Web")
	id := strconv.FormatInt(int64(svc["id"].(float64)), 10)
	if resp, out := w.c.do("POST", "/api/v1/services/"+id+"/archive", nil, true); resp.StatusCode != 200 {
		t.Fatalf("archive by hand: %d %v", resp.StatusCode, out)
	}
	_, gone := serviceMonitors(w.c, "Shop Api")
	w.remove("shop-api-1", gone)
	w.offset = pilot.GoneAfter + time.Minute
	w.pilot.Detect(ctx)
	if !w.archived("Shop Api") {
		t.Fatal("its container is gone: archived")
	}
	// The pilot's clock is ahead here and the server's is not: outside the test
	// they are one.
	if _, err := w.c.srv.Store.DB.Exec(`UPDATE pilot_actions SET created_at=created_at-?, applied_at=applied_at-?`, w.offset.Milliseconds(), w.offset.Milliseconds()); err != nil {
		t.Fatal(err)
	}
	listed := func(name string) bool {
		_, all := w.c.doList("GET", "/api/v1/services?archived=1")
		return slices.ContainsFunc(all, func(s map[string]any) bool { return s["name"] == name })
	}
	w.offset = pilot.ArchivedKeep - time.Hour
	w.pilot.Detect(ctx)
	if !listed("Shop Api") {
		t.Fatal("within the month it stays")
	}
	w.offset = pilot.ArchivedKeep + time.Hour
	w.pilot.Detect(ctx)
	if listed("Shop Api") {
		t.Fatal("past the month what the pilot archived is deleted")
	}
	for _, m := range gone {
		if _, ok := w.c.srv.Engine.View(m.ID); ok {
			t.Fatalf("with its checks: %+v", m)
		}
	}
	if !listed("Shop Web") || !w.archived("Shop Web") {
		t.Fatal("archived by hand: it stays")
	}
	for _, m := range byHand {
		if _, ok := w.c.srv.Engine.View(m.ID); !ok {
			t.Fatalf("its checks stay: %+v", m)
		}
	}
}

// runningPilot is a pilot a person turned on, every rule automatic.
func runningPilot() settings.Pilot {
	p := settings.DefaultPilot()
	p.Paused = false
	for k := range p.Policies {
		p.Policies[k] = "auto"
	}
	return p
}
