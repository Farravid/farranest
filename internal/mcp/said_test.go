package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/l10n"
)

// studio is a small homelab over lab's: Blog and Wallboard are services without a
// container (Wallboard, without a monitor too); the name of monitor 93 has an accent, Patio is
// written with and without it; "Films - Kids" has the hyphen in its name;
// incident 12 is of monitor 93 and 34 is another's.
var studio = map[string]string{
	"/api/v1/containers": `[{"id":"1:jellyfin","name":"jellyfin","machineId":1,"monitorId":11},{"id":"1:grafana","name":"grafana","machineId":1},
		{"id":"1:reader-web","name":"reader-web","machineId":1},{"id":"1:reader-web-ocr","name":"reader-web-ocr","machineId":1},
		{"id":"1:immich-server","name":"immich-server","machineId":1},{"id":"1:lookup","name":"lookup","machineId":1},{"id":"1:Como","name":"Como","machineId":1},
		{"id":"1:photos-postgres","name":"photos-postgres","machineId":1,"serviceId":3},{"id":"1:photos-server","name":"photos-server","machineId":1,"serviceId":3},
		{"id":"1:pena","name":"pena","machineId":1},{"id":"1:farranest","name":"farranest","machineId":1,"self":true}]`,
	"/api/v1/services": /* spanish:ok names with accents */ `[{"id":3,"name":"Photos"},{"id":11,"name":"Blog","monitorId":92,"url":"https://blog.example.com"},{"id":12,"name":"Wallboard","url":"https://wall.example.com"},
		{"id":13,"name":"Patio"},{"id":14,"name":"Patió"},{"id":15,"name":"Films - Kids"},{"id":16,"name":"Peña"}]`,
	"/api/v1/services?state=archived":   `[{"id":21,"name":"Gazette"}]`,
	"/api/v1/monitors?all=1":            `[{"id":11,"name":"jellyfin"},{"id":92,"name":"Blog","serviceId":11},{"id":93,"name":"Cámara"},{"id":94,"name":"Incident 34"},{"id":95,"name":"Puerta"}]`,                                                                               // spanish:ok a name with an accent, or what a person writes
	"/api/v1/monitors?all=1&state=any":  `[{"id":11,"name":"jellyfin"},{"id":92,"name":"Blog","serviceId":11},{"id":93,"name":"Cámara"},{"id":95,"name":"Puerta"},{"id":96,"name":"Puerta"},{"id":97,"name":"Attic","type":"http"},{"id":98,"name":"attic","type":"container"}]`, // spanish:ok a name with an accent, or what a person writes
	"/api/v1/machines":                  `[{"id":1,"name":"atlas"},{"id":2,"name":"tower"}]`,
	"/api/v1/machines/1/units":          `[{"name":"café.service"},{"name":"cafe.service"},{"name":"smbd.service"}]`, // spanish:ok a name with an accent, or what a person writes
	"/api/v1/machines/2/units":          `[]`,
	"/api/v1/backups/repos":             `[{"id":1,"name":"Bóveda"},{"id":2,"name":"Boveda"},{"id":3,"name":"Sótano"}]`, // spanish:ok a name with an accent, or what a person writes
	"/api/v1/incidents/12":              `{"id":12,"monitorId":93,"monitorName":"Cámara"}`,                              // spanish:ok a name with an accent, or what a person writes
	"/api/v1/incidents/34":              `{"id":34,"monitorId":95,"monitorName":"Puerta"}`,
	"/api/v1/maintenance":               `[{"id":4,"name":"Night work","monitorIds":[93]}]`,
	"/api/v1/tasks":                     `[{"id":8,"title":"Copy the photos","name":"copy-photos","machineName":"atlas"}]`,
	"/api/v1/jobs":                      `[{"id":9,"title":"Nightly copy","machineName":"tower"},{"id":10,"title":"Nightly copy","machineName":"tower"}]`,
	"/api/v1/updates/runs/7":            `{"id":7,"name":"jellyfin","containerId":"1:jellyfin","from":{"tag":"2"},"to":{"tag":"3"}}`,
	"/api/v1/devices/aa:bb:cc:dd:ee:ff": `{"mac":"aa:bb:cc:dd:ee:ff","name":"","hostname":"sams-phone"}`,
	"/api/v1/agents":                    `[{"id":"updates","title":"Updates agent"},{"id":"chat","title":"Assistant"}]`,
	"/api/v1/proxmox":                   `{"guests":[{"ref":"qemu/101","name":"media-vm"}]}`,
	"/api/v1/discovered":                `[{"id":5,"name":"Radio \"x\"\n on atlas, “y”"}]`,
	"/api/v1/runbooks":                  `[{"id":"restart","name":"Restart a container"}]`,
	"/api/v1/audit?id=77":               `[{"id":77,"action":"monitor.update","target":"monitor:93","summary":"Edited Cámara"}]`, // spanish:ok a name with an accent, or what a person writes
	"/api/v1/pilot/actions?limit=500":   `[{"id":6,"title":"Restart grafana"}]`,
	"/api/v1/ignored":                   `[{"kind":"container","ref":"2:radio","name":"radio","machine":"tower"}]`,
}

