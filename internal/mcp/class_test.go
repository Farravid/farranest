package mcp

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/farravid/farranest/internal/caller"
)

// A new tool must say its class, and only one that reads can be Look.
func TestEveryToolDeclaresItsClass(t *testing.T) {
	want := map[string]Class{
		"open_maintenance": Reversible, "close_maintenance": Reversible, "start_container": Reversible, "restart_container": Reversible,
		"restart_unit": Reversible, "refresh_repo": Reversible, "revert_update": Reversible,
		"propose_update_fix": Reversible, "check_updates": Reversible,

		"stop_container": Ask, "run_job": Ask, "create_task": Ask, "update_task": Ask, "set_task_script": Ask, "set_backup_plan": Ask,
		"run_task": Ask, "delete_task": Ask, "propose_agent_change": Ask, "check_repo": Ask, "restore_from_repo": Ask, "apply_update": Ask,
		"open_fix_pr": Ask, "delete_service": Ask, "delete_monitor": Ask, "docker_prune": Ask, "run_runbook": Ask, "mark_device_known": Ask,
	}
	for i := range Tools {
		tl := &Tools[i]
		if (tl.Class == "") == (tl.ClassOf == nil) {
			t.Errorf("%s: declare Class or ClassOf, and only one", tl.Name)
			continue
		}
		class := tl.class(nil)
		if class == Look {
			// It writes nothing: it checks now.
			if m := tl.Build(args{}).Method; m != "GET" && tl.Name != "check_monitor" {
				t.Errorf("%s only looks, but it calls %s", tl.Name, m)
			}
			continue
		}
		if class != want[tl.Name] {
			t.Errorf("%s: class %q, want %q", tl.Name, class, want[tl.Name])
		}
		if class == Reversible && tl.Destructive {
			t.Errorf("%s destroys and does not ask", tl.Name)
		}
		// check_updates acts on everything.
		if class == Reversible && tl.On == nil && tl.Name != "check_updates" {
			t.Errorf("%s does not say what it acts on", tl.Name)
		}
	}
	if c := (&tool{}).class(args{}); c != Ask {
		t.Errorf("a tool that declares nothing is %q", c)
	}
}

func TestRunbookClassDependsOnTheRunbook(t *testing.T) {
	tl := find("run_runbook")
	if c := tl.class(args{"runbookId": "restart"}); c != Reversible {
		t.Errorf("restart: %q", c)
	}
	if c := tl.class(args{"runbookId": "clean-everything"}); c != Ask {
		t.Errorf("another runbook: %q", c)
	}
}

