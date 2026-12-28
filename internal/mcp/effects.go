package mcp

import (
	"net/url"
	"strings"
)

func onMachine(_ *world, a args) []string { return []string{key("machine", a.num("machineId"))} }
func onIncident(_ *world, a args) []string {
	return []string{key("incident", a.num("incident"))}
}
func onGuest(_ *world, a args) []string {
	return []string{key("guest", a.str("kind")+"/"+id(a, "vmid"))}
}

// guestSaid: a guest has no page of its own; its name must be the only one.
func (w *world) guestSaid(ref string) bool {
	var px struct{ Guests []struct{ Ref, Name string } }
	w.get("proxmox", &px)
	said := false
	for _, g := range px.Guests {
		if g.Ref == ref {
			said = w.said(g.Name)
		}
	}
	for _, g := range px.Guests {
		for _, o := range px.Guests {
			if g.Ref == ref && o.Ref != ref && sameName(o.Name, g.Name) {
				return false
			}
		}
	}
	return said
}

// incidentInCase: an incident is its monitor's, or the one with the number they gave.
func (w *world) incidentInCase(id string) bool {
	var in struct{ MonitorID int64 }
	return w.get("incidents/"+url.PathEscape(id), &in) && (w.theCase()[key("monitor", in.MonitorID)] || w.incidentSaid(id))
}

func onPilotAction(_ *world, a args) []string { return []string{key("pilot", a.num("actionId"))} }

// sayPilotAction tells the action on the card: its number says nothing to a person.
func sayPilotAction(w *world, a args) string {
	if t := w.pilotTitle(a.num("actionId")); t != "" {
		return "“" + strings.Join(strings.Fields(t), " ") + "”"
	}
	return ""
}

func (w *world) pilotTitle(id int64) string {
	var l []struct {
		ID    int64
		Title string
	}
	w.get("pilot/actions?limit=500", &l)
	for _, x := range l {
		if x.ID == id {
			return x.Title
		}
	}
	return ""
}

var (
	pPower     = param{Name: "power", Type: "string", Enum: []string{"always", "intermittent"}, Desc: "always: being off is a failure. intermittent: it is off now and then, without an alert."}
	agentMarks = []string{"$.activity.last.subject", "$.activity.last.verdict", "$.activity.last.error", "$.activity.last.tools[*].note",
		"$.recent[*].subject", "$.recent[*].verdict", "$.recent[*].error", "$.recent[*].tools[*].note", "$.versions[*].note"}
)

func required(p param) param { p.Required = true; return p }

