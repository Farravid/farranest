package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/uptime"
)

func TestLoginOf(t *testing.T) {
	asks := &discovery.Login{Provider: "Authelia", By: "proxy"}
	list := &discovery.Login{By: "proxy"}
	app := func(p string) *discovery.Login { return &discovery.Login{Provider: p, By: "app"} }
	for _, x := range []struct {
		person, label string
		proxy, want   *discovery.Login
	}{
		{"", "", nil, nil},
		{"", "", asks, asks},
		{"", "Authelia", nil, app("Authelia")},
		{"", "Authentik", asks, asks}, // both ask, the proxy first
		{"", "Authentik", list, list},
		{"", "none", asks, nil},
		{"Pocket ID", "", nil, app("Pocket ID")},
		{"Pocket ID", "none", asks, app("Pocket ID")},
		{"authelia", "none", asks, asks},
		{"none", "Authentik", asks, nil},
		{"none", "Authentik", nil, nil},
	} {
		if got := loginOf(x.person, x.label, x.proxy); !reflect.DeepEqual(got, x.want) {
			t.Errorf("person %q, label %q, proxy %+v: %+v, want %+v", x.person, x.label, x.proxy, got, x.want)
		}
	}
}

func TestLabelLogin(t *testing.T) {
	for raw, want := range map[string]string{
		"Authelia":              "Authelia",
		"  Pocket\n\tID ":       "Pocket ID",
		" NONE ":                "none",
		"":                      "",
		" \u202e\x00\u200b":     "",
		"Auth\u202eelia\x1b":    "Authelia",
		"Auth\xffelia":          "Authelia",
		strings.Repeat("ø", 41): strings.Repeat("ø", 40),
		"<b>Authelia</b>":       "<b>Authelia</b>", // text: React escapes it
	} {
		if got := labelLogin(fleet.ContainerView{Labels: map[string]string{loginLabel: raw}}); got != want {
			t.Errorf("%q: %q, want %q", raw, got, want)
		}
	}
}

// loginText is a card's login as "provider by", or "".
func loginText(svc map[string]any) string {
	l, ok := svc["login"].(map[string]any)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%v %v", l["provider"], l["by"])
}

