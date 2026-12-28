package mcp

import (
	"fmt"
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
	case "monitor", "service", "machine", "incident", "container":
		return []string{e.Target}
	case "proxmox":
		return []string{key("guest", rest)}
	case "maintenance":
		return []string{key("window", rest)}
	}
	return []string{key("audit", a.num("auditId"))}
}

// undoneFreely are the actions whose undoing only puts something back as it was.
// Undoing the rest deletes what it added, touches settings and access, or changes a
// machine's name. An undo is
// one of them: only those that put an edit back can be undone.
var undoneFreely = []string{"audit.undo", "monitor.update", "monitor.pause", "monitor.archive", "monitor.unarchive",
	"service.update", "service.login", "service.image", "service.archive", "service.unarchive", "service.delete", "discovered.dismiss",
	"thresholds.update", "proxmox.power", "incident.ack", "incident.unack", "incident.silence", "app.edit"}

// undoAsks: also when something else happened later to it or to what moves with it,
// because undoing puts back how all of it was before.
func undoAsks(w *world, a args) bool {
	e, ok := w.entry(id(a, "auditId"))
	if !ok || !slices.Contains(undoneFreely, e.Action) {
		return true
	}
	last := func(filter, v string) (l []audited, ok bool) {
		return l, w.get("audit?limit=1&"+filter+"="+url.QueryEscape(v), &l)
	}
	if l, ok := last("target", e.Target); !ok || len(l) != 1 || l[0].ID != e.ID {
		return true
	}
	later := func(filter, v string) bool {
		l, ok := last(filter, v)
		return !ok || len(l) > 0 && l[0].after(e)
	}
	switch kind, id, _ := strings.Cut(e.Target, ":"); kind {
	case "incident":
		return w.laterInOutage(e)
	case "machine":
		// A deleted monitor no longer says whose it was.
		if later("target", "ignored:threshold:"+id) || later("action", "monitor.delete") {
			return true
		}
	case "service":
		if later("target", "ignored:service") || later("action", "monitor.delete") {
			return true
		}
	case "discovered":
		return later("target", "ignored:service")
	}
	others, ok := w.movesWith(e.Target)
	return !ok || slices.ContainsFunc(others, func(target string) bool { return later("target", target) })
}

// laterInOutage: something happened later to another incident of the same monitor. When
// it goes from down to degraded, the next one inherits the acknowledgement and the silence,
// and undoing them in the first changes the one still open.
func (w *world) laterInOutage(e audited) bool {
	const most = 50
	monitor := func(target string) (id int64, ok bool) {
		var in struct{ MonitorID int64 }
		ok = w.get("incidents/"+strings.TrimPrefix(target, "incident:"), &in)
		return in.MonitorID, ok
	}
	mine, ok := monitor(e.Target)
	var l []audited
	if !ok || !w.get(fmt.Sprintf("audit?target=incident&limit=%d", most), &l) {
		return true
	}
	seen := map[string]bool{e.Target: true}
	for _, o := range l {
		if !o.after(e) {
			return false
		}
		if seen[o.Target] {
			continue
		}
		seen[o.Target] = true
		if m, ok := monitor(o.Target); !ok || m == mine {
			return true
		}
	}
	return len(l) == most
}

// machineWrites are the monitors a change of their machine writes to: its thresholds are
// monitors, and its new name goes to all of these.
var machineWrites = []string{"machine", "threshold", "smart", "job", "units"}

// movesWith are what a change of the target also writes to, and what writes to it: a
// service and its monitors (archiving it archives them), a machine and its own. False
// when it can't be told.
func (w *world) movesWith(target string) (out []string, ok bool) {
	kind, id, _ := strings.Cut(target, ":")
	if kind != "monitor" && kind != "service" && kind != "machine" {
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
	link := func(monitor, owner string) {
		if monitor == target {
			out = append(out, owner)
		} else if owner == target {
			out = append(out, monitor)
		}
	}
	for _, m := range mons {
		if m.ServiceID != nil {
			link(key("monitor", m.ID), key("service", *m.ServiceID))
		}
		if m.MachineID != 0 && slices.Contains(machineWrites, m.Type) {
			link(key("monitor", m.ID), key("machine", m.MachineID))
		}
		if m.CheckFrom != 0 { // paused when that machine leaves
			link(key("monitor", m.ID), key("machine", m.CheckFrom))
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
