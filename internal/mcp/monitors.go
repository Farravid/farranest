package mcp

import "net/url"

// monitorFields are what the tools set, named as in the API. The target is never
// required: a push monitor has none, and the API says when one is missing.
func monitorFields(nameRequired bool) []param {
	return []param{
		{Name: "name", Type: "string", Desc: "Its name.", Required: nameRequired},
		{Name: "target", Type: "string", Desc: "What it checks: http, a URL; tcp and tls, host:port; ping, a host; dns and domain, a name; push, empty: the service calls in."},
		{Name: "interval", Type: "integer", Desc: "Seconds between checks (default 60).", Min: 10, Max: 86400},
		{Name: "timeout", Type: "integer", Desc: "Seconds it waits (default 10).", Min: 1, Max: 120},
		{Name: "retries", Type: "integer", Desc: "Failures in a row before it alerts (default 3; push, 1).", Min: 1, Max: 20},
		{Name: "expectedStatus", Type: "string", Desc: "http: good codes, \"200-299,401\"."},
		{Name: "keyword", Type: "string", Desc: "http: text to look for in the page."},
		{Name: "keywordMode", Type: "string", Desc: "Whether the text must be there.", Enum: []string{"present", "absent"}},
		{Name: "ignoreTls", Type: "boolean", Desc: "http: accept any certificate."},
		{Name: "allowLoginPage", Type: "boolean", Desc: "http: a sign-in page is a good answer."},
		{Name: "notify", Type: "boolean", Desc: "Send notices when it fails."},
		{Name: "checkFrom", Type: "integer", Desc: "Machine whose agent checks (http, tcp, ping, dns); 0, Farranest itself."},
	}
}

// monitorTypes leaves out docker: Farranest gives every container its monitor.
var monitorTypes = []string{"http", "tcp", "ping", "dns", "tls", "domain", "push"}

// bodyOf is the request body: the arguments whose names are those of the API.
func bodyOf(a args, ps []param) map[string]any {
	b := map[string]any{}
	for _, p := range ps {
		if a.has(p.Name) {
			b[p.Name] = a[p.Name]
		}
	}
	return b
}

func pState(desc string, states ...string) param {
	return param{Name: "state", Type: "string", Desc: desc, Enum: states}
}

func pName() param {
	return param{Name: "query", Type: "string", Desc: "Only those with these words in the name or address."}
}

func onMonitor(_ *world, a args) []string { return []string{key("monitor", a.num("monitorId"))} }

func onNewMonitor(_ *world, a args) []string {
	if t := a.str("target"); t != "" {
		return []string{key("address", t)}
	}
	return []string{key("new", a.str("name"))}
}

// onEditedMonitor: a new address is one more thing it acts on.
func onEditedMonitor(w *world, a args) []string {
	out := onMonitor(w, a)
	if t := a.str("target"); t != "" {
		var m struct{ Target string }
		if !w.get("monitors/"+id(a, "monitorId"), &m) || m.Target != t {
			out = append(out, key("address", t))
		}
	}
	return out
}

var monitorTools = []tool{
	{Name: "monitor_history", Title: "Monitor history", Scopes: read, Class: Look, Idempotent: true,
		Description: "How a monitor has been: its latest checks one by one with their message (latest), or its latency and status over a period.",
		Params: []param{pMonitor("Monitor id."),
			{Name: "range", Type: "string", Desc: "Default latest.", Enum: []string{"latest", "24h", "7d", "30d", "1y"}}},
		Untrusted: []string{"$[*].message"},
		Build: func(a args) call {
			p := "/api/v1/monitors/" + id(a, "monitorId")
			if r := a.str("range"); r != "" && r != "latest" {
				return call{Method: "GET", Path: withQuery(p+"/history", url.Values{"range": {r}})}
			}
			return call{Method: "GET", Path: p + "/heartbeats?limit=30"}
		}},
	{Name: "create_monitor", Title: "Create monitor", Scopes: admin, Class: Reversible, On: onNewMonitor,
		Description: "Creates a monitor. Look first with list_monitors state=any: an archived one is recovered, not created again. Containers get theirs on their own (if one is missing, list_ignored). Passwords, headers and the rest of the options are set in the web.",
		Params:      append([]param{{Name: "type", Type: "string", Desc: "Kind of check.", Required: true, Enum: monitorTypes}}, monitorFields(true)...),
		Untrusted:   []string{"$.name", "$.lastMessage"},
		Build: func(a args) call {
			b := bodyOf(a, monitorFields(true))
			b["type"] = a.str("type")
			return call{Method: "POST", Path: "/api/v1/monitors", Body: b}
		}},
	{Name: "edit_monitor", Title: "Edit monitor", Scopes: admin, Class: Reversible, On: onEditedMonitor, Idempotent: true,
		Description: "Changes a monitor: only the fields you pass.",
		Params:      append([]param{pMonitor("Monitor id.")}, monitorFields(false)...),
		Untrusted:   []string{"$.name", "$.lastMessage"},
		Build: func(a args) call {
			return call{Method: "PATCH", Path: "/api/v1/monitors/" + id(a, "monitorId"), Body: bodyOf(a, monitorFields(false))}
		}},
	{Name: "set_monitor_state", Title: "Pause, archive or recover a monitor", Scopes: admin, Class: Reversible, On: onMonitor, Idempotent: true,
		Description: "pause stops its checks and resume starts them again. archive takes it off the lists and keeps its history; recover brings an archived one back.",
		Params: []param{pMonitor("Monitor id."),
			{Name: "action", Type: "string", Desc: "What to do.", Required: true, Enum: []string{"pause", "resume", "archive", "recover"}}},
		Untrusted: []string{"$.name", "$.lastMessage"},
		Build: func(a args) call {
			p := "/api/v1/monitors/" + id(a, "monitorId")
			switch a.str("action") {
			case "archive":
				return call{Method: "POST", Path: p + "/archive", Body: map[string]any{}}
			case "recover":
				return call{Method: "POST", Path: p + "/unarchive", Body: map[string]any{}}
			}
			return call{Method: "POST", Path: p + "/pause", Body: map[string]any{"paused": a.str("action") == "pause"}}
		}},
}
