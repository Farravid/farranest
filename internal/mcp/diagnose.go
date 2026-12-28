package mcp

import "net/url"

var diagnoseTools = []tool{
	{Name: "diagnose", Title: "Diagnose a failure", Scopes: read, Class: Look, Idempotent: true,
		Description: "Why does something fail: START HERE. Give ONE of a monitor, container, machine or incident. In one call: its state and since when, the log of the moment it broke, what changed just before, what it depends on and how that is, what else failed at the same time and what was already tried. “notes” is what fixed it before, here or where the symptom was the same: check that the cause is the same one before you rely on it. “dependsOn” is what it needs to work; “sameProject”, containers that only share its compose project. “abnormal” is what points at the cause; “unread” is what could not be read, and why. An empty “abnormal” means that nothing wrong was seen: with something in “unread” it does not mean healthy. With an empty “abnormal”, and unless the person asked for more, this report is enough: answer with it right away. Say that it works, what could not be read, and each message of “errorsLast24h” (the errors and warnings of its log) with how many times and when: they are for the person to know, not a failure to fix. The other tools are for the details it doesn't give." + lookNote,
		Params: []param{
			{Name: "monitorId", Type: "integer", Desc: "Monitor id, from list_monitors."},
			{Name: "container", Type: "string", Desc: "Container id (<machineId>:<name>), from list_containers.", MaxLen: 200},
			{Name: "machineId", Type: "integer", Desc: "Machine id, from list_machines."},
			{Name: "incidentId", Type: "integer", Desc: "Incident id, from list_incidents."},
		},
		Untrusted: []string{"$.abnormal", "$.about", "$.changes", "$.dependsOn", "$.errorsLast24h", "$.logs", "$.notes", "$.sameProject", "$.sameTime", "$.tried", "$.unread", "$.working"},
		Build: func(a args) call {
			q := url.Values{}
			for name, p := range map[string]string{"monitor": "monitorId", "machine": "machineId", "incident": "incidentId"} {
				if a.has(p) {
					q.Set(name, id(a, p))
				}
			}
			if c := a.str("container"); c != "" {
				q.Set("container", c)
			}
			return call{Method: "GET", Path: withQuery("/api/v1/diagnose", q)}
		}},
}