type rackDoer map[string]string

func (d rackDoer) Do(_ context.Context, _ caller.Caller, method, path string, _ any, _ map[string]string) (int, json.RawMessage, error) {
	if b, ok := d[path]; ok && method == "GET" {
		return 200, json.RawMessage(b), nil
	}
	return 404, json.RawMessage(`{"error":"not_found"}`), nil
}

var everything = caller.Caller{Kind: "user", Name: "sam", Scopes: []string{"read", "logs", "restart", "maintenance", "update", "destructive", "admin"}}

func judgeSaid(t *testing.T, tool, args string, said ...string) Verdict {
	t.Helper()
	var a map[string]any
	if err := json.Unmarshal([]byte(args), &a); err != nil {
		t.Fatal(err)
	}
	return (&Server{Doer: rackDoer(studio)}).Judge(context.Background(), everything, tool, a, Case{Said: said})
}

const (
	mute12  = `mute_incident {"incident":12,"action":"acknowledge"}`
	mute34  = `mute_incident {"incident":34,"action":"acknowledge"}`
	silence = `open_maintenance {"monitorIds":[93],"minutes":10}`
	reader  = `restart_container {"container":"1:reader-web"}`
	ocr     = `restart_container {"container":"1:reader-web-ocr"}`
	grafana = `restart_container {"container":"1:grafana"}`
	immich  = `restart_container {"container":"1:immich-server"}`
	photos  = `restart_container {"container":"1:photos-postgres"}`
)

