package mcp

import (
	"fmt"
	"net/url"
	"strings"
)

func serviceFields(required bool) []param {
	return []param{
		{Name: "name", Type: "string", Desc: "Its name.", Required: required},
		{Name: "url", Type: "string", Desc: "Address it opens (http:// or https://).", Required: required},
		{Name: "group", Type: "string", Desc: "Heading it goes under."},
		{Name: "description", Type: "string", Desc: "One line under the name."},
		{Name: "monitorId", Type: "integer", Desc: "Monitor that gives its status; 0, none."},
		{Name: "createMonitor", Type: "boolean", Desc: "Also create an http monitor of its address."},
	}
}

func pService() param {
	return param{Name: "serviceId", Type: "integer", Desc: "Service id.", Required: true, Min: 1}
}

func onService(_ *world, a args) []string { return []string{key("service", a.num("serviceId"))} }

func onNewService(_ *world, a args) []string {
	return append([]string{key("address", a.str("url"))}, givenMonitor(a)...)
}

// givenMonitor: a card that takes a monitor takes it along when it is archived.
func givenMonitor(a args) []string {
	if m := a.num("monitorId"); m != 0 {
		return []string{key("monitor", m)}
	}
	return nil
}

func onEditedService(w *world, a args) []string {
	out := append(onService(w, a), givenMonitor(a)...)
	if u := a.str("url"); u != "" {
		for _, s := range append(w.svcs(), w.archivedSvcs()...) {
			if s.ID == a.num("serviceId") && s.URL == u {
				return out
			}
		}
		out = append(out, key("address", u))
	}
	return out
}

func onDiscovered(_ *world, a args) []string {
	return []string{key("discovered", a.num("discoveredId"))}
}

func onIgnored(_ *world, a args) []string {
	return []string{key("ignored", a.str("kind")+":"+a.str("ref"))}
}

// serviceText is what of a card may come from outside: discovery takes its name and
// description from the network.
var serviceText = []string{"$.name", "$.description", "$.login.provider", "$.loginSet"}

var serviceTools = []tool{
	{Name: "create_service", Title: "Add service", Scopes: admin, Class: Reversible, On: onNewService,
		Description: "Adds a card to Home. Look first with list_services archived=true, list_discovered and list_ignored: one that was there is recovered, not added again.",
		Params:      serviceFields(true),
		Untrusted:   serviceText,
		Build: func(a args) call {
			return call{Method: "POST", Path: "/api/v1/services", Body: bodyOf(a, serviceFields(true))}
		}},
	{Name: "edit_service", Title: "Edit service", Scopes: admin, Class: Reversible, On: onEditedService, Idempotent: true,
		Description: "Changes a Home card: only the fields you pass.",
		Params:      append([]param{pService()}, serviceFields(false)...),
		Untrusted:   serviceText,
		Build: func(a args) call {
			return call{Method: "PATCH", Path: "/api/v1/services/" + id(a, "serviceId"), Body: bodyOf(a, serviceFields(false))}
		}},
	{Name: "set_service_state", Title: "Archive or recover a service", Scopes: admin, Class: Reversible, On: onService, Idempotent: true,
		Description: "archive takes a service and its monitors off Home without deleting anything; recover brings them back.",
		Params: []param{pService(),
			{Name: "action", Type: "string", Desc: "What to do.", Required: true, Enum: []string{"archive", "recover"}}},
		Untrusted: serviceText,
		Build: func(a args) call {
			route := "/archive"
			if a.str("action") == "recover" {
				route = "/unarchive"
			}
			return call{Method: "POST", Path: "/api/v1/services/" + id(a, "serviceId") + route, Body: map[string]any{}}
		}},
	{Name: "list_discovered", Title: "Discovered services", Scopes: read, Class: Look, Idempotent: true,
		Description: "Services Farranest found on its own and has not added to Home: they wait for someone to accept or dismiss them.",
		Untrusted:   []string{"$[*].name", "$[*].url", "$[*].image", "$[*].sourceRef", "$[*].container"},
		Empty: func(*world, args) string {
			return "Nothing waits here. What was accepted is in list_services; what a person removed, in list_ignored; a dismissed one comes back by undoing it (list_audit action=discovered)."
		},
		Build: func(a args) call { return call{Method: "GET", Path: "/api/v1/discovered"} }},
	{Name: "decide_discovered", Title: "Accept or dismiss a discovered service", Scopes: admin, Class: Reversible, On: onDiscovered,
		Description: "accept adds a discovered service to Home; dismiss keeps it out.",
		Params: []param{{Name: "discoveredId", Type: "integer", Desc: "Its id (from list_discovered).", Required: true, Min: 1},
			{Name: "action", Type: "string", Desc: "What to do.", Required: true, Enum: []string{"accept", "dismiss"}},
			{Name: "createMonitor", Type: "boolean", Desc: "accept: also watch it (default true)."}},
		Untrusted: serviceText,
		Build: func(a args) call {
			p := "/api/v1/discovered/" + id(a, "discoveredId")
			if a.str("action") == "dismiss" {
				return call{Method: "POST", Path: p + "/dismiss", Body: map[string]any{}}
			}
			watch := true
			if a.has("createMonitor") {
				watch, _ = a["createMonitor"].(bool)
			}
			return call{Method: "POST", Path: p + "/accept", Body: map[string]any{"createMonitor": watch}}
		}},
	{Name: "scan_services", Title: "Look for services", Scopes: admin, Class: Reversible, Idempotent: true,
		Description: "Looks for new services now. What it finds is in list_services or list_discovered a moment later.",
		Build: func(a args) call {
			return call{Method: "POST", Path: "/api/v1/discovery/scan", Body: map[string]any{}}
		}},
	{Name: "list_ignored", Title: "Ignored", Scopes: read, Class: Look, Idempotent: true,
		Description: "What Farranest does not add again because a person removed it: services, containers (without a monitor) and thresholds. Look here when something is missing and nothing else has it.",
		Params:      []param{pName()},
		Untrusted:   []string{"$[*].name", "$[*].ref", "$[*].target"},
		Empty: func(w *world, a args) string {
			if a.str("query") == "" {
				return "Farranest is not ignoring anything."
			}
			return w.nothing(a.str("query"))
		},
		Build: func(a args) call {
			return call{Method: "GET", Path: withQuery("/api/v1/ignored", query(a))}
		}},
	{Name: "stop_ignoring", Title: "Stop ignoring", Scopes: admin, Class: Reversible, On: onIgnored,
		Description: "Farranest adds it again, with its monitor, when it next finds it: within a minute or so if it still exists.",
		Params: []param{{Name: "kind", Type: "string", Desc: "As list_ignored gives it.", Required: true, Enum: []string{"service", "container", "threshold"}},
			{Name: "ref", Type: "string", Desc: "As list_ignored gives it.", Required: true}},
		Untrusted: []string{"$.name", "$.ref", "$.target"},
		Build: func(a args) call {
			return call{Method: "POST", Path: "/api/v1/ignored/stop", Body: map[string]any{"kind": a.str("kind"), "ref": a.str("ref")}}
		}},
}

