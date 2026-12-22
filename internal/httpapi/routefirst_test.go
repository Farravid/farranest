package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	if h := mons["http"]; len(h.ParentIDs) != 1 || h.ParentIDs[0] != mons["docker"].ID || h.ExpectedStatus != "200-499" {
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
			if v.ExpectedStatus != "200-499" {
				t.Errorf("%s expects %s", v.Name, v.ExpectedStatus)
			}
		}
	}
	if n != 3 {
		t.Fatalf("%d HTTP checks: the route's, the container's and the one added by hand", n)
	}
}