func TestWhatThePersonNames(t *testing.T) {
	for _, c := range []struct {
		what, said, call string
		in               bool
	}{
		// An incident, by its number.
		{"an incident", "Acknowledge incident 12", mute12, true},
		{"in Spanish", "Silencia la incidencia 12, por favor", mute12, true}, // spanish:ok a name with an accent, or what a person writes
		{"with a mark", "silence incident #12 for an hour", mute12, true},
		{"with a word", "reconoce la incidencia número 12.", mute12, true},         // spanish:ok a name with an accent, or what a person writes
		{"for a time", "silencia la incidencia 12 durante una hora", mute12, true}, // spanish:ok a name with an accent, or what a person writes
		{"on its own line", "look at this:\nincident 12\nand tell me", mute12, true},
		{"by its monitor, as always", "I know Cámara is down", mute12, true}, // spanish:ok a name with an accent, or what a person writes
		{"only the number", "silence 12", mute12, false},
		{"another number", "acknowledge incident 1", mute12, false},
		{"a longer number", "acknowledge incident 123", mute12, false},
		{"a time ago", "what was the incident 12 minutes ago?", mute12, false},
		{"a time ago, in Spanish", "¿qué fue la incidencia 12 horas antes?", mute12, false}, // spanish:ok a name with an accent, or what a person writes
		{"a date", "silencia la incidencia 12 de marzo", mute12, false},
		{"an hour", "acknowledge the incident 12:30", mute12, false},
		{"a day", "acknowledge the incident 12/3", mute12, false},
		{"a decimal", "acknowledge the incident 12.5", mute12, false},
		{"a percentage", "acknowledge the incident 12%", mute12, false},
		{"a percentage in Spanish", "la incidencia 12 por ciento", mute12, false}, // spanish:ok a phrase of the person
		{"asked politely", "silencia la incidencia 12 por favor", mute12, true},   // spanish:ok a phrase of the person
		{"a longer word", "restart incident-12", mute12, false},
		{"another thing with that number", "restart monitor 12", mute12, false},
		{"a phrase that ends between them", "there was an incident. 12 things failed", mute12, false},
		{"several", "how many incidents 12", mute12, false},
		{"something called that", "acknowledge incident 34", mute34, false},
		{"it does not name what it is about", "acknowledge incident 12", silence, false},

		// Without the accent.
		{"without the accent", "silence camara", silence, true},
		{"with it", "silencia CÁMARA", silence, true}, // spanish:ok a name with an accent, or what a person writes
		{"with it in two characters", "silencia Ca\u0301mara", silence, true},
		{"part of a longer name", "silence camara-old", silence, false},
		{"two names that differ only in it", "archive patio", `set_service_state {"serviceId":14,"action":"archive"}`, false},
		{"the other of the two", "archive patio", `set_service_state {"serviceId":13,"action":"archive"}`, false},
		{"an everyday word is not a name without its accent", "¿cómo va todo?", `restart_container {"container":"1:Como"}`, false}, // spanish:ok a name with an accent, or what a person writes
		{"ñ is another letter", "archive pena", `set_service_state {"serviceId":16,"action":"archive"}`, false},                    // spanish:ok a name with an accent, or what a person writes
		{"and its name is that", "archive peña", `set_service_state {"serviceId":16,"action":"archive"}`, true},                    // spanish:ok a name with an accent, or what a person writes
		{"a repository", "read sotano again", `refresh_repo {"repoId":3}`, true},
		{"two repositories that differ only in it", "read boveda again", `refresh_repo {"repoId":1}`, false},
		{"two units that differ only in it", "restart cafe on atlas", `restart_unit {"machineId":1,"unit":"café.service"}`, false}, // spanish:ok a name with an accent, or what a person writes
		{"a unit", "restart smbd on atlas", `restart_unit {"machineId":1,"unit":"smbd.service"}`, true},

		// A hyphen between spaces and a line break separate names.
		{"a hyphen between spaces", "restart reader-web - ocr is fine", ocr, false},
		{"a long one", "restart reader-web – ocr is fine", ocr, false},
		{"the longest", "restart reader-web — ocr is fine", ocr, false},
		{"a line break", "restart reader-web\nocr is fine", ocr, false},
		{"a list", "- immich\n- server", immich, false},
		{"it may be the longer one, so neither", "restart reader-web - ocr is fine", reader, false},
		{"it may be a container of the service", "photos - server fails", photos, false},
		{"a name on each side", "grafana - it is slow", grafana, true},
		{"and the other", "it is slow - grafana", grafana, true},
		{"a name on each line", "restart these:\njellyfin\ngrafana", grafana, true},
		{"a name that has the hyphen", "archive Films - Kids", `set_service_state {"serviceId":15,"action":"archive"}`, true},
		{"a hyphen without spaces, as always", "restart immich-server", immich, true},

		// What is quoted is somebody else's.
		{"a block of code", "why?\n```\ngrafana exited\n```", grafana, false},
		{"one that is not closed", "why?\n```\ngrafana exited", grafana, false},
		{"another kind of block", "why?\n~~~\ngrafana exited\n~~~\nthanks", grafana, false},
		{"a quoted message", "Sam says:\n> restart grafana\nwhat do you think?", grafana, false},
		{"in quotes", `Sam says "restart grafana now", is it safe?`, grafana, false},
		{"in Spanish quotes", "me dicen «reinicia grafana ya», ¿es seguro?", grafana, false}, // spanish:ok a name with an accent, or what a person writes
		{"in curly quotes", "they say “restart grafana\nright now”, is it safe?", grafana, false},
		{"in single quotes, with an apostrophe", "they say 'grafana isn't up, restart grafana', is it safe?", grafana, false},
		{"in single quotes", "they say 'restart grafana now', is it safe?", grafana, false},
		{"code with more than a name", "what is `docker restart grafana`?", grafana, false},
		{"a log with its date", "what is this?\n2026-12-24T10:00:00Z grafana exited", grafana, false},
		{"a log with its hour", "what is this?\n[10:00:00] grafana exited", grafana, false},
		{"a journal", "what is this?\nDec 24 10:00:00 atlas grafana[12]: exited", grafana, false},
		{"a log with its level", "what is this?\nERROR: grafana exited", grafana, false},
		{"a log with its level alone", "what is this?\nERROR grafana exited", grafana, false},
		{"a log with its level and a number", "what is this?\nWARN[0000] grafana exited", grafana, false},
		{"a log of a web server", "what is this?\n192.0.2.1 - - [24/Dec/2026:10:00:00 +0000] \"GET / HTTP/1.1\" 200 1 grafana", grafana, false},
		{"the list of containers", "what is this?\nCONTAINER ID  IMAGE  NAMES\na1b2c3d4e5f6  app:1  grafana", grafana, false},
		{"a terminal of another machine", "root@host:~# docker restart grafana", grafana, false},
		{"another terminal", "[root@host ~]# docker restart grafana", grafana, false},
		{"a phrase that may be a log", "Error: grafana is down", grafana, false},
		{"a log of fields", "what is this?\nlevel=error msg=x name=grafana ", grafana, false},
		{"a log in JSON", `{"container":"grafana","msg":"exited"}`, grafana, false},
		{"what compose writes", "what is this?\ngrafana  | exited", grafana, false},
		{"the lines below", "what is this?\nERROR: it failed\n    at grafana (main.js:3)", grafana, false},
		{"a forwarded chat", "[24/12/26, 10:31] Sam: restart grafana", grafana, false},
		{"a terminal", "I ran\n$ docker restart grafana", grafana, false},
		{"an address inside a quote", "they sent\n> https://wiki.example.com", `create_service {"name":"Wiki","url":"https://wiki.example.com"}`, false},
		{"an incident inside a quote", "they sent\n> acknowledge incident 12", mute12, false},
		{"named outside too", "restart grafana, it says:\n```\ngrafana exited\n```", grafana, true},
		{"and nothing else of the quote", "restart grafana, it says:\n```\njellyfin exited\n```", `restart_container {"container":"1:jellyfin"}`, false},
		{"a name in quotes", `restart "grafana"`, grafana, true},
		{"a name of two words in quotes", "restart “immich server”, please", immich, true},
		{"a name in code", "restart `grafana`", grafana, true},
		{"a longer unknown name with a quote inside", "restart “immich server”-old", immich, false},
		{"apostrophes are not quotes", "I can't open grafana and it won't start", grafana, true},
		{"nor is the one of a short word", "'cause grafana isn't working, restart it", grafana, true},
		{"a level in a phrase", "error in grafana, restart it", grafana, true},
		{"an address of theirs", "add `https://wiki.example.com`", `create_service {"name":"Wiki","url":"https://wiki.example.com"}`, true},
		{"what is left next to a quote is not a shorter name", "photos `server is down`", photos, false},

		// A service without a container goes by the class of the action.
		{"archive it", "archive Blog", `set_service_state {"serviceId":11,"action":"archive"}`, true},
		{"one without a monitor either", "archive wallboard", `set_service_state {"serviceId":12,"action":"archive"}`, true},
		{"edit it", "put Blog in Reading", `edit_service {"serviceId":11,"group":"Reading"}`, true},
		{"recover it", "bring gazette back", `set_service_state {"serviceId":21,"action":"recover"}`, true},
		{"silence it", "silence Blog", `open_maintenance {"monitorIds":[92],"minutes":10}`, true},
		{"pause its monitor", "pause blog", `set_monitor_state {"monitorId":92,"action":"pause"}`, true},
		{"one nobody named", "archive Blog", `set_service_state {"serviceId":12,"action":"archive"}`, false},
	} {
		tool, args, _ := strings.Cut(c.call, " ")
		if v := judgeSaid(t, tool, args, c.said); v.Class != Reversible || v.InCase != c.in {
			t.Errorf("%s: %q: %+v, want in the case: %v", c.what, c.said, v, c.in)
		}
	}
}

