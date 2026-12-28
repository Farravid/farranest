package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/uptime"
)

// lateContainer is one container of the hub's Docker. port is published on
// every interface; 0 publishes nothing.
type lateContainer struct {
	id, project, name string
	port              int
	labels            map[string]string
}

// emptyHost is a Docker whose containers the test sets by hand.
type emptyHost struct{ fakeHost }

func (*emptyHost) Snapshot(context.Context) ([]agentproto.Container, error) { return nil, nil }

// lateServer is a hub whose containers come and go: run replaces them, as the
// fleet and discovery see them, and pass is one discovery pass.
func lateServer(t *testing.T) (c *client, run func(...lateContainer), pass func()) {
	t.Helper()
	var docker atomic.Value
	docker.Store([]map[string]any{})
	dsrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(docker.Load())
	}))
	t.Cleanup(dsrv.Close)
	c = newServerWith(t, func(ctx context.Context, s *Server) {
		s.Review = review.New(s.Store.DB, s.Hub)
		s.Discovery.Docker = dockerapi.New("tcp://" + dsrv.Listener.Addr().String())
		f := &fleet.Fleet{DB: s.Store.DB, Hub: s.Hub, Audit: s.Audit, Review: s.Review, Engine: s.Engine, Box: mustBox(), Log: s.Log, Host: &emptyHost{}}
		if err := f.Start(ctx); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 100 && f.LocalID() == 0; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		s.Fleet = f
		s.Settings.Update(ctx, func(a *settings.All) error {
			a.Discovery.Docker.Enabled = true
			return nil
		})
	})
	c.setup()
	time.Sleep(50 * time.Millisecond) // the fleet's first, empty snapshot
	ctx := context.Background()
	run = func(list ...lateContainer) {
		seen, api := []agentproto.Container{}, []map[string]any{}
		for _, x := range list {
			labels := map[string]string{"com.docker.compose.project": x.project, "com.docker.compose.service": x.name}
			for k, v := range x.labels {
				labels[k] = v
			}
			ac := agentproto.Container{Name: x.name, Image: "example/" + x.name, State: "running", ComposeProject: &x.project, ComposeService: &x.name, Labels: x.labels}
			ports := []map[string]any{}
			if x.port != 0 {
				ac.Ports = []string{fmt.Sprintf("%d/tcp", x.port)}
				ports = append(ports, map[string]any{"IP": "0.0.0.0", "PrivatePort": x.port, "PublicPort": x.port, "Type": "tcp"})
			}
			seen = append(seen, ac)
			api = append(api, map[string]any{"Id": strings.Repeat(x.id, 16), "Names": []string{"/" + x.name}, "Image": ac.Image, "Labels": labels, "Ports": ports})
		}
		docker.Store(api)
		c.srv.Fleet.SetContainers(ctx, c.srv.Fleet.LocalID(), seen)
	}
	return c, run, func() {
		c.srv.Discovery.Scan(ctx)
		c.srv.LinkProxyRoutes(ctx)
		c.srv.AutoIncorporate(ctx)
	}
}

const notesRoute = "notes.home.arpa {\n\treverse_proxy http://127.0.0.1:8090\n}\n"

// oneCard checks that the route's card is the only one and has the container.
func oneCard(t *testing.T, c *client, id string) (map[string]any, map[string]uptime.View) {
	t.Helper()
	svcs := services(c, "?archived=1")
	if len(svcs) != 1 || serviceID(svcs[0]) != id || svcs[0]["url"] != "https://notes.home.arpa" {
		t.Fatalf("only the card of the route: %v", svcs)
	}
	svc, mons := serviceMonitors(c, svcs[0]["name"].(string))
	if svc["usage"] == nil || mons["docker"].Target != "notes" {
		t.Fatalf("the card has its container: %v %+v", svc, mons)
	}
	return svc, mons
}

