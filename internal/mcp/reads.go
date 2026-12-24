package mcp

import (
	"net/url"
	"strings"
)

// readTools read what the web shows and no other tool gives. Secrets never
// leave the server: the routes answer with hasSecret and the like.
var readTools = []tool{
	{Name: "get_proxmox", Title: "Proxmox", Scopes: read, Class: Look, Idempotent: true,
		Description: "Proxmox VE as Farranest last read it: the connection's state, nodes, VMs and containers (guests, with their ref qemu/101 or lxc/102, state, resources, whether they may be off, and the machine with an agent inside) and storage.",
		Untrusted: []string{"$.error", "$.nodes[*].name", "$.guests[*].name", "$.guests[*].node", "$.guests[*].tags", "$.guests[*].machineName",
			"$.guests[*].powerMachine", "$.guests[*].reason", "$.storage[*].name", "$.storage[*].node", "$.ambiguous[*].machineName",
			"$.ambiguous[*].guests[*].name", "$.ambiguous[*].others"},
		Build: func(a args) call { return call{Method: "GET", Path: "/api/v1/proxmox"} }},
	{Name: "get_thresholds", Title: "A machine's thresholds", Scopes: read, Class: Look, Idempotent: true,
		Description: "A machine's alert thresholds: metric, target (mount, interface or sensor; null: any), the value above which and for how many minutes, severity, whether it is on and its current status.",
		Params:      []param{pMachine(true)},
		Untrusted:   []string{"$[*].target", "$[*].name", "$[*].message"},
		Build: func(a args) call {
			return call{Method: "GET", Path: "/api/v1/machines/" + id(a, "machineId") + "/thresholds"}
		}},
	{Name: "get_settings", Title: "Farranest settings", Scopes: read, Class: Look, Idempotent: true,
		Description: "Farranest's settings and the state of its parts, without secrets. section: general (address, language, AI, sign-in, weather, Proxmox connection…), network (subnets swept, when to alert), updates (windows, git repositories, registries), discovery (where services are found and whether each source works), config_file (whether it is in use and its problems), outbound (every destination Farranest connects to and why), new_version (of Farranest), scanner (the LAN scanner). A person changes them in the web.",
		Params:      []param{{Name: "section", Type: "string", Required: true, Desc: "Which part.", Enum: settingsSections}},
		Untrusted: []string{"$[*].error", "$[*].endpoint", "$[*].user", "$[*].destination", "$.problems[*].entry", "$.problems[*].message",
			"$.latest", "$.url", "$.interfaces", "$.message"},
		Build: func(a args) call {
			path, ok := settingsPaths[a.str("section")]
			if !ok {
				path = settingsPaths["general"]
			}
			return call{Method: "GET", Path: "/api/v1/" + path}
		}},
	{Name: "get_status_page", Title: "Public status page", Scopes: admin, Class: Look, Idempotent: true,
		Description: "The public status page: whether it is on and its port open, its title and which monitors it shows, under which names and groups.",
		Untrusted:   []string{"$.items[*].name", "$.items[*].group", "$.error"},
		Build:       func(a args) call { return call{Method: "GET", Path: "/api/v1/status-page"} }},
	{Name: "get_self_backup", Title: "Farranest's own copies", Scopes: admin, Class: Look, Idempotent: true, PersonOnly: true,
		Description: "Where Farranest writes the automatic copies of its own data and how the last one went.",
		Untrusted:   []string{"$.last.error"},
		Build:       func(a args) call { return call{Method: "GET", Path: "/api/v1/system/backup/status"} }},
	{Name: "list_update_runs", Title: "Update history", Scopes: read, Class: Look, Idempotent: true,
		Description: "Past and running container updates and reverts, newest first, with their steps and outcome.",
		Params: []param{{Name: "container", Type: "string", Desc: "Only this container, as list_containers gives it."},
			{Name: "limit", Type: "integer", Desc: "How many.", Min: 1, Max: 200},
			{Name: "before", Type: "integer", Desc: "A run id, to continue after it.", Min: 1}},
		Untrusted: []string{"$[*].name", "$[*].assessment", "$[*].diagnosis", "$[*].steps[*].message"},
		Build: func(a args) call {
			q := page(a)
			if s := a.str("container"); s != "" {
				q.Set("container", s)
			}
			return call{Method: "GET", Path: withQuery("/api/v1/updates/runs", q)}
		}},
	{Name: "get_update_run", Title: "An update run", Scopes: read, Class: Look, Idempotent: true,
		Description: "One update, step by step. part=fix gives instead the fix the AI proposed after it failed: explanation, confidence, the changes to each file (secrets masked) and its pull request.",
		Params: []param{{Name: "runId", Type: "integer", Desc: "Run id (from list_update_runs).", Required: true, Min: 1},
			{Name: "part", Type: "string", Desc: "Default: run.", Enum: []string{"run", "fix"}}},
		Untrusted: []string{"$.name", "$.assessment", "$.diagnosis", "$.steps[*].message", "$.explanation", "$.files[*].path",
			"$.files[*].diff", "$.error"},
		Build: func(a args) call {
			path := "/api/v1/updates/runs/" + id(a, "runId")
			if a.str("part") == "fix" {
				path += "/fix"
			}
			return call{Method: "GET", Path: path}
		}},
	{Name: "list_maintenance", Title: "Maintenance windows", Scopes: read, Class: Look, Idempotent: true,
		Description: "Maintenance windows: the monitors each one silences, when it starts and ends, how it repeats, why, who made it and whether it is on now.",
		Untrusted:   []string{"$[*].name", "$[*].reason"},
		Build:       func(a args) call { return call{Method: "GET", Path: "/api/v1/maintenance"} }},
	{Name: "get_device_timeline", Title: "A device's presence", Scopes: read, Class: Look, Idempotent: true,
		Description: "When a LAN device was present or away, and its IP changes, over the last days.",
		Params:      []param{pMAC(), {Name: "days", Type: "integer", Desc: "How far back (default 7).", Min: 1, Max: 90}},
		Build: func(a args) call {
			q := url.Values{}
			if a.has("days") {
				q.Set("days", id(a, "days"))
			}
			return call{Method: "GET", Path: withQuery("/api/v1/devices/"+url.PathEscape(a.str("mac"))+"/timeline", q)}
		}},
	{Name: "list_runbook_runs", Title: "Runbook history", Scopes: read, Class: Look, Idempotent: true,
		Description: "Past and running runbook runs, newest first: who ran them, for which incident, and how each step ended.",
		Params: []param{{Name: "runbookId", Type: "string", Desc: "Only this runbook (from list_runbooks)."},
			{Name: "limit", Type: "integer", Desc: "How many.", Min: 1, Max: 200},
			{Name: "before", Type: "integer", Desc: "A run id, to continue after it.", Min: 1}},
		Untrusted: []string{"$[*].steps[*].summary", "$[*].steps[*].message"},
		Build: func(a args) call {
			q := page(a)
			if s := a.str("runbookId"); s != "" {
				q.Set("runbook", s)
			}
			return call{Method: "GET", Path: withQuery("/api/v1/runbooks/runs", q)}
		}},
	{Name: "list_review", Title: "Review", Scopes: read, Class: Look, Idempotent: true,
		Description: "What Farranest added on its own and what waits for approval. Only a person decides on them, in the web.",
		Params:      []param{{Name: "all", Type: "boolean", Desc: "Also what was already decided."}},
		Untrusted:   []string{"$[*].title", "$[*].summary"},
		Build: func(a args) call {
			q := url.Values{}
			if v, _ := a["all"].(bool); v {
				q.Set("all", "1")
			}
			return call{Method: "GET", Path: withQuery("/api/v1/review", q)}
		}},
	{Name: "get_repo", Title: "A backup repository", Scopes: read, Class: Look, Idempotent: true,
		Description: "One restic repository, as list_repos gives it, to follow a check or a restore.",
		Params:      []param{{Name: "repoId", Type: "integer", Desc: "Repository id (from list_repos).", Required: true, Min: 1}},
		Untrusted:   []string{"$.lastSnapshot.hostname", "$.lastSnapshot.tags", "$.lastSnapshot.paths", "$.readError", "$.check.error", "$.restores[*].error"},
		Build:       func(a args) call { return call{Method: "GET", Path: "/api/v1/backups/repos/" + id(a, "repoId")} }},
	{Name: "get_task_version", Title: "A saved version of a task", Scopes: admin, Class: Look, Idempotent: true,
		Description: "A task as it was saved in one version (get_task lists them), with its script. An adopted task's script is left out (scriptHidden): a person sees it in the web.",
		Params: []param{{Name: "taskId", Type: "integer", Desc: "Task id (from list_tasks).", Required: true, Min: 1},
			{Name: "version", Type: "integer", Desc: "Version number.", Required: true, Min: 1}},
		Untrusted: []string{"$.def.title", "$.def.script"},
		Build: func(a args) call {
			return call{Method: "GET", Path: "/api/v1/tasks/" + id(a, "taskId") + "/versions/" + id(a, "version")}
		}},
	{Name: "get_agent_history", Title: "An AI agent's history", Scopes: read, Class: Look, Idempotent: true,
		Description: "part=activity: an agent's latest calls and people's corrections, newest first, further back than get_agent. part=version: its instructions, model and budget as saved in one version.",
		Params: []param{pAgent(), {Name: "part", Type: "string", Desc: "Default: activity.", Enum: []string{"activity", "version"}},
			{Name: "version", Type: "integer", Desc: "With part=version: a saved version (get_agent lists them); 0 or none: the original."},
			{Name: "limit", Type: "integer", Desc: "How many calls (default 50).", Min: 1, Max: 500}},
		Untrusted: []string{"$[*].subject", "$[*].verdict", "$[*].error", "$[*].action", "$[*].tools[*].note", "$.note"},
		Build: func(a args) call {
			path := "/api/v1/agents/" + url.PathEscape(a.str("agentId"))
			if a.str("part") == "version" {
				return call{Method: "GET", Path: path + "/versions/" + id(a, "version")}
			}
			q := url.Values{}
			if a.has("limit") {
				q.Set("limit", id(a, "limit"))
			}
			return call{Method: "GET", Path: withQuery(path+"/activity", q)}
		}},
	{Name: "get_house_review", Title: "House review", Scopes: read, Class: Look, Idempotent: true,
		Description: "What the daily review of the whole homelab found that is not a failure yet (disks that fill, backups that shrank or were never tried, certificates, restarts, new errors, memory, broken connections, what has no backup or monitor), with its proof, why it matters and what to do; what went away in the last week; and how the last review went, with what it could not look at and why (unread): that is not known to be fine. What was found in a log comes without its proof, why and what to do, and with needsScope, unless the key has the logs permission.",
		Untrusted: []string{"$.findings[*].name", "$.findings[*].title", "$.findings[*].detail", "$.findings[*].proof", "$.findings[*].why", "$.findings[*].todo",
			"$.findings[*].resource", "$.findings[*].link", "$.findings[*].action", "$.ended[*].name", "$.ended[*].title", "$.ended[*].detail", "$.ended[*].proof", "$.ended[*].why", "$.ended[*].todo",
			"$.ended[*].resource", "$.ended[*].link", "$.ended[*].action", "$.last.unread[*].machine", "$.last.unread[*].names", "$.last.unread[*].why", "$.last.error"},
		Build: func(a args) call { return call{Method: "GET", Path: "/api/v1/house-review"} }},
	{Name: "get_pilot_digest", Title: "Autopilot summary", Scopes: read, Class: Look, Idempotent: true,
		Description: "The autopilot's summary of a day or a week: what changed, what it did, what waits for approval and the incidents.",
		Params:      []param{{Name: "period", Type: "string", Desc: "Default: day.", Enum: []string{"day", "week"}}},
		Untrusted: []string{"$.text", "$.changes[*].summary", "$.actions[*].title", "$.actions[*].reason", "$.actions[*].result",
			"$.actions[*].note", "$.awaiting[*].title", "$.incidents[*].monitorName"},
		Build: func(a args) call {
			q := url.Values{}
			if s := a.str("period"); s != "" {
				q.Set("period", s)
			}
			return call{Method: "GET", Path: withQuery("/api/v1/pilot/digest", q)}
		}},
}

// settingsPaths is the route behind each section of get_settings.
var settingsPaths = map[string]string{
	"general": "settings", "network": "settings/network", "updates": "settings/updates", "discovery": "discovery/providers",
	"config_file": "config-file", "outbound": "outbound", "new_version": "system/new-version", "scanner": "network/scanner",
}

var settingsSections = strings.Fields("general network updates discovery config_file outbound new_version scanner")

// page is the query of a list that goes back in pages.
func page(a args) url.Values {
	q := url.Values{}
	for _, k := range []string{"limit", "before"} {
		if a.has(k) {
			q.Set(k, id(a, k))
		}
	}
	return q
}