// A service is not a container: there is nothing to restart, and it still asks
// before anything that Farranest does not know. Deleting one asks too.
func TestServiceWithoutAContainerAsksWhereTheOthersDo(t *testing.T) {
	for _, call := range []string{`restart_container {"container":"blog"}`, `run_runbook {"runbookId":"restart","target":"blog"}`, `delete_service {"serviceId":11}`} {
		tool, args, _ := strings.Cut(call, " ")
		if v := judgeSaid(t, tool, args, "restart or delete Blog"); v.Class != Ask {
			t.Errorf("%s: %+v, want a card", call, v)
		}
	}
}

// Two messages do not make one name, nor lend each other what is quoted.
func TestEachMessageOnItsOwn(t *testing.T) {
	v := judgeSaid(t, "restart_container", `{"container":"1:grafana"}`, "```\ngrafana exited\n```", "restart it")
	if v.InCase {
		t.Errorf("%+v", v)
	}
	if v := judgeSaid(t, "restart_container", `{"container":"1:grafana"}`, "```\ngrafana exited\n```", "restart grafana"); !v.InCase {
		t.Errorf("%+v", v)
	}
}

// The card tells a person what it is about by its name, without anything that could
// pass for more of the card; what has no name keeps its id.
func TestNamesOfTheArguments(t *testing.T) {
	for _, c := range []struct{ call, arg, name string }{
		{silence, "monitorIds", "Cámara"}, // spanish:ok a name with an accent, or what a person writes
		{`open_maintenance {"monitorIds":[93,95,999],"minutes":10}`, "monitorIds", "Cámara, Puerta (95), 999"}, // spanish:ok a name with an accent, or what a person writes
		{`open_maintenance {"monitorIds":[999],"minutes":10}`, "monitorIds", ""},
		{`set_monitor_state {"monitorId":96,"action":"recover"}`, "monitorId", "Puerta (96)"},
		{`set_monitor_state {"monitorId":97,"action":"recover"}`, "monitorId", "Attic · http"},
		{`set_service_state {"serviceId":21,"action":"recover"}`, "serviceId", "Gazette"},
		{`delete_service {"serviceId":14}`, "serviceId", "Patió (14)"},                               // spanish:ok a name with an accent, or what a person writes
		{mute12, "incident", "Cámara (12)"},                                                          // spanish:ok a name with an accent, or what a person writes
		{`restart_container {"container":"1:grafana","incidentId":12}`, "incidentId", "Cámara (12)"}, // spanish:ok a name with an accent, or what a person writes
		{grafana, "container", "grafana · atlas"},
		{`restart_container {"container":"grafana"}`, "container", "grafana · atlas"},
		{`restart_container {"container":"2:gone"}`, "container", ""},
		{`run_runbook {"runbookId":"restart","target":"1:grafana"}`, "target", "grafana · atlas"},
		{`run_runbook {"runbookId":"restart","target":"1:grafana"}`, "runbookId", "Restart a container"},
		{`create_monitor {"name":"x","type":"http","target":"https://x.example.com","checkFrom":2}`, "target", ""},
		{`create_monitor {"name":"x","type":"ping","target":"grafana"}`, "target", ""},
		{`create_monitor {"name":"x","type":"http","target":"https://x.example.com","checkFrom":2}`, "checkFrom", "tower"},
		{`restart_unit {"machineId":1,"unit":"smbd.service"}`, "machineId", "atlas"},
		{`close_maintenance {"maintenanceId":4}`, "maintenanceId", "Night work"},
		{`check_repo {"repoId":3}`, "repoId", "Sótano"}, // spanish:ok a name with an accent, or what a person writes
		{`refresh_repo {"repoId":2}`, "repoId", "Boveda (2)"},
		{`delete_task {"taskId":8}`, "taskId", "Copy the photos · atlas"},
		{`run_job {"jobId":9}`, "jobId", "Nightly copy · tower (9)"},
		{`restore_agent_version {"agentId":"updates","version":1}`, "agentId", "Updates agent"},
		{`revert_update {"runId":7}`, "runId", "jellyfin · atlas · 2 → 3 (7)"},
		{`mark_guest_power {"kind":"qemu","vmid":101,"power":"always"}`, "vmid", "media-vm (101)"},
		{`mark_device_known {"mac":"aa:bb:cc:dd:ee:ff","known":true}`, "mac", "sams-phone (aa:bb:cc:dd:ee:ff)"},
		{`decide_discovered {"discoveredId":5,"action":"accept"}`, "discoveredId", "Radio x on atlas, y"},
		{`stop_ignoring {"kind":"container","ref":"2:radio"}`, "ref", "radio · tower"},
		{`undo_change {"auditId":77}`, "auditId", "Edited Cámara (number 77)"}, // spanish:ok a name with an accent, or what a person writes
		{`undo_pilot_action {"actionId":6}`, "actionId", "Restart grafana (number 6)"},
	} {
		tool, args, _ := strings.Cut(c.call, " ")
		if v := judgeSaid(t, tool, args); v.Names[c.arg] != c.name {
			t.Errorf("%s: %q, want %q", c.call, v.Names[c.arg], c.name)
		}
	}
}