// The route is found first and gets the card. The container is seen later, and
// only once it is recreated (without the label that hid it) is it a candidate.
func TestRouteCardTakesLateContainer(t *testing.T) {
	c, run, pass := lateServer(t)
	setCaddyfile(t, c, notesRoute)
	pass()
	svcs := services(c, "")
	if len(svcs) != 1 || svcs[0]["source"] != "proxy" || svcs[0]["usage"] != nil {
		t.Fatalf("the card of the route: %v", svcs)
	}
	id, check := serviceID(svcs[0]), svcs[0]["monitorId"]
	c.do("PATCH", "/api/v1/services/"+id, map[string]any{"name": "My notes", "group": "Mine"}, true)

	run(lateContainer{id: "a", project: "notes", name: "notes", port: 8090, labels: map[string]string{"farranest.enable": "false"}})
	pass()
	oneCard(t, c, id)
	run(lateContainer{id: "b", project: "notes", name: "notes", port: 8090})
	pass()
	pass()
	svc, mons := oneCard(t, c, id)
	if svc["name"] != "My notes" || svc["group"] != "Mine" || svc["monitorId"] != check {
		t.Fatalf("what the person changed and the check stay: %v", svc)
	}
	if h := mons["http"]; len(h.ParentIDs) != 1 || h.ParentIDs[0] != mons["docker"].ID || h.ExpectedStatus != "200-403,405-499" {
		t.Fatalf("a stopped container is one alert: %+v", h)
	}
}

// The same when the container is a candidate the first time it is seen.
func TestRouteCardTakesPendingContainer(t *testing.T) {
	c, run, pass := lateServer(t)
	setCaddyfile(t, c, notesRoute)
	pass()
	id := serviceID(services(c, "")[0])
	run(lateContainer{id: "a", project: "notes", name: "notes", port: 8090})
	pass()
	pass()
	oneCard(t, c, id)
}

// The proxy reaches the app by an address that says nothing of its
// container; the label does.
func TestRouteCardTakesContainerByLabel(t *testing.T) {
	c, run, pass := lateServer(t)
	setCaddyfile(t, c, "notes.home.arpa {\n\treverse_proxy http://192.0.2.10:8090\n}\n")
	pass()
	id := serviceID(services(c, "")[0])
	run(lateContainer{id: "a", project: "notes", name: "notes", labels: map[string]string{"farranest.url": "https://notes.home.arpa/"}})
	pass()
	pass()
	oneCard(t, c, id)
}

// Two apps under one host name, by path: each has its card.
func TestRouteCardLeavesOtherAppOfSameHost(t *testing.T) {
	c, run, pass := lateServer(t)
	setCaddyfile(t, c, "apps.home.arpa {\n\thandle /wiki/* {\n\t\treverse_proxy http://127.0.0.1:8091\n\t}\n\thandle {\n\t\treverse_proxy http://127.0.0.1:8090\n\t}\n}\n")
	pass()
	run(lateContainer{id: "a", project: "notes", name: "notes", port: 8090, labels: map[string]string{"farranest.url": "https://apps.home.arpa/"}},
		lateContainer{id: "b", project: "wiki", name: "wiki", port: 8091, labels: map[string]string{"farranest.url": "https://apps.home.arpa/wiki"}})
	pass()
	pass()
	if got := urls(c); got != "https://apps.home.arpa https://apps.home.arpa/wiki" {
		t.Fatalf("one card per app: %s", got)
	}
	for _, s := range services(c, "") {
		if u, _ := s["usage"].(map[string]any); u == nil || len(u["containers"].([]any)) != 1 {
			t.Errorf("%s has its own container: %v", s["url"], s["usage"])
		}
	}
}

// An archived card stays as it is, and its app does not come back as another.
func TestArchivedRouteCardStaysArchived(t *testing.T) {
	c, run, pass := lateServer(t)
	setCaddyfile(t, c, notesRoute)
	pass()
	id := serviceID(services(c, "")[0])
	c.do("POST", "/api/v1/services/"+id+"/archive", nil, true)
	before := services(c, "?archived=1")
	run(lateContainer{id: "a", project: "notes", name: "notes", port: 8090})
	pass()
	pass()
	after := services(c, "?archived=1")
	a, _ := json.Marshal(before)
	b, _ := json.Marshal(after)
	if string(a) != string(b) || len(services(c, "")) != 0 {
		t.Fatalf("archived on purpose:\n%s\n%s", a, b)
	}
}

