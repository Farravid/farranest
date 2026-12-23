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
	})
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