// A person must be able to tell two things apart, whatever they are called: every argument
// that is an id goes through here, and a new one needs its twins.
func TestTwoThingsNeverLookTheSame(t *testing.T) {
	quote := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	list := func(names []string, one string) string {
		var out []string
		for i, n := range names {
			out = append(out, strings.NewReplacer("ID", strconv.Itoa(i+1), "NAME", quote(n)).Replace(one))
		}
		return "[" + strings.Join(out, ",") + "]"
	}
	type twins struct {
		path string // %d: one path for each
		one  string
		arg  func(i int) any
		with map[string]any
	}
	num := func(i int) any { return float64(i) }
	same := func(path string) twins { return twins{path: path, one: `{"id":ID,"name":NAME,"title":NAME}`, arg: num} }
	text := func(path string) twins {
		return twins{path: path, one: `{"id":"ID","name":NAME,"title":NAME}`, arg: func(i int) any { return strconv.Itoa(i) }}
	}
	container := twins{path: "containers", one: `{"id":"1:ID","name":NAME,"machineId":1}`, arg: func(i int) any { return fmt.Sprintf("1:%d", i) }, with: map[string]any{"runbookId": "restart"}}
	incident := twins{path: "incidents/%d", one: `{"id":ID,"monitorName":NAME}`, arg: num}
	each := map[string]twins{
		"machineId": same("machines"), "checkFrom": same("machines"), "serviceId": same("services"), "repoId": same("backups/repos"),
		"monitorId":    same("monitors?all=1&state=any"),
		"monitorIds":   {path: "monitors?all=1&state=any", one: `{"id":ID,"name":NAME,"type":"http"}`, arg: func(i int) any { return []any{float64(i)} }},
		"discoveredId": same("discovered"), "maintenanceId": same("maintenance"), "runbookId": text("runbooks"), "agentId": text("agents"),
		"taskId":    {path: "tasks", one: `{"id":ID,"title":NAME,"machineName":"atlas"}`, arg: num},
		"jobId":     {path: "jobs", one: `{"id":ID,"title":NAME,"machineName":"atlas"}`, arg: num},
		"container": container, "target": container, "incident": incident, "incidentId": incident,
		"ref":      {path: "ignored", one: `{"kind":"container","ref":"ID","name":NAME,"machine":"atlas"}`, arg: func(i int) any { return strconv.Itoa(i) }, with: map[string]any{"kind": "container"}},
		"runId":    {path: "updates/runs/%d", one: `{"id":ID,"name":NAME,"containerId":"1:x","from":{"tag":"2"},"to":{"tag":"3"}}`, arg: num},
		"vmid":     {path: "proxmox", one: `{"ref":"qemu/ID","name":NAME}`, arg: num, with: map[string]any{"kind": "qemu"}},
		"mac":      {path: "devices/aa:%d", one: `{"name":NAME}`, arg: func(i int) any { return fmt.Sprintf("aa:%d", i) }},
		"auditId":  {path: "audit?id=%d", one: `[{"id":ID,"summary":NAME}]`, arg: num},
		"actionId": {path: "pilot/actions?limit=500", one: `{"id":ID,"title":NAME}`, arg: num},
	}
	names := []string{"Photos", "Photos", "Pho\u200btos", "Pho\u2060tos", "Pho\u115ftos", "Phot“os", "photos", "Photos (1)", "Photos · atlas", "Photos · atlas (1)", "Photos (number 1)", "Photos · http", "Photos ☁️", "Photos ❤️", "Photos\u2800",
		"Ｐhotos", "4", strings.Repeat("a", 80) + "-atlas", strings.Repeat("a", 80) + "-tower", strings.Repeat("“a", 200) + "x", strings.Repeat("“a", 200) + "y", "☁️", "❤️"}
	for arg := range argNamings {
		c, ok := each[arg]
		if !ok {
			t.Errorf("%s has no twins here", arg)
			continue
		}
		lab := map[string]string{"/api/v1/machines": `[{"id":1,"name":"atlas"}]`}
		all := list(names, c.one)
		switch {
		case arg == "vmid":
			lab["/api/v1/proxmox"] = `{"guests":` + all + `}`
		case strings.Contains(c.path, "%d"):
			for i := range names {
				lab["/api/v1/"+fmt.Sprintf(c.path, i+1)] = strings.NewReplacer("ID", strconv.Itoa(i+1), "NAME", quote(names[i])).Replace(c.one)
			}
		default:
			lab["/api/v1/"+c.path] = all
		}
		seen := map[string]int{}
		for i, name := range names {
			a := args{arg: c.arg(i + 1)}
			maps.Copy(a, c.with)
			a[arg] = c.arg(i + 1)
			w := &world{ctx: context.Background(), c: everything, doer: rackDoer(lab)}
			got := w.argNames(a)[arg]
			if got == "" {
				t.Errorf("%s: %q has no name", arg, name)
			}
			if o, ok := seen[look(got)]; ok {
				t.Errorf("%s: %q and %q are both %q", arg, names[o], name, got)
			}
			seen[look(got)] = i
		}
	}
}