// An app that asks for a sign-in is up wherever its card came from; one that
// fails is not.
func TestSameExpectedStatusFromAnySource(t *testing.T) {
	c, run, pass := lateServer(t)
	setCaddyfile(t, c, notesRoute)
	run(lateContainer{id: "a", project: "wiki", name: "wiki", port: 8091})
	pass()
	c.do("POST", "/api/v1/services", map[string]any{"name": "Blog", "url": "https://blog.home.arpa", "createMonitor": true}, true)
	n := 0
	for _, v := range c.srv.Engine.Views() {
		if v.Type == "http" {
			n++
			if v.ExpectedStatus != "200-403,405-499" {
				t.Errorf("%s expects %s", v.Name, v.ExpectedStatus)
			}
		}
	}
	if n != 3 {
		t.Fatalf("%d HTTP checks: the route's, the container's and the one added by hand", n)
	}
}

func notes(id string) lateContainer {
	return lateContainer{id: id, project: "notes", name: "notes", port: 8090}
}

// Discovery reads Docker now and the fleet every 30 s: the container is a
// candidate before the fleet has it.
func TestContainerWaitsForTheFleet(t *testing.T) {
	c, run, pass := lateServer(t)
	setCaddyfile(t, c, notesRoute)
	pass()
	id := serviceID(services(c, "")[0])
	ctx := context.Background()
	run(notes("a"))
	mon := c.srv.Fleet.Containers(0)[0].MonitorID
	c.srv.Engine.Delete(ctx, *mon)
	c.srv.Fleet.SetContainers(ctx, c.srv.Fleet.LocalID(), nil)
	pass()
	if svcs := services(c, ""); len(svcs) != 1 {
		t.Fatalf("the container is not in the fleet yet: %v", svcs)
	}
	run(notes("a"))
	pass()
	oneCard(t, c, id)
	// One the fleet never lists is added all the same.
	run(notes("a"), lateContainer{id: "b", project: "wiki", name: "wiki", port: 8091})
	for _, v := range c.srv.Fleet.Containers(0) {
		if v.Name == "wiki" {
			c.srv.Engine.Delete(ctx, *v.MonitorID)
		}
	}
	c.srv.Discovery.Scan(ctx)
	c.srv.Store.DB.Exec(`UPDATE discovered SET first_seen=first_seen-600000 WHERE source_ref='wiki/wiki'`)
	pass()
	if svcs := services(c, ""); len(svcs) != 2 {
		t.Fatalf("Notes and Wiki: %v", svcs)
	}
}

// The container is replaced by one with another name: the card takes the new
// one, and its check no longer depends on the one that is gone.
func TestRouteCardTakesRenamedContainer(t *testing.T) {
	c, run, pass := lateServer(t)
	setCaddyfile(t, c, notesRoute)
	pass()
	id := serviceID(services(c, "")[0])
	run(lateContainer{id: "a", project: "notes", name: "notes-old", port: 8090})
	pass()
	old := *c.srv.Fleet.Containers(0)[0].MonitorID
	run(notes("b"))
	pass()
	pass()
	_, mons := oneCard(t, c, id)
	if h := mons["http"]; len(h.ParentIDs) != 1 || h.ParentIDs[0] != mons["docker"].ID {
		t.Fatalf("the check depends on the new container: %+v", h)
	}
	if v, _ := c.srv.Engine.View(old); v.ServiceID != nil {
		t.Fatalf("the old container is not the card's: %+v", v)
	}
}