func watched(c *client) string {
	out := map[int64]uptime.Config{}
	for _, v := range c.srv.Engine.Views() {
		out[v.ID] = v.Config
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// The label is read at every pass, on a card that came from the container or
// from its route, and changes nothing that is watched.
func TestLoginLabelFollowsTheContainer(t *testing.T) {
	for _, first := range []string{"container", "route"} {
		c, run, pass := lateServer(t)
		if first == "route" {
			setCaddyfile(t, c, notesRoute)
			pass()
		}
		run(notes("a"))
		pass()
		pass()
		if svcs := services(c, ""); len(svcs) != 1 || loginText(svcs[0]) != "" {
			t.Fatalf("%s: one card without a sign-in: %v", first, svcs)
		}
		before := watched(c)
		for _, label := range []string{"Authelia", "none", "Pocket ID", ""} {
			x := notes("a")
			want := ""
			if label != "" {
				x.labels = map[string]string{"farranest.login": label}
				if label != "none" {
					want = label + " app"
				}
			}
			run(x)
			pass()
			if svcs := services(c, ""); len(svcs) != 1 || loginText(svcs[0]) != want {
				t.Errorf("%s, label %q: %v", first, label, svcs)
			}
		}
		if after := watched(c); after != before {
			t.Errorf("%s: what is watched changed\nbefore %s\nafter  %s", first, before, after)
		}
	}
}

// Any container of the app may have the label; the card's own counts first. A
// project with several cards does not say whose a helper is.
func TestLoginLabelOfAnAppWithSeveralContainers(t *testing.T) {
	c, run, pass := lateServer(t)
	label := func(s string) map[string]string { return map[string]string{"farranest.login": s} }
	helper := lateContainer{id: "b", project: "notes", name: "notes-auth", labels: label("Authentik")}
	run(notes("a"), helper)
	pass()
	for _, v := range c.srv.Fleet.Containers(0) { // the helper has no card
		if v.Name == "notes-auth" && v.ServiceID != nil {
			c.do("DELETE", fmt.Sprintf("/api/v1/services/%d", *v.ServiceID), nil, true)
		}
	}
	pass()
	svcs := services(c, "")
	if len(svcs) != 1 || loginText(svcs[0]) != "Authentik app" {
		t.Fatalf("the helper's label: %v", svcs)
	}
	own := notes("a")
	own.labels = label("Authelia")
	run(own, helper)
	if got := loginText(services(c, "")[0]); got != "Authelia app" {
		t.Fatalf("the card's own container first: %s", got)
	}

	one, two, p := int64(1), int64(2), "media"
	got := labelLogins([]fleet.ContainerView{
		{Name: "movies", ComposeProject: &p, ServiceID: &one, Labels: label("Authelia")},
		{Name: "music", ComposeProject: &p, ServiceID: &two},
		{Name: "helper", ComposeProject: &p, Labels: label("Authentik")},
	}, func(fleet.ContainerView) bool { return false })
	if !reflect.DeepEqual(got, map[int64]string{1: "Authelia"}) {
		t.Fatalf("each app its own: %v", got)
	}
}

// What a person says on the card wins over the label and the proxy, survives
// the scans, can be undone, and does not count as an edit of the card.
func TestPersonDecidesTheLogin(t *testing.T) {
	c, run, pass := lateServer(t)
	x := notes("a")
	x.labels = map[string]string{"farranest.login": "Authelia"}
	run(x)
	pass()
	id := serviceID(services(c, "")[0])
	before := watched(c)
	set := func(v string) int {
		t.Helper()
		res, _ := c.do("PATCH", "/api/v1/services/"+id, map[string]any{"loginSet": v}, true)
		pass()
		return res.StatusCode
	}
	expect := func(want string) {
		t.Helper()
		if svcs := services(c, ""); len(svcs) != 1 || loginText(svcs[0]) != want {
			t.Fatalf("want %q: %v", want, svcs)
		}
	}
	expect("Authelia app")
	set("Pocket ID")
	expect("Pocket ID app")
	set("none")
	expect("")
	set("")
	expect("Authelia app")
	if code := set(strings.Repeat("a", 41)); code != 400 {
		t.Fatalf("a long name: %d", code)
	}
	set("none")
	var entry int64
	c.srv.Store.DB.QueryRow(`SELECT max(id) FROM audit WHERE action='service.login'`).Scan(&entry)
	if res, body := c.do("POST", fmt.Sprintf("/api/v1/audit/%d/undo", entry), nil, true); res.StatusCode >= 300 {
		t.Fatal(res.StatusCode, body)
	}
	expect("Authelia app")
	n, _ := c.srv.loadService(context.Background(), 1)
	if fmt.Sprint(n.ID) != id || c.srv.serviceEditedByPerson(context.Background(), n.ID) {
		t.Fatal("the padlock alone is not an edit of the card")
	}
	if after := watched(c); after != before {
		t.Fatalf("what is watched changed\nbefore %s\nafter  %s", before, after)
	}
	// The card still takes its public route, and "none" also hides the proxy's.
	set("none")
	setCaddyfile(t, c, "notes.home.arpa {\n\tforward_auth authelia:9091 {\n\t\turi /api/authz/forward-auth\n\t}\n\treverse_proxy http://127.0.0.1:8090\n}\n")
	pass()
	expect("")
	if got := urls(c); got != "https://notes.home.arpa" {
		t.Fatalf("the card follows its route: %s", got)
	}
	set("")
	expect("Authelia proxy")
	// With something else changed it is an edit.
	c.do("PATCH", "/api/v1/services/"+id, map[string]any{"loginSet": "none", "name": "Mine"}, true)
	if !c.srv.serviceEditedByPerson(context.Background(), n.ID) {
		t.Fatal("a new name is an edit")
	}
	pass()
	expect("")
}

// Farranest's own container has no monitor, and its label counts all the same.
func TestLoginLabelOfFarranestItself(t *testing.T) {
	c, run, pass := lateServer(t)
	run(lateContainer{id: "f", project: "infra", name: "farranest", port: 8080, labels: map[string]string{
		"farranest.self": "true", "farranest.url": "https://farranest.example.com", "farranest.login": "Authelia"}})
	pass()
	if svcs := services(c, ""); len(svcs) != 1 || loginText(svcs[0]) != "Authelia app" {
		t.Fatalf("%v", svcs)
	}
}

// A container with no card may be another app of the project: its label says
// nothing about the only card there.
func TestLoginLabelOfAnotherAppOfTheProject(t *testing.T) {
	const behindAuthelia = "notes.home.arpa {\n\tforward_auth authelia:9091 {\n\t\turi /api/authz/forward-auth\n\t}\n\treverse_proxy http://127.0.0.1:8090\n}\n"
	labels := func(kv ...string) map[string]string {
		m := map[string]string{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	hub := func(login string) lateContainer {
		return lateContainer{id: "f", project: "notes", name: "farranest", port: 8080, labels: labels("farranest.self", "true", "farranest.url", "https://farranest.example.com", "farranest.login", login)}
	}
	for name, x := range map[string]struct {
		other lateContainer
		caddy string
		want  string // of notes
		scan  func(c *client, pass func())
	}{
		"farranest":                 {other: hub("Authelia")},
		"farranest without sign-in": {other: hub("none"), caddy: behindAuthelia, want: "Authelia proxy"},
		"hidden":                    {other: lateContainer{id: "w", project: "notes", name: "wiki", labels: labels("farranest.enable", "false", "farranest.login", "Authelia")}},
		"not scanned yet":           {other: lateContainer{id: "w", project: "notes", name: "wiki", port: 8091, labels: labels("farranest.login", "Authelia")}, scan: func(*client, func()) {}},
		"not accepted yet": {other: lateContainer{id: "w", project: "notes", name: "wiki", port: 8091, labels: labels("farranest.login", "Authelia")},
			scan: func(c *client, _ func()) { c.srv.Discovery.Scan(context.Background()) }},
		"a route not accepted yet": {other: lateContainer{id: "w", project: "notes", name: "wiki", labels: labels("farranest.login", "Authelia")},
			scan: func(c *client, _ func()) {
				c.srv.Store.DB.Exec(`INSERT INTO discovered(name,source,source_ref,container,first_seen,last_seen) VALUES('Wiki','caddy','wiki.home.arpa','wiki',1,1)`)
			}},
		"a helper": {other: lateContainer{id: "w", project: "notes", name: "notes-auth", labels: labels("farranest.login", "Authelia")}, want: "Authelia app"},
	} {
		t.Run(name, func(t *testing.T) {
			c, run, pass := lateServer(t)
			if x.caddy != "" {
				setCaddyfile(t, c, x.caddy)
			}
			run(notes("a"))
			pass()
			pass()
			run(notes("a"), x.other)
			if x.scan != nil {
				x.scan(c, pass)
			} else {
				pass()
			}
			svc, _ := serviceMonitors(c, "Notes")
			if got := loginText(svc); got != x.want {
				t.Fatalf("notes: %q, want %q", got, x.want)
			}
			counted := svc
			if x.other.name == "farranest" { // it has a card of its own
				counted, _ = serviceMonitors(c, "Farranest")
			}
			if usage, _ := json.Marshal(counted["usage"]); !strings.Contains(string(usage), x.other.name) {
				t.Fatalf("CPU and memory go on counting it: %s", usage)
			}
			if x.other.name == "farranest" {
				want := "Authelia app"
				if x.other.labels["farranest.login"] == "none" {
					want = ""
				}
				if svc, _ := serviceMonitors(c, "Farranest"); loginText(svc) != want {
					t.Fatalf("Farranest: %v", svc)
				}
			}
		})
	}
}

// A stopped app lists no ports, but it was found before.
func TestLoginLabelOfAStoppedAppOfTheProject(t *testing.T) {
	c, run, pass := lateServer(t)
	run(notes("a"))
	pass()
	pass()
	wiki := lateContainer{id: "w", project: "notes", name: "wiki", port: 8091, labels: map[string]string{"farranest.login": "Authelia"}}
	run(notes("a"), wiki)
	c.srv.Discovery.Scan(context.Background())
	wiki.port = 0
	run(notes("a"), wiki)
	if svc, _ := serviceMonitors(c, "Notes"); loginText(svc) != "" {
		t.Fatalf("notes takes the sign-in of wiki: %v", svc["login"])
	}
}

func undoLast(c *client, action string) int {
	var entry int64
	c.srv.Store.DB.QueryRow(`SELECT max(id) FROM audit WHERE action=?`, action).Scan(&entry)
	res, _ := c.do("POST", fmt.Sprintf("/api/v1/audit/%d/undo", entry), nil, true)
	return res.StatusCode
}

// Undoing a change of the sign-in leaves what was edited after it, and does
// not reach a later card with the same id.
func TestUndoLoginOnly(t *testing.T) {
	c := newServer(t)
	c.setup()
	add := func(name string) string {
		_, svc := c.do("POST", "/api/v1/services", map[string]any{"name": name, "url": "https://" + name + ".example.com"}, true)
		return serviceID(svc)
	}
	id := add("notes")
	c.do("PATCH", "/api/v1/services/"+id, map[string]any{"loginSet": "Authelia"}, true)
	c.do("PATCH", "/api/v1/services/"+id, map[string]any{"name": "Mine"}, true)
	if code := undoLast(c, "service.login"); code != 204 {
		t.Fatal(code)
	}
	if svc := services(c, "")[0]; svc["name"] != "Mine" || svc["loginSet"] != "" {
		t.Fatalf("only the sign-in goes back: %v", svc)
	}

	c.do("PATCH", "/api/v1/services/"+id, map[string]any{"loginSet": "none"}, true)
	c.do("PATCH", "/api/v1/services/"+id, map[string]any{"loginSet": "Authelia"}, true)
	c.do("DELETE", "/api/v1/services/"+id, nil, true)
	if again := add("wiki"); again != id {
		t.Fatalf("the id is used again: %s, was %s", again, id)
	}
	if code := undoLast(c, "service.login"); code != 400 {
		t.Fatalf("another card: %d", code)
	}
	if svc := services(c, "")[0]; svc["name"] != "wiki" || svc["loginSet"] != "" {
		t.Fatalf("the new card: %v", svc)
	}
}

// SQLite gives the id of the last card, once deleted, to the next one.
func TestNewCardDoesNotInheritADeletedOne(t *testing.T) {
	c, run, pass := lateServer(t)
	x := notes("a")
	x.labels = map[string]string{"farranest.login": "Authelia"}
	run(x)
	pass()
	id := serviceID(services(c, "")[0])
	c.do("DELETE", "/api/v1/services/"+id, nil, true)
	if code := undoLast(c, "service.delete"); code != 204 {
		t.Fatal(code)
	}
	if svc := services(c, "")[0]; loginText(svc) != "Authelia app" || svc["usage"] == nil {
		t.Fatalf("undoing the deletion brings its container back: %v", svc)
	}
	c.do("DELETE", "/api/v1/services/"+id, nil, true)
	_, svc := c.do("POST", "/api/v1/services", map[string]any{"name": "Blog", "url": "https://blog.example.com"}, true)
	if serviceID(svc) != id {
		t.Fatalf("the id is used again: %v, was %s", svc["id"], id)
	}
	if svc := services(c, "")[0]; svc["login"] != nil || svc["usage"] != nil {
		t.Fatalf("a new card has nothing of the deleted one: %v", svc)
	}
	if _, mons := serviceMonitors(c, "Blog"); len(mons) != 0 {
		t.Fatalf("nor its monitors: %v", mons)
	}
}

// A monitor made in the same call is more than the padlock.
func TestLoginWithAMonitorIsAnUpdate(t *testing.T) {
	c := newServer(t)
	c.setup()
	_, svc := c.do("POST", "/api/v1/services", map[string]any{"name": "notes", "url": "https://notes.example.com"}, true)
	last := func() (a string) {
		c.srv.Store.DB.QueryRow(`SELECT action FROM audit WHERE target=? ORDER BY id DESC LIMIT 1`, "service:"+serviceID(svc)).Scan(&a)
		return a
	}
	for i, want := range []string{"service.update", "service.login"} { // the second time it has its monitor
		c.do("PATCH", "/api/v1/services/"+serviceID(svc), map[string]any{"loginSet": []string{"Authelia", "none"}[i], "createMonitor": true}, true)
		if got := last(); got != want {
			t.Fatalf("change %d: %s, want %s", i+1, got, want)
		}
	}
	if services(c, "")[0]["monitorId"] == nil {
		t.Fatal("the monitor was made")
	}
}