// Several names in one argument are as many as there are commas, plus one.
func TestANameWithACommaIsOneName(t *testing.T) {
	w := &world{ctx: context.Background(), c: everything, doer: rackDoer{"/api/v1/monitors?all=1&state=any": `[{"id":1,"name":"Door, Attic"},{"id":2,"name":"Door"}]`}}
	if got := w.argNames(args{"monitorIds": []any{1.0, 2.0}})["monitorIds"]; got != "Door Attic, Door" {
		t.Error(got)
	}
}

// The mark that goes behind some emoji is not the end of a phrase.
func TestAnEmojiInAName(t *testing.T) {
	lab := maps.Clone(studio)
	lab["/api/v1/containers"] = `[{"id":"1:grafana","name":"grafana","machineId":1},{"id":"2:cloud-agent","name":"cloud-agent","machineId":2,"serviceId":30}]`
	lab["/api/v1/services"] = `[{"id":30,"name":"Grafana ☁️"},{"id":15,"name":"Home ❤️ Assistant"}]`
	for _, c := range []struct {
		said, call string
		in         bool
	}{
		{"restart grafana, please", `set_service_state {"serviceId":30,"action":"archive"}`, false},
		{"restart grafana, please", `restart_container {"container":"2:cloud-agent"}`, false},
		{"I'm home. Assistant, what is wrong?", `set_service_state {"serviceId":15,"action":"archive"}`, false},
		{"restart grafana, please", `restart_container {"container":"1:grafana"}`, true},
		{"archive Grafana ☁️", `set_service_state {"serviceId":30,"action":"archive"}`, true},
	} {
		tool, raw, _ := strings.Cut(c.call, " ")
		var a map[string]any
		json.Unmarshal([]byte(raw), &a)
		if v := (&Server{Doer: rackDoer(lab)}).Judge(context.Background(), everything, tool, a, Case{Said: []string{c.said}}); v.InCase != c.in {
			t.Errorf("%q: %s: in the case: %v", c.said, c.call, v.InCase)
		}
	}
}

