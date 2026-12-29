package mcp

import (
	"net"
	"net/netip"
	"net/url"
	"strings"
)

// Tools that read inside a machine to find out why something fails.

const lookNote = " A secret may still show in it: leave it out of your answer."

func pPeriod() []param {
	return []param{
		{Name: "since", Type: "string", Desc: "From when: 2026-01-31T22:00:00Z, or how long ago (90m, 6h, 2d)."},
		{Name: "until", Type: "string", Desc: "Until when, written the same way."},
	}
}

// getWith is a GET that passes the given arguments on as parameters.
func getWith(path func(a args) string, params ...string) func(a args) call {
	return func(a args) call {
		q := logsQuery(a)
		for _, p := range params {
			if s := a.str(p); s != "" {
				q.Set(p, s)
			}
		}
		return call{Method: "GET", Path: withQuery(path(a), q)}
	}
}

func staticPath(path string) func(a args) string {
	return func(args) string { return path }
}

func ofMachine(rest string) func(a args) string {
	return func(a args) string { return "/api/v1/machines/" + id(a, "machineId") + rest }
}

func ofContainer(rest string) func(a args) string {
	return func(a args) string { return "/api/v1/containers/" + url.PathEscape(a.str("container")) + rest }
}

// checkClass: a check inside the house only looks, and of a web address only
// its front page: on a badly made device opening another address does something
// (/reboot). One to anywhere else can carry what the assistant has read out of
// the house, in the address itself or in the name a DNS server is asked for.
// So a person sees those first, and so do private IPv6 addresses (fc00::/7):
// half of one is free to write in, and a router may log it. Redirects are never followed (fleet.CheckFrom).
func checkClass(a args) Class {
	host := a.str("target")
	switch a.str("type") {
	case "http":
		u, err := url.Parse(host)
		if err != nil || *u != (url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}) || u.Path != "" && u.Path != "/" {
			return Ask
		}
		host = u.Hostname()
	case "tcp":
		h, _, err := net.SplitHostPort(host)
		if err != nil {
			return Ask
		}
		host = h
	case "ping":
	default:
		return Ask
	}
	ip, err := netip.ParseAddr(strings.Trim(host, "[]"))
	ip = ip.Unmap()
	if host == "localhost" || err == nil && ip.Zone() == "" && (ip.Is4() && ip.IsPrivate() || ip.IsLoopback()) {
		return Look
	}
	return Ask
}

