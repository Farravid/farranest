package mcp

import (
	"net/url"
	"slices"
	"strings"
)

// audited is an entry of the audit log.
type audited struct {
	ID             int64
	Action, Target string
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
// Undoing the rest deletes what it added or touches settings and access.
var undoneFreely = []string{"monitor.update", "monitor.pause", "monitor.archive", "monitor.unarchive", "monitor.delete",
	"service.update", "service.login", "service.archive", "service.unarchive", "service.delete", "discovered.dismiss"}

// undoAsks: also when something else happened to it later, because undoing puts
// back how all of it was before.
func undoAsks(w *world, a args) bool {
	e, ok := w.entry(id(a, "auditId"))
	if !ok || !slices.Contains(undoneFreely, e.Action) {
		return true
	}
	var last []audited
	return !w.get("audit?limit=1&target="+url.QueryEscape(e.Target), &last) || len(last) != 1 || last[0].ID != e.ID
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
	{Name: "undo_change", Title: "Undo a change", Scopes: admin, PersonOnly: true, Class: Reversible, On: onUndone, Asks: undoAsks,
		Description: "Undoes one entry of the audit log that says undoable.",
		Params:      []param{{Name: "auditId", Type: "integer", Desc: "Entry id (from list_audit).", Required: true, Min: 1}},
		Build: func(a args) call {
			return call{Method: "POST", Path: "/api/v1/audit/" + id(a, "auditId") + "/undo", Body: map[string]any{}}
		}},
}