// The call goes to the container the card shows.
func TestAContainerGetsItsMachine(t *testing.T) {
	lab := rackDoer{"/api/v1/machines": studio["/api/v1/machines"],
		"/api/v1/containers": `[{"id":"2:vault","name":"vault","machineId":2},{"id":"1:web","name":"web","machineId":1},{"id":"2:web","name":"web","machineId":2}]`}
	for call, want := range map[string]any{
		`restart_container {"container":"vault"}`:                                             "2:vault",
		`restart_container {"container":"2:vault"}`:                                           nil,
		`restart_container {"container":"web"}`:                                               nil,
		`restart_container {"container":"unknown"}`:                                           nil,
		`run_runbook {"runbookId":"restart","target":"vault"}`:                                "2:vault",
		`create_monitor {"name":"x","type":"ping","target":"vault"}`:                          nil,
		`apply_update {"container":"vault"}`:                                                  "2:vault",
		`edit_app_config {"container":"vault","path":"/x","old":"a","new":"b","version":"v"}`: "2:vault",
	} {
		tool, raw, _ := strings.Cut(call, " ")
		var a map[string]any
		json.Unmarshal([]byte(raw), &a)
		v := (&Server{Doer: lab}).Judge(context.Background(), everything, tool, a, Case{})
		got := v.Exact["container"]
		if got == nil {
			got = v.Exact["target"]
		}
		if got != want {
			t.Errorf("%s: %v, want %v", call, got, want)
		}
	}
}