// lab: jellyfin and its service on atlas, nginx on two machines, immich that
// needs its database and a guess that grafana does too. photos is a service of
// two containers whose main monitor is that of one of them; Notes and "Shop" are
// on both machines; web has a generic name; farranest is on tunnel's network.
var lab = map[string]string{
	"/api/v1/containers": `[{"id":"1:jellyfin","name":"jellyfin","machineId":1,"serviceId":1,"monitorId":11},
		{"id":"1:nginx","name":"nginx","machineId":1,"monitorId":12},{"id":"2:nginx","name":"nginx","machineId":2,"monitorId":13},
		{"id":"1:immich-server","name":"immich-server","machineId":1,"serviceId":2},{"id":"1:immich-postgres","name":"immich-postgres","machineId":1},
		{"id":"1:grafana","name":"grafana","machineId":1},{"id":"1:db","name":"db","machineId":1},
		{"id":"1:photos-postgres","name":"photos-postgres","machineId":1,"serviceId":3,"monitorId":42},{"id":"1:photos-server","name":"photos-server","machineId":1,"serviceId":3,"monitorId":41},
		{"id":"1:notes-app","name":"notes-app","machineId":1,"serviceId":4,"monitorId":51},{"id":"2:notes-web","name":"notes-web","machineId":2,"serviceId":5,"monitorId":52},
		{"id":"1:web","name":"web","machineId":1},{"id":"1:web-server-1","name":"web-server-1","machineId":1},{"id":"1:tunnel","name":"tunnel","machineId":1},
		{"id":"1:farranest","name":"farranest","machineId":1,"networkMode":"container:tunnel","self":true}]`,
	"/api/v1/services": `[{"id":1,"name":"Films","monitorId":20},{"id":2,"name":"Immich","monitorId":21},
		{"id":3,"name":"Photos","monitorId":41},{"id":4,"name":"Notes","monitorId":51},{"id":5,"name":"Notes","monitorId":52}]`,
	"/api/v1/monitors?all=1": `[{"id":11,"name":"jellyfin"},{"id":12,"name":"nginx"},{"id":13,"name":"nginx"},{"id":20,"name":"Films web","serviceId":1},{"id":21,"name":"Immich web","serviceId":2},{"id":30,"name":"Router"},
		{"id":41,"name":"photos-server","serviceId":3},{"id":42,"name":"photos-postgres","serviceId":3},{"id":51,"name":"notes-app","serviceId":4},{"id":52,"name":"notes-web","serviceId":5},
		{"id":61,"name":"Shop","place":{"machineId":1}},{"id":62,"name":"Shop","place":{"machineId":2}},{"id":63,"name":"Gate"},{"id":64,"name":"gate"}]`,
	"/api/v1/machines":                            `[{"id":1,"name":"atlas"},{"id":2,"name":"tower"}]`,
	"/api/v1/machines/1/units":                    `[{"name":"smbd.service"},{"name":"cron.service"},{"name":"docker.service"},{"name":"farranest-agent.service"}]`,
	"/api/v1/machines/2/units":                    `[{"name":"cron.service"},{"name":"docker.service"}]`,
	"/api/v1/maintenance":                         `[{"id":1,"monitorIds":[11]},{"id":2,"monitorIds":[]},{"id":3,"monitorIds":[11,30]}]`,
	"/api/v1/updates/runs/6":                      `{"id":6,"containerId":"1:jellyfin"}`,
	"/api/v1/updates/runs/7":                      `{"id":7,"containerId":"1:jellyfin"}`,
	"/api/v1/updates/runs/9":                      `{"id":9,"containerId":"1:grafana","revertOf":8}`,
	"/api/v1/updates/runs/10":                     `{"id":10,"containerId":"1:immich-server"}`,
	"/api/v1/updates/1:jellyfin":                  `{"currentTag":"3","history":[{"id":7,"to":{"tag":"3"}},{"id":6,"to":{"tag":"2"}}]}`,
	"/api/v1/updates/1:grafana":                   `{"currentTag":"1","history":[{"id":9,"to":{"tag":"1"},"revertOf":8},{"id":8,"to":{"tag":"2"}}]}`,
	"/api/v1/updates/1:immich-server":             `{"currentTag":"5","history":[{"id":10,"to":{"tag":"4"}}]}`,
	"/api/v1/backups/repos":                       `[{"id":1,"name":"cloud"},{"id":2,"name":"local"}]`,
	"/api/v1/devices/aa:bb:cc:dd:ee:ff":           `{"mac":"aa:bb:cc:dd:ee:ff","ip":"192.0.2.7","name":"","hostname":"sams-phone"}`,
	"/api/v1/homelab/nodes/ctr:1:immich-server":   `{"edges":[{"from":"ctr:1:immich-server","to":"ctr:1:immich-postgres","kind":"depends_on"}]}`,
	"/api/v1/homelab/nodes/ctr:1:grafana":         `{"edges":[{"from":"ctr:1:grafana","to":"ctr:1:immich-postgres","kind":"depends_on","inferred":true}]}`,
	"/api/v1/homelab/nodes/ctr:1:immich-postgres": `{"edges":[{"from":"ctr:1:immich-server","to":"ctr:1:immich-postgres","kind":"depends_on"}]}`,
}

type labDoer struct{ t *testing.T }

func (d labDoer) Do(_ context.Context, _ caller.Caller, method, path string, _ any, _ map[string]string) (int, json.RawMessage, error) {
	if method != "GET" {
		d.t.Errorf("judging a call did %s %s", method, path)
	}
	if b, ok := lab[path]; ok {
		return 200, json.RawMessage(b), nil
	}
	return 404, json.RawMessage(`{"error":"not_found"}`), nil
}