var machineTools = []tool{
	{Name: "search_machine_logs", Title: "Search a machine's journal", Scopes: logs, Class: Look, Idempotent: true,
		Description: "Searches a machine's systemd journal between two moments: one unit, the kernel, or everything. Use it to see what happened when something failed, also before the last restart (boot: previous). It returns the newest lines that match; truncated says that older ones may match too." + lookNote,
		Params: append([]param{pMachine(true),
			{Name: "unit", Type: "string", Desc: "Only this unit, e.g. docker.service. Any unit, also one Farranest does not watch."},
			{Name: "kernel", Type: "boolean", Desc: "Only the kernel: disks, network cards, memory running out."},
			{Name: "boot", Type: "string", Desc: "Only since the machine started, or only the time before that.", Enum: []string{"current", "previous"}},
			{Name: "priority", Type: "string", Desc: "This severity or worse.", Enum: []string{"emerg", "alert", "crit", "err", "warning", "notice", "info", "debug"}},
			pQuery(), pLines()}, pPeriod()...),
		Untrusted: []string{"$.lines", "$.note"},
		Build: func(a args) call {
			c := getWith(ofMachine("/logs"), "unit", "boot", "priority", "since", "until")(a)
			if v, _ := a["kernel"].(bool); v {
				sep := "?"
				if strings.Contains(c.Path, "?") {
					sep = "&"
				}
				c.Path += sep + "kernel=1"
			}
			return c
		}},
	{Name: "search_container_logs", Title: "Search a container's log", Scopes: logs, Class: Look, Idempotent: true,
		Description: "Searches a container's log between two moments. container_logs gives only its last lines." + lookNote,
		Params:      append([]param{pContainer(), pQuery(), pLines()}, pPeriod()...),
		Untrusted:   []string{"$.lines", "$.note"},
		Build:       getWith(ofContainer("/logs/search"), "since", "until")},
	{Name: "machine_processes", Title: "Processes", Scopes: logs, Class: Look, Idempotent: true,
		Description: "Processes of a machine using most CPU and most memory, with their command, unit or container, and the ones blocked waiting for a disk or a network mount." + lookNote,
		Params:      []param{pMachine(true)},
		Untrusted:   []string{"$.byCpu", "$.byMemory", "$.blocked"},
		Build:       getWith(ofMachine("/processes"))},
	{Name: "machine_storage", Title: "Mounts and free space", Scopes: read, Class: Look, Idempotent: true,
		Description: "Every mount of a machine with its space and inodes, and the ones that are down: state timeout (it does not answer, such as a network folder whose server is off), unmounted (it should be mounted and is not) or error.",
		Params:      []param{pMachine(true)},
		Untrusted:   []string{"$.filesystems"},
		Build:       getWith(ofMachine("/storage"))},
	{Name: "folder_sizes", Title: "What takes the space", Scopes: logs, Class: Look, Idempotent: true,
		Description: "What takes the space under a folder of a machine: its largest folders and files, and deleted files that a process still holds. Start with the mount that machine_storage shows full. It takes up to 25 seconds.",
		Params:      []param{pMachine(true), {Name: "path", Type: "string", Desc: "Folder, e.g. /var.", Required: true}},
		Untrusted:   []string{"$.path", "$.mount", "$.folders", "$.files", "$.deleted", "$.note"},
		Build:       getWith(ofMachine("/storage/usage"), "path")},
	{Name: "search_units", Title: "All systemd units", Scopes: read, Class: Look, Idempotent: true,
		Description: "All systemd units of a machine with their state, also those Farranest does not watch, and when each timer last ran and runs next.",
		Params: []param{pMachine(true),
			{Name: "state", Type: "string", Desc: "Only those in this state.", Enum: []string{"active", "reloading", "inactive", "failed", "activating", "deactivating"}},
			{Name: "type", Type: "string", Desc: "Only this type (default: services, timers, sockets, mounts and paths).", Enum: []string{"service", "timer", "socket", "mount", "automount", "path", "target"}}},
		Untrusted: []string{"$.units"},
		Build:     getWith(ofMachine("/systemd"), "state", "type")},
	{Name: "get_unit", Title: "A systemd unit", Scopes: logs, Class: Look, Idempotent: true,
		Description: "A systemd unit of a machine: how it ended, how often it restarted, what it depends on and the state of each, and its definition files." + lookNote,
		Params:      []param{pMachine(true), {Name: "unit", Type: "string", Desc: "Unit name, e.g. ollama.service.", Required: true}},
		Untrusted:   []string{"$.name", "$.description", "$.load", "$.active", "$.sub", "$.enabled", "$.triggers", "$.properties", "$.links", "$.files"},
		Build: func(a args) call {
			return call{Method: "GET", Path: ofMachine("/systemd/")(a) + url.PathEscape(a.str("unit"))}
		}},
	{Name: "listening_ports", Title: "Listening ports", Scopes: read, Class: Look, Idempotent: true,
		Description: "Ports a machine listens on, on which address, and whose each one is: process, unit or container. Use it when an address does not answer or two programs want the same port.",
		Params:      []param{pMachine(true)},
		Untrusted:   []string{"$.ports"},
		Build:       getWith(ofMachine("/ports"))},
	{Name: "inspect_container", Title: "Container detail", Scopes: logs, Class: Look, Idempotent: true,
		Description: "How a container is set up and what happened to it: mounts, command, user, restart policy, exit code, whether it ran out of memory, output of its last health checks and Docker events of the last day. Of its variables it gives only the names." + lookNote,
		Params:      []param{pContainer()},
		Untrusted:   []string{"$.id", "$.name", "$.image", "$.state", "$.startedAt", "$.finishedAt", "$.restart", "$.networkMode", "$.error", "$.user", "$.workingDir", "$.command", "$.envNames", "$.envHints", "$.mounts", "$.health", "$.events", "$.note"},
		Build:       getWith(ofContainer("/detail"))},
	{Name: "list_app_files", Title: "Configuration files of an app", Scopes: logs, Class: Look, Idempotent: true,
		Description: "Configuration files that a container's app declares: its compose file, its .env and what is inside the folders it mounts. Read one with read_app_file. skipped says what was left out and why.",
		Params:      []param{pContainer()},
		Untrusted:   []string{"$.files", "$.skipped"},
		Build:       getWith(ofContainer("/files"))},
	{Name: "read_app_file", Title: "Read a configuration file", Scopes: logs, Class: Look, Idempotent: true,
		Description: "One of the files list_app_files gives. Its secret values are replaced with ‹hidden›, and so is every value of a .env. Its version goes with a change of it (edit_app_config)." + lookNote,
		Params:      []param{pContainer(), {Name: "path", Type: "string", Desc: "Path as list_app_files gives it.", Required: true, MaxLen: 4096}},
		Untrusted:   []string{"$.path", "$.kind", "$.content", "$.version", "$.error"},
		Build:       getWith(ofContainer("/files/content"), "path")},
	editTool,
	commandTool,
	{Name: "check_from_machine", Title: "Check from a machine", Scopes: admin, ClassOf: checkClass, On: onCheck, Idempotent: true,
		Description: "One network check made from a machine, without creating a monitor: does this address, port or name answer from there? The machine must allow checks (its field checks is ready). It returns the outcome, never the response. A web address can't carry parameters or a password, and a redirect is told, not followed. To a private IPv4 address or localhost, tcp, ping and the front page of a web address (no path) only look; anything else, such as a path, a name or another IPv6 address, may wait for a person.",
		Params: []param{pMachine(true),
			{Name: "type", Type: "string", Desc: "What to check.", Required: true, Enum: []string{"http", "tcp", "ping", "dns"}},
			{Name: "target", Type: "string", Desc: "http: the address, http://127.0.0.1:8096/; tcp: host:port; ping and dns: a name or address.", Required: true},
			{Name: "ignoreTls", Type: "boolean", Desc: "Accept any certificate."},
			{Name: "dnsServer", Type: "string", Desc: "For dns: the server to ask (default: the machine's)."}},
		Untrusted: []string{"$.message"},
		Build: func(a args) call {
			b := map[string]any{"type": a.str("type"), "target": a.str("target")}
			for _, k := range []string{"ignoreTls", "dnsServer"} {
				if a.has(k) {
					b[k] = a[k]
				}
			}
			return call{Method: "POST", Path: ofMachine("/check")(a), Body: b}
		}},
}

func onCheck(_ *world, a args) []string {
	return []string{key("check", id(a, "machineId")+":"+a.str("type")+":"+a.str("target"))}
}
