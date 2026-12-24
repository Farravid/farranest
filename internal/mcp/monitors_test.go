package mcp

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/caller"
)

// attic is a homelab with things put away: archived, ignored and undoable.
type attic map[string]string

func (d attic) Do(_ context.Context, _ caller.Caller, method, path string, _ any, _ map[string]string) (int, json.RawMessage, error) {
	if b, ok := d[strings.TrimPrefix(path, "/api/v1/")]; ok && method == "GET" {
		return 200, json.RawMessage(b), nil
	}
	return 404, json.RawMessage(`{"error":"not_found"}`), nil
}

var putAway = attic{
	"containers": `[]`, "machines": `[{"id":1,"name":"atlas"},{"id":2,"name":"tower"}]`,
	"services":                        `[{"id":1,"name":"Films","url":"https://films.example.com"}]`,
	"services?state=archived":         `[{"id":2,"name":"Recipes","url":"https://recipes.example.com"},{"id":3,"name":"Films"}]`,
	"services?archived=1":             `[{"id":1,"name":"Films"},{"id":2,"name":"Recipes"},{"id":3,"name":"Films"}]`,
	"monitors?all=1":                  `[{"id":10,"name":"Films web"},{"id":11,"name":"Router","target":"192.0.2.1"}]`,
	"monitors?all=1&state=archived":   `[{"id":20,"name":"Library"},{"id":21,"name":"Recipes web","serviceId":2},{"id":22,"name":"Router"},{"id":23,"name":"Attic"},{"id":24,"name":"attic"}]`,
	"monitors/20":                     `{"id":20,"name":"Library"}`,
	"monitors/11":                     `{"id":11,"name":"Router","target":"192.0.2.1"}`,
	"discovered":                      `[{"id":5,"name":"Wiki"},{"id":6,"name":"Notes"},{"id":7,"name":"notes"}]`,
	"ignored":                         `[{"kind":"container","ref":"1:grafana","name":"grafana","machine":"atlas"},{"kind":"container","ref":"1:nginx","name":"nginx","machine":"atlas"},{"kind":"container","ref":"2:nginx","name":"nginx","machine":"tower"}]`,
	"audit?id=1":                      `[{"id":1,"action":"monitor.archive","target":"monitor:20"}]`,
	"audit?id=2":                      `[{"id":2,"action":"monitor.create","target":"monitor:20"}]`,
	"audit?id=3":                      `[{"id":3,"action":"monitor.update","target":"monitor:11"}]`,
	"audit?id=4":                      `[{"id":4,"action":"settings.general","target":"settings:general"}]`,
	"audit?id=6":                      `[{"id":6,"action":"audit.undo","target":"skill:boiler"}]`,
	"audit?id=7":                      `[{"id":7,"action":"skill.save","target":"skill:boiler"}]`,
	"audit?limit=1&target=monitor:20": `[{"id":1}]`,
	"audit?limit=1&target=monitor:11": `[{"id":9}]`,
}

var person = caller.Caller{Kind: "user", Name: "sam", Scopes: []string{"read", "logs", "restart", "update", "destructive", "admin"}}