func TestJudgeCase(t *testing.T) {
	admin := caller.Caller{Kind: "user", Name: "sam", Scopes: []string{"read", "logs", "restart", "update", "destructive", "admin"}}
	s := &Server{Doer: labDoer{t}}
	for _, c := range []struct {
		what, said, page, tool, args string
		in                           bool
	}{
		{"named", "Restart jellyfin, please", "", "restart_container", `{"container":"1:jellyfin"}`, true},
		{"named without its machine in the call", "restart JELLYFIN.", "", "restart_container", `{"container":"jellyfin"}`, true},
		{"named with spaces", "is immich server ok?", "", "restart_container", `{"container":"1:immich-server"}`, true},
		{"named by its service", "Films is slow", "", "restart_container", `{"container":"1:jellyfin"}`, true},
		{"named, with the runbook", "restart jellyfin", "", "run_runbook", `{"runbookId":"restart","target":"jellyfin"}`, true},
		{"another one", "why does jellyfin fail?", "", "restart_container", `{"container":"1:grafana"}`, false},
		{"another one, with the runbook", "why does jellyfin fail?", "", "run_runbook", `{"runbookId":"restart","target":"1:grafana"}`, false},
		{"part of a longer name", "look at immich-server-old and grafana.example.com", "", "restart_container", `{"container":"1:grafana"}`, false},
		{"a name too short to mean it", "the db is slow", "", "restart_container", `{"container":"1:db"}`, false},
		{"nobody named anything", "is everything all right?", "", "restart_container", `{"container":"1:jellyfin"}`, false},
		{"it does not exist", "restart ghost", "", "restart_container", `{"container":"1:ghost"}`, false},

		{"on two machines", "restart nginx", "", "restart_container", `{"container":"1:nginx"}`, false},
		{"on two machines, bare", "restart nginx on atlas", "", "restart_container", `{"container":"nginx"}`, false},
		{"the machine said", "restart nginx on atlas", "", "restart_container", `{"container":"1:nginx"}`, true},
		{"the other machine", "restart nginx on atlas", "", "restart_container", `{"container":"2:nginx"}`, false},
		{"silence the wrong one of two", "nginx on atlas is noisy", "", "open_maintenance", `{"monitorIds":[13],"minutes":10}`, false},

		{"open page", "restart it", "/containers/1%3Agrafana?tab=logs", "restart_container", `{"container":"1:grafana"}`, true},
		{"open page of its update", "restart it", "/containers/1:grafana/update", "restart_container", `{"container":"1:grafana"}`, true},
		{"open update run", "go back", "/containers/runs/7", "revert_update", `{"runId":7}`, true},
		{"open incident", "fix it", "/monitors/11", "restart_container", `{"container":"1:jellyfin"}`, true},
		{"another page", "restart it", "/containers/1:grafana", "restart_container", `{"container":"1:jellyfin"}`, false},

		{"needs the one named", "immich-postgres was down", "", "restart_container", `{"container":"1:immich-server"}`, true},
		{"only a guess says so", "immich-postgres was down", "", "restart_container", `{"container":"1:grafana"}`, false},
		{"the other way round", "immich-server fails", "", "restart_container", `{"container":"1:immich-postgres"}`, false},

		{"silence what was named", "I'm going to touch jellyfin", "", "open_maintenance", `{"monitorIds":[11,20],"minutes":10}`, true},
		{"and something else with it", "I'm going to touch jellyfin", "", "open_maintenance", `{"monitorIds":[11,30],"minutes":10}`, false},
		{"its window", "jellyfin is ready", "", "close_maintenance", `{"maintenanceId":1}`, true},
		{"a window of everything", "jellyfin is ready", "", "close_maintenance", `{"maintenanceId":2}`, false},
		{"a wider window", "jellyfin is ready", "", "close_maintenance", `{"maintenanceId":3}`, false},

		{"its update", "jellyfin broke with the update", "", "revert_update", `{"runId":7}`, true},
		{"another update", "grafana broke with the update", "", "revert_update", `{"runId":7}`, false},

		{"its unit", "restart smbd", "", "restart_unit", `{"machineId":1,"unit":"smbd.service"}`, true},
		{"a unit on two machines", "restart cron", "", "restart_unit", `{"machineId":1,"unit":"cron.service"}`, false},
		{"a unit and its machine", "restart cron on atlas", "", "restart_unit", `{"machineId":1,"unit":"cron.service"}`, true},

		{"its repository", "read the cloud repo again", "", "refresh_repo", `{"repoId":1}`, true},
		{"another repository", "read the cloud repo again", "", "refresh_repo", `{"repoId":2}`, false},

		{"a container of the service is not its siblings", "photos-server fails", "", "restart_container", `{"container":"1:photos-postgres"}`, false},
		{"nor written with spaces", "photos server fails", "", "restart_container", `{"container":"1:photos-postgres"}`, false},
		{"nor the other way round", "photos-postgres fails", "", "restart_container", `{"container":"1:photos-server"}`, false},
		{"nor their alerts", "photos-postgres fails", "", "open_maintenance", `{"monitorIds":[41],"minutes":10}`, false},
		{"nor from the open incident", "fix it", "/monitors/41", "restart_container", `{"container":"1:photos-postgres"}`, false},
		{"the open incident's own container", "fix it", "/monitors/41", "restart_container", `{"container":"1:photos-server"}`, true},
		{"the service is all of them", "Photos fails", "", "restart_container", `{"container":"1:photos-postgres"}`, true},

		{"a service on two machines", "Notes is down", "", "restart_container", `{"container":"1:notes-app"}`, false},
		{"a service and its machine", "Notes is down on atlas", "", "restart_container", `{"container":"1:notes-app"}`, true},
		{"a service on the other machine", "Notes is down on atlas", "", "restart_container", `{"container":"2:notes-web"}`, false},
		{"silence a service on two machines", "Notes is noisy", "", "open_maintenance", `{"monitorIds":[51],"minutes":10}`, false},
		{"a monitor on two machines", "Shop is noisy", "", "open_maintenance", `{"monitorIds":[61],"minutes":10}`, false},
		{"a monitor and its machine", "Shop is noisy on tower", "", "open_maintenance", `{"monitorIds":[62],"minutes":10}`, true},
		{"two monitors, nobody knows where", "Gate is noisy on atlas", "", "open_maintenance", `{"monitorIds":[63],"minutes":10}`, false},

		{"a generic name", "the web is slow", "", "restart_container", `{"container":"1:web"}`, false},
		{"all of it generic", "the web server 1 is slow", "", "restart_container", `{"container":"1:web-server-1"}`, false},
		{"a generic name, open", "it is slow", "/containers/1:web", "restart_container", `{"container":"1:web"}`, true},

		{"everything", "check for updates", "", "check_updates", `{}`, false},
	} {
		var a map[string]any
		if err := json.Unmarshal([]byte(c.args), &a); err != nil {
			t.Fatal(err)
		}
		v := s.Judge(context.Background(), admin, c.tool, a, Case{Said: []string{c.said}, Page: c.page})
		if v.Class != Reversible || v.InCase != c.in {
			t.Errorf("%s: %+v, want in the case: %v", c.what, v, c.in)
		}
	}
}

