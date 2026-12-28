package handsoff

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// free are the changes that touch nothing a person can mark: Farranest's own
// settings and records, what adds something new, and what only reads or checks.
// "*" is any one segment, a final "**" any rest.
var free = []string{
	"account/**", "ai/**", "agents/**", "apikeys/**", "approvals/**", "auth/**", "chat/**", "devices/*", "discovery/**",
	"hands-off/**", "homelab/**", "house-review/**", "ignored/stop", "import/**", "map/**", "mcp", "monitors/*/check",
	"network/scan", "notifications/**", "proxmox/settings", "proxmox/test", "push/**", "setup", "setup/**", "skills/**",
	"status-page", "users/**", "discovered/**", "settings", "settings/**",
	"backups/repos/*/refresh", "backups/repos/*/check", "containers/*/files/preview", "machines/*/check", "updates/check",
	"pilot", "pilot/run", "pilot/digest/send", "review/*/ack",
}

func match(pattern string, seg []string) bool {
	p := strings.Split(pattern, "/")
	for i, s := range p {
		if s == "**" {
			return true
		}
		if i >= len(seg) || s != "*" && s != seg[i] {
			return false
		}
	}
	return len(p) == len(seg)
}

// Touches are the resources a request to the API changes; nil when it changes
// none that can be marked. A route it does not know touches everything, so a
// new action is held back until somebody writes it here; known is false for it.
func Touches(method, path string, body []byte) (keys []string, known bool) {
	if method == http.MethodGet || method == http.MethodHead {
		return nil, true
	}
	path, _, _ = strings.Cut(path, "?")
	seg := strings.Split(strings.Trim(strings.TrimPrefix(path, "/api/v1/"), "/"), "/")
	for i := range seg {
		if s, err := url.PathUnescape(seg[i]); err == nil {
			seg[i] = s
		}
	}
	for _, p := range free {
		if match(p, seg) {
			return nil, true
		}
	}
	var in struct {
		MachineID  int64           `json:"machineId"`
		ServiceID  int64           `json:"serviceId"`
		Target     string          `json:"target"`
		DryRun     bool            `json:"dryRun"`
		MonitorIDs json.RawMessage `json:"monitorIds"`
	}
	json.Unmarshal(body, &in)
	id := ""
	if len(seg) > 1 {
		id = seg[1]
	}
	one := func(kind string) ([]string, bool) { return []string{kind + ":" + id}, true }
	switch seg[0] {
	case "services":
		if id == "" {
			return nil, true
		}
		return one("service")
	case "monitors":
		if id == "" { // a new one: it joins the service it names
			if in.ServiceID != 0 {
				return []string{fmt.Sprintf("service:%d", in.ServiceID)}, true
			}
			return nil, true
		}
		return one("monitor")
	case "containers":
		return one("container")
	case "machines":
		return one("machine")
	case "tasks":
		if id != "" {
			return one("task")
		}
		return []string{fmt.Sprintf("machine:%d", in.MachineID)}, true
	case "jobs":
		return one("job")
	case "backups":
		if len(seg) > 2 && seg[2] != "init" {
			return []string{"repo:" + seg[2]}, true
		}
		return []string{fmt.Sprintf("machine:%d", in.MachineID)}, true
	case "incidents":
		return one("incident")
	case "maintenance":
		if id != "" {
			return one("window")
		}
		return window(in.MonitorIDs), true
	case "proxmox":
		if len(seg) > 3 && seg[1] == "guests" {
			return []string{"guest:" + seg[2] + "/" + seg[3]}, true
		}
	case "runbooks":
		if in.DryRun {
			return nil, true
		}
		if in.Target != "" {
			return []string{"named:" + in.Target}, true
		}
		return []string{Unknown}, true
	case "updates":
		switch {
		case len(seg) > 2 && seg[1] == "runs":
			return []string{"run:" + seg[2]}, true
		case len(seg) > 2 && seg[1] == "fixes":
			return []string{"fix:" + seg[2]}, true
		case len(seg) > 2:
			return one("container")
		}
	case "pilot":
		if len(seg) > 2 && seg[1] == "actions" {
			return []string{"action:" + seg[2]}, true
		}
	case "review", "audit": // undoing: the entry says what, in many ways
		return []string{Unknown}, true
	}
	return []string{Unknown}, false
}

// window are the monitors a maintenance covers: with none named, all.
func window(raw []byte) []string {
	var ids []int64
	if json.Unmarshal(raw, &ids) != nil || len(ids) == 0 {
		return []string{Unknown}
	}
	var out []string
	for _, id := range ids {
		out = append(out, fmt.Sprintf("monitor:%d", id))
	}
	return out
}

// Action are the resources one of the pilot's actions changes, by its target
// and its parameters.
func Action(target string, params json.RawMessage) []string {
	var in struct {
		ContainerID string `json:"containerId"`
		Target      string `json:"target"` // the restart runbook's container
		Unit        string `json:"unit"`
		MachineID   int64  `json:"machineId"`
		TaskID      int64  `json:"taskId"`
		Guest       string `json:"guest"`
		RunID       int64  `json:"runId"`
		MonitorID   int64  `json:"monitorId"`
	}
	json.Unmarshal(params, &in)
	var out []string
	if in.ContainerID != "" {
		out = append(out, "container:"+in.ContainerID)
	}
	if in.Target != "" {
		out = append(out, "named:"+in.Target)
	}
	if in.Unit != "" {
		out = append(out, "unit:"+strconv.FormatInt(in.MachineID, 10)+":"+in.Unit)
	}
	if in.TaskID != 0 {
		out = append(out, fmt.Sprintf("task:%d", in.TaskID))
	}
	if in.Guest != "" {
		out = append(out, "guest:"+in.Guest)
	}
	if in.RunID != 0 {
		out = append(out, fmt.Sprintf("run:%d", in.RunID))
	}
	// Whatever fixes what a monitor watches acts on what sustains it.
	if in.MonitorID != 0 {
		out = append(out, fmt.Sprintf("monitor:%d", in.MonitorID))
	}
	kind, ref, _ := strings.Cut(target, ":")
	switch kind {
	case "service", "monitor", "container", "machine":
		out = append(out, target)
	case "update":
		out = append(out, "container:"+ref)
	case "device", "discovered": // neither can be marked
		return nil
	}
	if len(out) == 0 {
		return []string{Unknown}
	}
	return slices.Compact(out)
}