func TestJudgeWhatWasPutAway(t *testing.T) {
	d := maps.Clone(putAway)
	for k, v := range putAway { // url.QueryEscape writes the colon
		d[strings.ReplaceAll(k, "target=monitor:", "target=monitor%3A")] = v
	}
	s := &Server{Doer: d}
	for _, c := range []struct {
		what, said, tool, args string
		class                  Class
		in                     bool
	}{
		{"an archived monitor, named", "the Library monitor is lost", "set_monitor_state", `{"monitorId":20,"action":"recover"}`, Reversible, true},
		{"another one", "the Library monitor is lost", "set_monitor_state", `{"monitorId":23,"action":"recover"}`, Reversible, false},
		{"archived with its service", "bring Recipes back", "set_monitor_state", `{"monitorId":21,"action":"recover"}`, Reversible, true},
		{"the archived service", "bring Recipes back", "set_service_state", `{"serviceId":2,"action":"recover"}`, Reversible, true},
		{"the service in use, with one archived", "archive Films", "set_service_state", `{"serviceId":1,"action":"archive"}`, Reversible, true},
		{"the archived one, with one in use", "archive Films", "set_service_state", `{"serviceId":3,"action":"recover"}`, Reversible, false},
		{"the monitor in use, with one archived", "pause Router", "set_monitor_state", `{"monitorId":11,"action":"pause"}`, Reversible, true},
		{"the archived one, with one in use", "pause Router", "set_monitor_state", `{"monitorId":22,"action":"recover"}`, Reversible, false},
		{"two archived with the name", "recover Attic", "set_monitor_state", `{"monitorId":23,"action":"recover"}`, Reversible, false},

		{"an address the person wrote", "watch https://wiki.example.com, please", "create_monitor", `{"name":"Wiki","type":"http","target":"https://wiki.example.com/"}`, Reversible, true},
		{"a longer one", "watch https://wiki.example.com, please", "create_monitor", `{"name":"Wiki","type":"http","target":"https://wiki.example.com/?k=secret"}`, Reversible, false},
		{"a host inside another", "watch wiki.example.com.example.net", "create_monitor", `{"name":"Wiki","type":"ping","target":"wiki.example.com"}`, Reversible, false},
		{"without an address", "create a push monitor", "create_monitor", `{"name":"Nightly","type":"push"}`, Reversible, false},
		{"a new address nobody wrote", "Router is wrong", "edit_monitor", `{"monitorId":11,"target":"192.0.2.9"}`, Reversible, false},
		{"a new address they wrote", "Router is now 192.0.2.9", "edit_monitor", `{"monitorId":11,"target":"192.0.2.9"}`, Reversible, true},
		{"the address it had", "Router fails too soon", "edit_monitor", `{"monitorId":11,"target":"192.0.2.1","retries":5}`, Reversible, true},
		{"a card's address nobody wrote", "Films is wrong", "edit_service", `{"serviceId":1,"url":"https://example.net"}`, Reversible, false},
		{"the address the card had", "rename Films", "edit_service", `{"serviceId":1,"url":"https://films.example.com","name":"Movies"}`, Reversible, true},
		{"another's monitor for a card", "Films has no status", "edit_service", `{"serviceId":1,"monitorId":11}`, Reversible, false},
		{"the monitor they said", "give Films the Router monitor", "edit_service", `{"serviceId":1,"monitorId":11}`, Reversible, true},
		{"a card without one", "take the status off Films", "edit_service", `{"serviceId":1,"monitorId":0}`, Reversible, true},
		{"another's monitor for a new card", "add films.example.net", "create_service", `{"name":"Films","url":"https://films.example.net","monitorId":11}`, Reversible, false},
		{"a card's new address", "add films.example.net", "create_service", `{"name":"Films","url":"https://films.example.net"}`, Reversible, true},

		{"discovered, named", "add the wiki", "decide_discovered", `{"discoveredId":5,"action":"accept"}`, Reversible, true},
		{"discovered, two with the name", "add notes", "decide_discovered", `{"discoveredId":6,"action":"accept"}`, Reversible, false},
		{"ignored, named", "grafana has no monitor", "stop_ignoring", `{"kind":"container","ref":"1:grafana"}`, Reversible, true},
		{"ignored on two machines", "nginx has no monitor", "stop_ignoring", `{"kind":"container","ref":"1:nginx"}`, Reversible, false},
		{"ignored on the machine said", "nginx on atlas has no monitor", "stop_ignoring", `{"kind":"container","ref":"1:nginx"}`, Reversible, true},
		{"not ignored", "grafana has no monitor", "stop_ignoring", `{"kind":"container","ref":"2:grafana"}`, Reversible, false},

		{"undo, of what was named", "Library was archived by mistake", "undo_change", `{"auditId":1}`, Reversible, true},
		{"undo, of something else", "undo that", "undo_change", `{"auditId":1}`, Reversible, false},
		{"undoing this deletes", "undo Library", "undo_change", `{"auditId":2}`, Ask, false},
		{"it changed later too", "undo Router", "undo_change", `{"auditId":3}`, Ask, false},
		{"settings", "undo the settings", "undo_change", `{"auditId":4}`, Ask, false},
		{"no such entry", "undo it", "undo_change", `{"auditId":5}`, Ask, false},
	} {
		var a map[string]any
		if err := json.Unmarshal([]byte(c.args), &a); err != nil {
			t.Fatal(err)
		}
		if v := s.Judge(context.Background(), person, c.tool, a, Case{Said: []string{c.said}}); v.Class != c.class || v.InCase != c.in || len(v.Targets) == 0 {
			t.Errorf("%s: %+v, want %s, in the case: %v", c.what, v, c.class, c.in)
		}
	}
}