// These ask although the tool is reversible, whatever the person named.
func TestJudgeAsks(t *testing.T) {
	admin := caller.Caller{Kind: "user", Name: "sam", Scopes: []string{"read", "logs", "restart", "update", "destructive", "admin"}}
	s := &Server{Doer: labDoer{t}}
	said := Case{Said: []string{"jellyfin grafana immich-server tunnel farranest atlas docker.service farranest-agent"}, Page: "/containers/1:farranest"}
	for _, c := range []struct{ what, tool, args string }{
		{"an earlier update goes down several versions", "revert_update", `{"runId":6}`},
		{"going back from a going back goes up", "revert_update", `{"runId":9}`},
		{"the version changed since", "revert_update", `{"runId":10}`},
		{"an unknown update", "revert_update", `{"runId":8}`},
		{"a device", "mark_device_known", `{"mac":"aa:bb:cc:dd:ee:ff","known":true}`},
		{"Farranest", "restart_container", `{"container":"1:farranest"}`},
		{"Farranest, bare", "restart_container", `{"container":"Farranest"}`},
		{"Farranest, by runbook", "run_runbook", `{"runbookId":"restart","target":"farranest"}`},
		{"the network Farranest uses", "restart_container", `{"container":"1:tunnel"}`},
		{"its agent", "restart_unit", `{"machineId":1,"unit":"farranest-agent.service"}`},
		{"the Docker it runs in", "restart_unit", `{"machineId":1,"unit":"docker.service"}`},
	} {
		var a map[string]any
		if err := json.Unmarshal([]byte(c.args), &a); err != nil {
			t.Fatal(err)
		}
		if v := s.Judge(context.Background(), admin, c.tool, a, said); v.Class != Ask || v.InCase || len(v.Targets) == 0 {
			t.Errorf("%s: %+v, want a card", c.what, v)
		}
	}
	// Another machine's Docker does not stop Farranest.
	if v := s.Judge(context.Background(), admin, "restart_unit", map[string]any{"machineId": float64(2), "unit": "docker.service"}, said); v.Class != Reversible || v.InCase {
		t.Errorf("another Docker: %+v", v)
	}
}

// The same container is one target, whoever names it.
func TestJudgeTargets(t *testing.T) {
	c := caller.Caller{Kind: "user", Scopes: []string{"read", "restart", "update"}}
	s := &Server{Doer: labDoer{t}}
	for tool, a := range map[string]map[string]any{
		"restart_container": {"container": "jellyfin"},
		"stop_container":    {"container": "1:jellyfin"},
		"run_runbook":       {"runbookId": "restart", "target": "Jellyfin"},
		"revert_update":     {"runId": float64(7)},
	} {
		if v := s.Judge(context.Background(), c, tool, a, Case{}); len(v.Targets) != 1 || v.Targets[0] != "container:1:jellyfin" {
			t.Errorf("%s: targets %v", tool, v.Targets)
		}
	}
	// Someone who can't use the tool gets no verdict to act on.
	reader := caller.Caller{Kind: "user", Scopes: []string{"read"}}
	if v := s.Judge(context.Background(), reader, "restart_container", map[string]any{"container": "jellyfin"}, Case{Said: []string{"jellyfin"}}); v.Class != Ask || v.InCase {
		t.Errorf("without the permission: %+v", v)
	}
}