// A container of another machine is not gone because this one does not list it.
func TestRouteCardKeepsContainerOfAnotherMachine(t *testing.T) {
	c, run, pass := lateServer(t)
	setCaddyfile(t, c, notesRoute)
	pass()
	id, _ := strconv.ParseInt(serviceID(services(c, "")[0]), 10, 64)
	remote, err := c.srv.Engine.Create(context.Background(), uptime.Config{Name: "Notes", Type: "docker", Target: "notes-far", MachineID: 99, ServiceID: &id, Interval: 60, Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	run(notes("a"))
	pass()
	if v, _ := c.srv.Engine.View(remote.ID); v.ServiceID == nil || *v.ServiceID != id {
		t.Fatalf("still the card's container: %+v", v)
	}
}

// A person's change to the container's monitor does not keep it from the card.
func TestRouteCardTakesContainerWithEditedMonitor(t *testing.T) {
	c, run, pass := lateServer(t)
	setCaddyfile(t, c, notesRoute)
	pass()
	id := serviceID(services(c, "")[0])
	run(notes("a"))
	mon := *c.srv.Fleet.Containers(0)[0].MonitorID
	if res, body := c.do("PATCH", fmt.Sprintf("/api/v1/monitors/%d", mon), map[string]any{"interval": 120}, true); res.StatusCode != 200 {
		t.Fatal(res.StatusCode, body)
	}
	pass()
	pass()
	if _, mons := oneCard(t, c, id); mons["docker"].Interval != 120 {
		t.Fatalf("the person's interval stays: %+v", mons["docker"])
	}
}

// noFile is a configuration file that changes only monitors.
type noFile struct{}

func (noFile) Begin() error                         { return nil }
func (noFile) Write(context.Context, *sql.Tx) error { return nil }
func (noFile) End(bool)                             {}

// A monitor the configuration file manages cannot be given a card: its
// container is not left without one.
func TestContainerWithManagedMonitorKeepsItsCandidate(t *testing.T) {
	c, run, pass := lateServer(t)
	setCaddyfile(t, c, notesRoute)
	pass()
	run(notes("a"))
	mon := *c.srv.Fleet.Containers(0)[0].MonitorID
	v, _ := c.srv.Engine.View(mon)
	cfg := v.Config
	cfg.ID = 0
	if _, err := c.srv.Engine.ApplyManaged(context.Background(), []uptime.ManagedItem{{Key: "notes", Config: cfg, Adopt: mon}}, noFile{}); err != nil {
		t.Fatal(err)
	}
	c.srv.Discovery.Scan(context.Background())
	c.srv.LinkProxyRoutes(context.Background())
	if _, l := c.doList("GET", "/api/v1/discovered"); len(l) != 1 || l[0]["source"] != "docker" {
		t.Fatalf("still detected: %v", l)
	}
}

// Where the proxy leads counts more than an old container's label.
func TestProxyWinsOverLabel(t *testing.T) {
	c, run, pass := lateServer(t)
	setCaddyfile(t, c, notesRoute)
	pass()
	id := serviceID(services(c, "")[0])
	old := lateContainer{id: "b", project: "old", name: "old", labels: map[string]string{"farranest.url": "https://notes.home.arpa", "farranest.enable": "false"}}
	run(old, notes("a"))
	pass()
	pass()
	oneCard(t, c, id)
}

// Undoing "added from discovered" leaves the app in the tray, and added again
// it has its container.
func TestUndoneCardComesBack(t *testing.T) {
	c, run, pass := lateServer(t)
	setCaddyfile(t, c, notesRoute)
	ctx := context.Background()
	c.srv.Discovery.Scan(ctx)
	_, l := c.doList("GET", "/api/v1/discovered")
	c.do("POST", fmt.Sprintf("/api/v1/discovered/%v/accept", l[0]["id"]), map[string]any{"createMonitor": true}, true)
	run(notes("a"))
	pass()
	oneCard(t, c, serviceID(services(c, "")[0]))
	var entry int64
	c.srv.Store.DB.QueryRow(`SELECT id FROM audit WHERE action='discovered.accept'`).Scan(&entry)
	if res, body := c.do("POST", fmt.Sprintf("/api/v1/audit/%d/undo", entry), nil, true); res.StatusCode >= 300 {
		t.Fatal(res.StatusCode, body)
	}
	if v := c.srv.Fleet.Containers(0)[0]; v.ServiceID != nil {
		t.Fatalf("its monitor keeps a card that is gone: %d", *v.ServiceID)
	}
	// As an earlier version left it.
	mon, _ := c.srv.Engine.View(*c.srv.Fleet.Containers(0)[0].MonitorID)
	gone := int64(99)
	mon.Config.ServiceID = &gone
	c.srv.Engine.Update(ctx, mon.Config)
	c.srv.Discovery.Scan(ctx)
	c.srv.LinkProxyRoutes(ctx)
	if _, l := c.doList("GET", "/api/v1/discovered"); len(l) != 1 {
		t.Fatalf("back in the tray: %v", l)
	}
	pass()
	svcs := services(c, "")
	if len(svcs) != 1 || svcs[0]["usage"] == nil {
		t.Fatalf("one card with its container: %v", svcs)
	}
}

// Another app takes the address of an archived card. If the card had a
// container, this is not it, and gets its own card; if not, the audit says why
// there is none.
func TestOtherAppAtArchivedCardsAddress(t *testing.T) {
	for _, had := range []bool{true, false} {
		c, run, pass := lateServer(t)
		setCaddyfile(t, c, notesRoute)
		pass()
		if had {
			run(notes("a"))
			pass()
		}
		c.do("POST", "/api/v1/services/"+serviceID(services(c, "")[0])+"/archive", nil, true)
		run(lateContainer{id: "b", project: "wiki", name: "wiki", port: 8090})
		pass()
		pass()
		var said int
		c.srv.Store.DB.QueryRow(`SELECT count(*) FROM audit WHERE action='discovered.archived'`).Scan(&said)
		if svcs := services(c, ""); had && (len(svcs) != 1 || svcs[0]["name"] != "Wiki" || said != 0) || !had && (len(svcs) != 0 || said != 1) {
			t.Errorf("the archived card had a container: %v; cards %v, audit entries %d", had, svcs, said)
		}
	}
}

// A host that only serves paths: its card is none of the apps behind them.
func TestPathRouteCardTakesNoContainer(t *testing.T) {
	c, run, pass := lateServer(t)
	setCaddyfile(t, c, "apps.home.arpa {\n\thandle /wiki/* {\n\t\treverse_proxy http://127.0.0.1:8091\n\t}\n\thandle /notes/* {\n\t\treverse_proxy http://127.0.0.1:8090\n\t}\n}\n")
	pass()
	run(lateContainer{id: "a", project: "notes", name: "notes", port: 8090, labels: map[string]string{"farranest.url": "https://apps.home.arpa/notes"}},
		lateContainer{id: "b", project: "wiki", name: "wiki", port: 8091, labels: map[string]string{"farranest.url": "https://apps.home.arpa/wiki"}})
	pass()
	pass()
	if got := urls(c); got != "https://apps.home.arpa https://apps.home.arpa/notes https://apps.home.arpa/wiki" {
		t.Fatalf("the host and its two apps: %s", got)
	}
	if _, mons := serviceMonitors(c, "Wiki"); mons["docker"].Target != "wiki" || mons["http"].Target != "https://apps.home.arpa/wiki" {
		t.Fatalf("the wiki keeps its container and its check: %+v", mons)
	}
}

// A card called as generically as its route has no better name to take: each
// pass wrote the same change in the audit again.
func TestGenericNameOfTheRouteIsKept(t *testing.T) {
	c, run, pass := lateServer(t)
	run(lateContainer{id: "a", project: "app", name: "app", port: 8090})
	pass()
	setCaddyfile(t, c, "app.home.arpa {\n\treverse_proxy http://127.0.0.1:8090\n}\n")
	pass()
	links := func() (n int) {
		c.srv.Store.DB.QueryRow(`SELECT count(*) FROM audit WHERE action='service.link'`).Scan(&n)
		return n
	}
	svcs, before := services(c, ""), links()
	if len(svcs) != 1 || svcs[0]["name"] != "App" || svcs[0]["url"] != "https://app.home.arpa" || before == 0 {
		t.Fatalf("the card has the route's link: %v, %d changes", svcs, before)
	}
	pass()
	if after := links(); after != before {
		t.Fatalf("a pass that changes nothing wrote %d changes in the audit", after-before)
	}
}