func TestOnlyAPersonUndoes(t *testing.T) {
	s := &Server{Doer: attic{}}
	key, agent := person, caller.Agent("watchdog", person.Scopes...)
	key.Kind = "apikey"
	for _, c := range []caller.Caller{key, agent, caller.System(person.Scopes...)} {
		if _, err := s.Invoke(context.Background(), c, "undo_change", map[string]any{"auditId": float64(1)}); err == nil {
			t.Errorf("%s has undo_change", c.Kind)
		}
		for _, d := range s.Defs(c) {
			if d.Name == "undo_change" {
				t.Errorf("%s sees undo_change", c.Kind)
			}
		}
	}
	if !visible(find("undo_change"), person) {
		t.Error("a person should have undo_change")
	}
	reader := caller.Caller{Kind: "user", Scopes: []string{"read"}}
	if visible(find("undo_change"), reader) {
		t.Error("undoing takes the admin permission, in the chat too")
	}
}

// Every character of the catalog is paid in every conversation.
func TestCatalogLeavesOutWhatNobodyUses(t *testing.T) {
	for _, d := range (&Server{}).Defs(person) {
		props := d.Schema["properties"].(map[string]any)
		if _, ok := props["idempotencyKey"]; ok {
			t.Errorf("%s: Farranest makes the idempotencyKey", d.Name)
		}
		in, ok := props["incidentId"].(map[string]any)
		switch d.Name {
		case "create_monitor", "edit_monitor", "set_monitor_state", "create_service", "edit_service", "set_service_state", "decide_discovered", "scan_services", "stop_ignoring", "undo_change":
			if ok {
				t.Errorf("%s takes an incidentId and fixes no incident", d.Name)
			}
		case "restart_container", "run_runbook":
			if !ok || in["description"] != "Incident this fixes." {
				t.Errorf("%s: incidentId %v", d.Name, in)
			}
		}
	}
	if _, ok := find("restart_container").schema()["properties"].(map[string]any)["idempotencyKey"]; !ok {
		t.Error("MCP clients retry with an idempotencyKey")
	}
}

// Undoing a skill's change would write one, and what a skill says is followed.
func TestNoToolUndoesASkill(t *testing.T) {
	s := &Server{Doer: putAway}
	for _, id := range []float64{6, 7} {
		a := map[string]any{"auditId": id}
		if v := s.Judge(context.Background(), person, "undo_change", a, Case{Said: []string{"undo boiler"}}); v.Refused == "" {
			t.Errorf("%v: %+v", id, v)
		}
		// attic answers 404 to any change: another status is that it was not tried.
		if res, err := s.Invoke(context.Background(), person, "undo_change", a); err != nil || !res.IsError || res.Status != 403 {
			t.Errorf("%v: %+v %v", id, res, err)
		}
	}
	if v := s.Judge(context.Background(), person, "undo_change", map[string]any{"auditId": float64(1)}, Case{}); v.Refused != "" {
		t.Errorf("a monitor: %+v", v)
	}
}