// effectTools change what is neither a monitor nor a service.
var effectTools = []tool{
	{Name: "edit_machine", Title: "Edit a machine", Scopes: admin, Class: Reversible, On: onMachine, Idempotent: true,
		// People tell a machine by its name when they approve something on it.
		Asks:        func(_ *world, a args) bool { return a.has("name") },
		Description: "Changes a machine's name in Farranest, which a person has to approve, or whether it must always be on. It neither turns the machine on or off nor touches its hostname. Only what you give changes.",
		Params:      []param{pMachine(true), {Name: "name", Type: "string", Desc: "New name."}, pPower},
		Untrusted:   []string{"$.name", "$.hostname", "$.sameNameAs", "$.osVersion", "$.disks[*].mount", "$.gpus[*].name", "$.smart[*].model", "$.smart[*].warnings"},
		Build: func(a args) call {
			return call{Method: "PATCH", Path: "/api/v1/machines/" + id(a, "machineId"), Body: bodyOf(a, []param{{Name: "name"}, pPower})}
		}},
	{Name: "set_thresholds", Title: "Change a machine's thresholds", Scopes: admin, Class: Reversible, On: onMachine, Idempotent: true,
		Description: "Replaces the whole list of a machine's alert thresholds. Read get_thresholds first and send that list back with your change: a threshold you leave out is deleted.",
		Params: []param{pMachine(true),
			{Name: "thresholds", Type: "string", Required: true, MaxLen: 32 << 10, Desc: `The whole list, as JSON: [{"id": 12 (leave it out to add one), "metric": "cpu" | "mem" | "swap" | "memPressure" | "disk" | "cpuTemp" | "gpuTemp" | "gpuMem" | "gpuBusy", "target": "/srv" (mount or GPU; null when the metric has only one), "above": 90, "window": 5 (minutes, 1-240), "severity": "warning" | "critical", "enabled": true}]. The metric and target of one that exists do not change.`}},
		Untrusted: []string{"$[*].target", "$[*].name", "$[*].message"},
		Build: func(a args) call {
			return call{Method: "PUT", Path: "/api/v1/machines/" + id(a, "machineId") + "/thresholds", Body: planArg(a.str("thresholds"))}
		}},
	{Name: "mark_guest_power", Title: "Mark whether a Proxmox guest must always run", Scopes: admin, Class: Reversible, On: onGuest, Idempotent: true,
		Description: "Tells Farranest whether a Proxmox VM or container must always run or is stopped now and then. It only changes when Farranest alerts: it neither starts nor stops the guest (start_guest starts one).",
		Params: []param{
			{Name: "kind", Type: "string", Required: true, Enum: []string{"qemu", "lxc"}, Desc: "qemu for a VM, lxc for a container (from get_proxmox)."},
			{Name: "vmid", Type: "integer", Required: true, Min: 1, Desc: "Its number in Proxmox."}, required(pPower)},
		Build: func(a args) call {
			return call{Method: "PUT", Path: "/api/v1/proxmox/guests/" + a.str("kind") + "/" + id(a, "vmid") + "/power", Body: bodyOf(a, []param{pPower})}
		}},
	{Name: "start_guest", Title: "Start a Proxmox guest", Scopes: restart, Class: Ask, On: onGuest, Idempotent: true,
		Description: "Starts a Proxmox VM or container that is stopped and must always run. It refuses one that is locked, marked as stopped now and then, or on a node that is offline, and every one when the Proxmox token only reads (canStart is false in get_proxmox).",
		Params: []param{
			{Name: "kind", Type: "string", Required: true, Enum: []string{"qemu", "lxc"}, Desc: "qemu for a VM, lxc for a container (from get_proxmox)."},
			{Name: "vmid", Type: "integer", Required: true, Min: 1, Desc: "Its number in Proxmox."}},
		Untrusted: []string{"$.name"},
		Build: func(a args) call {
			return call{Method: "POST", Path: "/api/v1/proxmox/guests/" + a.str("kind") + "/" + id(a, "vmid") + "/start"}
		}},
	{Name: "mute_incident", Title: "Acknowledge or silence an incident", Scopes: maint, Class: Reversible, On: onIncident, Idempotent: true,
		Description: "Stops the notices of an open incident, not its checks; the recovery is still announced. acknowledge: a person knows about it, no more notices until it ends. silence: no notices for some minutes. unacknowledge and unsilence bring them back. It fixes nothing.",
		Params: []param{
			{Name: "incident", Type: "integer", Required: true, Min: 1, Desc: "Incident id (from list_incidents)."},
			{Name: "action", Type: "string", Required: true, Enum: []string{"acknowledge", "unacknowledge", "silence", "unsilence"}, Desc: "What to do."},
			{Name: "minutes", Type: "integer", Min: 1, Max: 7 * 24 * 60, Desc: "How long to silence it (default 60)."}},
		Untrusted: []string{"$.message", "$.monitorName", "$.diagnoses"},
		Build: func(a args) call {
			p := "/api/v1/incidents/" + id(a, "incident")
			switch a.str("action") {
			case "acknowledge":
				return call{Method: "POST", Path: p + "/ack", Body: map[string]any{}}
			case "unacknowledge":
				return call{Method: "DELETE", Path: p + "/ack"}
			}
			min := int64(60)
			if a.str("action") == "unsilence" {
				min = 0
			} else if a.has("minutes") {
				min = a.num("minutes")
			}
			return call{Method: "POST", Path: p + "/silence", Body: map[string]any{"minutes": min}}
		}},
	{Name: "scan_network", Title: "Scan the network", Scopes: admin, Class: Ask, Idempotent: true,
		Description: "Sweeps the configured subnets for devices now. What it finds is in list_devices a moment later.",
		Build:       func(a args) call { return call{Method: "POST", Path: "/api/v1/network/scan", Body: map[string]any{}} }},
	{Name: "review_house", Title: "Review the house now", Scopes: admin, Class: Ask, Idempotent: true,
		Description: "Starts the review of the whole homelab now instead of waiting for its time. It takes minutes: what it finds is in get_house_review when it ends.",
		Build: func(a args) call {
			return call{Method: "POST", Path: "/api/v1/house-review/run", Body: map[string]any{}}
		}},
	{Name: "skip_update", Title: "Skip a version", Scopes: admin, Class: Ask, On: onContainer, Idempotent: true,
		Description: "Stops offering one version of a container until a newer one comes out. Without tag, offers again the one that was skipped.",
		Params:      []param{pContainer(), {Name: "tag", Type: "string", MaxLen: 128, Desc: "Version to skip; empty: stop skipping."}},
		Untrusted:   []string{"$.assessment", "$.beyond.assessment", "$.error", "$.history[*].assessment", "$.history[*].diagnosis"},
		Build: func(a args) call {
			return call{Method: "POST", Path: "/api/v1/updates/" + url.PathEscape(a.str("container")) + "/skip", Body: map[string]any{"tag": a.str("tag")}}
		}},
	{Name: "discard_update_fix", Title: "Discard a proposed fix", Scopes: update, Class: Ask,
		Description: "Discards a fix proposal (from propose_update_fix) that no one is going to open. A person can bring it back from the audit log while the update has no newer proposal.",
		Params:      []param{{Name: "fixId", Type: "integer", Desc: "Proposal id.", Required: true, Min: 1}},
		Untrusted:   []string{"$.files[*].diff[*].text", "$.error"},
		Build: func(a args) call {
			return call{Method: "POST", Path: "/api/v1/updates/fixes/" + id(a, "fixId") + "/discard", Body: map[string]any{}}
		}},
	{Name: "restore_task_version", Title: "Go back to a version of a task", Scopes: admin, Class: Ask,
		Description: "Puts a saved version of a Farranest task (from get_task; read it with get_task_version) back on its machine, script and schedule included. It is saved as a new version.",
		Params: []param{
			{Name: "taskId", Type: "integer", Desc: "Task id (from list_tasks).", Required: true, Min: 1},
			{Name: "version", Type: "integer", Desc: "Version to go back to.", Required: true, Min: 1}},
		Untrusted: []string{"$.applyError"},
		Build: func(a args) call {
			return call{Method: "POST", Path: "/api/v1/tasks/" + id(a, "taskId") + "/versions/" + id(a, "version") + "/restore", Body: map[string]any{}}
		}},
	{Name: "restore_agent_version", Title: "Go back to a version of an AI agent", Scopes: admin, Class: Ask,
		Description: "Gives an AI agent back the criteria, model and budget of a saved version (from get_agent; read it with get_agent_history). Its autonomy stays as it is.",
		Params: []param{pAgent(),
			{Name: "version", Type: "integer", Desc: "Version number; 0 is the original.", Required: true},
			{Name: "note", Type: "string", Desc: "Why, for its history."}},
		Untrusted: agentMarks,
		Build: func(a args) call {
			return call{Method: "POST", Path: "/api/v1/agents/" + url.PathEscape(a.str("agentId")) + "/versions/" + id(a, "version") + "/restore",
				Body: bodyOf(a, []param{{Name: "note"}})}
		}},
	{Name: "undo_pilot_action", Title: "Undo an autopilot action", Scopes: admin, Class: Ask, On: onPilotAction, Says: sayPilotAction,
		Description: "Undoes something the autopilot did (undoable in list_pilot_actions); undo_change is for the rest. It also teaches the autopilot not to repeat it on that target.",
		Params:      []param{{Name: "actionId", Type: "integer", Desc: "Action id (from list_pilot_actions).", Required: true, Min: 1}},
		Untrusted:   []string{"$.title", "$.reason", "$.result", "$.note"},
		Build: func(a args) call {
			return call{Method: "POST", Path: "/api/v1/pilot/actions/" + id(a, "actionId") + "/undo", Body: map[string]any{}}
		}},
}