func query(a args) url.Values {
	q := url.Values{}
	if s := a.str("query"); s != "" {
		q.Set("q", s)
	}
	return q
}

// nothing is what an empty list says: where what was asked for is, so that the
// next call finds it.
func (w *world) nothing(q string) string {
	path := func(p string, more ...string) string {
		v := url.Values{}
		if q != "" {
			v.Set("q", q)
		}
		for i := 0; i < len(more); i += 2 {
			v.Set(more[i], more[i+1])
		}
		return withQuery(p, v)
	}
	var found []string
	add := func(n int, one, many, how string) {
		if n > 0 {
			found = append(found, fmt.Sprintf("%s (%s)", count(n, one, many), how))
		}
	}
	size := func(p string) int {
		var l []struct{}
		w.get(p, &l)
		return len(l)
	}
	active := size(path("monitors", "state", "active"))
	paused := size(path("monitors", "state", "paused"))
	archived := size(path("monitors", "state", "archived"))
	add(active, "active monitor", "active monitors", "list_monitors")
	add(paused, "paused monitor", "paused monitors", "list_monitors state=paused")
	add(archived, "archived monitor", "archived monitors", "list_monitors state=archived")
	add(size(path("monitors", "state", "any", "all", "1"))-active-paused-archived, "monitor of Farranest's own", "monitors of Farranest's own", "list_monitors all=true state=any")
	add(size(path("services")), "service on Home", "services on Home", "list_services")
	add(size(path("services", "state", "archived")), "archived service", "archived services", "list_services archived=true")
	add(size(path("discovered")), "discovered service", "discovered services", "list_discovered")
	add(size(path("ignored")), "ignored", "ignored", "list_ignored")
	switch {
	case len(found) > 0 && q != "":
		return "None here. Elsewhere, matching: " + strings.Join(found, "; ") + "."
	case len(found) > 0:
		return "None here. There are: " + strings.Join(found, "; ") + "."
	case q != "":
		return "No monitor, service, discovered or ignored one matches, archived included. Try one word of the name, list them without query (state=any, archived=true), or look in list_containers and list_audit."
	}
	return "None here, nor anywhere else."
}

// archivedToo: things with that name are also archived, where the list that was
// asked for does not look.
func (w *world) archivedToo(kind, q, how string) string {
	v := url.Values{"state": {"archived"}}
	if q != "" {
		v.Set("q", q)
	}
	var l []struct{}
	if w.get(withQuery(kind+"s", v), &l); len(l) == 0 {
		return ""
	}
	return "There is also: " + count(len(l), "archived "+kind, "archived "+kind+"s") + " (" + how + ")."
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