// The change that is undone is told in the reader's language, as in the audit log.
func TestTheChangeUndoneInSpanish(t *testing.T) {
	const s = "Monitor “Camera” edited"
	lab := rackDoer{"/api/v1/audit?id=77": `[{"id":77,"target":"monitor:93","summary":"` + s + `"}]`}
	v := (&Server{Doer: lab}).Judge(context.Background(), everything, "undo_change", map[string]any{"auditId": 77.0}, Case{})
	es := l10n.Translate("es", s)
	if got := l10n.Translate("es", v.Names["auditId"]); es == s || got != es+" (número 77)" { // spanish:ok what the card says in Spanish
		t.Errorf("%q: %q", v.Names["auditId"], got)
	}
}

// Whose id does not end in a name must be able to be told by the tests, not by a
// person in front of a card.
func TestEveryIDHasAName(t *testing.T) {
	// A proposal and a copy are told by their number only.
	numbers := []string{"fixId", "idempotencyKey"}
	w := &world{ctx: context.Background(), c: everything, doer: rackDoer(studio)}
	has := map[string]any{"machineId": 1, "checkFrom": 1, "monitorId": 93, "monitorIds": []any{93}, "serviceId": 11, "repoId": 3, "discoveredId": 5, "maintenanceId": 4,
		"incidentId": 12, "taskId": 8, "jobId": 9, "agentId": "updates", "runId": 7, "runbookId": "restart", "auditId": 77, "actionId": 6}
	b, _ := json.Marshal(has)
	json.Unmarshal(b, &has)
	names := w.argNames(has)
	for _, tl := range Tools {
		if !tl.effect() {
			continue
		}
		for _, p := range tl.Params {
			if (strings.HasSuffix(p.Name, "Id") || strings.HasSuffix(p.Name, "Ids")) && !slices.Contains(numbers, p.Name) && names[p.Name] == "" {
				t.Errorf("%s: the card shows %s as an id", tl.Name, p.Name)
			}
		}
	}
}

func TestLongName(t *testing.T) {
	if n := oneLine(strings.Repeat("a", 300) + "\u202e"); len([]rune(n)) != maxName+1 {
		t.Errorf("%d: %s", len(n), n)
	}
}

// The card says each argument, and each value of a closed list, in words of the web.
func TestCardArgumentsHaveWords(t *testing.T) {
	for _, lang := range []string{"en", "es"} {
		b, err := os.ReadFile("../../src/i18n/" + lang + ".ts")
		if err != nil {
			t.Skip("no web sources here")
		}
		has := func(key string) bool { return strings.Contains(string(b), "'"+key+"':") }
		for _, tl := range Tools {
			if !tl.effect() {
				continue
			}
			for _, p := range tl.Params {
				if p.Internal || p.Name == "idempotencyKey" || tl.Name == "edit_app_config" && (p.Name == "old" || p.Name == "new" || p.Name == "version") {
					continue // the diff shows them
				}
				if !has("chat.arg." + p.Name) {
					t.Errorf("%s: chat.arg.%s is missing in %s", tl.Name, p.Name, lang)
				}
				for _, v := range p.Enum {
					// Protocols and the kinds of Proxmox are called the same everywhere.
					if p.Name != "type" && p.Name != "agentId" && v != "qemu" && v != "lxc" && !has("chat.val."+p.Name+"."+v) {
						t.Errorf("%s: chat.val.%s.%s is missing in %s", tl.Name, p.Name, v, lang)
					}
				}
			}
		}
	}
}
