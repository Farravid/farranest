package mcp

import (
	"net/url"
	"slices"
	"strings"
	"time"
)

// audited is an entry of the audit log.
type audited struct {
	ID                      int64
	At                      time.Time
	Action, Target, Summary string
}

// after: it was recorded later than o.
func (e audited) after(o audited) bool {
	return e.At.After(o.At) || e.At.Equal(o.At) && e.ID > o.ID
}

func (w *world) entry(id string) (audited, bool) {
	var l []audited
	if !w.get("audit?id="+url.QueryEscape(id), &l) || len(l) != 1 {
		return audited{}, false
	}
	return l[0], true
}

// onUndone: undoing acts on what the entry changed.
func onUndone(w *world, a args) []string {
	e, _ := w.entry(id(a, "auditId"))
	kind, rest, _ := strings.Cut(e.Target, ":")
	switch kind {
	case "monitor", "service":
		return []string{e.Target}
	case "maintenance":
		return []string{key("window", rest)}
	}
	return []string{key("audit", a.num("auditId"))}
}

// undoneFreely are the actions whose undoing only puts something back as it was.
// Undoing the rest deletes what it added or touches settings and access. An undo is
// one of them: only those that put an edit back can be undone.
var undoneFreely = []string{"audit.undo", "monitor.update", "monitor.pause", "monitor.archive", "monitor.unarchive",
	"service.update", "service.login", "service.archive", "service.unarchive", "service.delete", "discovered.dismiss"}

// undoAsks: also when something else happened later to it or to what moves with it,
// because undoing puts back how all of it was before.
func undoAsks(w *world, a args) bool {
	e, ok := w.entry(id(a, "auditId"))
	if !ok || !slices.Contains(undoneFreely, e.Action) {
		return true
	}
	last := func(target string) (l []audited, ok bool) {
		return l, w.get("audit?limit=1&target="+url.QueryEscape(target), &l)
	}
	if l, ok := last(e.Target); !ok || len(l) != 1 || l[0].ID != e.ID {
		return true
	}
	others, ok := w.movesWith(e.Target)
	return !ok || slices.ContainsFunc(others, func(target string) bool {
		l, ok := last(target)
		return !ok || len(l) > 0 && l[0].after(e)
	})
}

// movesWith are the service of a monitor, or the monitors of a service: archiving a
// service archives them too. False when it can't be told.
func (w *world) movesWith(target string) (out []string, ok bool) {
	kind, id, _ := strings.Cut(target, ":")
	if kind != "monitor" && kind != "service" {
		return nil, true
	}
	var cards []serviceRef
	if !w.get("services?archived=1", &cards) {
		return nil, false
	}
	var mons []monitorRef
	if kind == "monitor" {
		mons = make([]monitorRef, 1)
		if !w.get("monitors/"+id, &mons[0]) {
			return nil, false
		}
	} else if !w.get("monitors?all=1&state=any", &mons) {
		return nil, false
	}
	link := func(monitor, service string) {
		if monitor == target {
			out = append(out, service)
		} else if service == target {
			out = append(out, monitor)
		}
	}
	for _, m := range mons {
		if m.ServiceID != nil {
			link(key("monitor", m.ID), key("service", *m.ServiceID))
		}
	}
	for _, s := range cards {
		if s.MonitorID != nil {
			link(key("monitor", *s.MonitorID), key("service", s.ID))
		}
	}
	return out, true
}

// refusesUndone: a skill is read as guidance because no tool writes one, and
// undoing its change would.
func refusesUndone(w *world, a args) string {
	if e, _ := w.entry(id(a, "auditId")); strings.HasPrefix(e.Target, "skill:") {
		return "The assistant can't undo a change to a skill: the person does it in Settings › Skills or in the audit log"
	}
	return ""
}

// sayUndone tells the entry on the card: its number says nothing to a person.
func sayUndone(w *world, a args) string {
	e, ok := w.entry(id(a, "auditId"))
	if !ok {
		return ""
	}
	return "“" + strings.Join(strings.Fields(e.Summary), " ") + "” (" + e.Target + ")"
}

var auditTools = []tool{
	{Name: "list_audit", Title: "Audit log", Scopes: read, Class: Look, Idempotent: true,
		Description: "What was changed, by whom and when, newest first: people, keys, agents and Farranest itself. undoable: it can still be undone.",
		Params: []param{
			{Name: "target", Type: "string", Desc: "On what: \"monitor:12\", or \"monitor\" for all of them (service, container, task…)."},
			{Name: "action", Type: "string", Desc: "\"monitor.archive\", or \"monitor\" for all of its actions."},
			{Name: "query", Type: "string", Desc: "Text in the summary, such as a name."},
			{Name: "since", Type: "string", Desc: "Day (2026-01-31) or moment (2026-01-31T18:00:00Z)."},
			{Name: "until", Type: "string", Desc: "The same; a day counts whole."},
			{Name: "limit", Type: "integer", Desc: "How many (default 30).", Min: 1, Max: 200}},
		Untrusted: []string{"$[*].summary", "$[*].target"},
		Empty: func(w *world, a args) string {
			return "No entry matches. Leave out a filter: query alone finds a name whatever happened to it, and target alone, all that happened to one thing."
		},
		Build: func(a args) call {
			q := query(a)
			for _, k := range []string{"target", "action", "since", "until"} {
				if v := a.str(k); v != "" {
					q.Set(k, v)
				}
			}
			q.Set("limit", "30")
			if a.has("limit") {
				q.Set("limit", id(a, "limit"))
			}
			return call{Method: "GET", Path: withQuery("/api/v1/audit", q)}
		}},
	{Name: "undo_change", Title: "Undo a change", Scopes: admin, PersonOnly: true, Class: Reversible, On: onUndone, Asks: undoAsks, Refuses: refusesUndone, Says: sayUndone,
		Description: "Undoes one entry of the audit log that says undoable.",
		Params:      []param{{Name: "auditId", Type: "integer", Desc: "Entry id (from list_audit).", Required: true, Min: 1}},
		Build: func(a args) call {
			return call{Method: "POST", Path: "/api/v1/audit/" + id(a, "auditId") + "/undo", Body: map[string]any{}}
		}},
}
