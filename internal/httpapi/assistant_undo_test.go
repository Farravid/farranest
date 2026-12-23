package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/mcp"
)

func (a assistant) lastChange(target any) map[string]any {
	a.c.t.Helper()
	l := a.list("list_audit", map[string]any{"target": target, "limit": 1})
	if len(l) != 1 {
		a.c.t.Fatalf("no entry of %v", target)
	}
	return l[0]
}

func (a assistant) undo(target any) {
	a.c.t.Helper()
	a.do("undo_change", map[string]any{"auditId": a.lastChange(target)["id"]})
}

func (a assistant) exists(monitor any) bool {
	return !a.raw("get_monitor", map[string]any{"monitorId": monitor}).IsError
}

func TestUndoingACardKeepsTheMonitorItWasGiven(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	given := a.do("create_monitor", map[string]any{"name": "Backups", "type": "http", "target": "https://backups.example.com"})["id"]
	s := a.do("create_service", map[string]any{"name": "Backups", "url": "https://backups.example.com", "monitorId": given})
	a.undo(fmt.Sprintf("service:%v", s["id"]))
	if len(a.list("list_services", nil)) != 0 || !a.exists(given) {
		t.Fatal("undoing the card should remove it and leave the monitor that was already there")
	}
	s = a.do("create_service", map[string]any{"name": "Recipes", "url": "https://recipes.example.com", "createMonitor": true})
	a.undo(fmt.Sprintf("service:%v", s["id"]))
	if a.exists(s["monitorId"]) {
		t.Fatal("the monitor created with the card should go with it")
	}
}

func TestUndoingAnEditCanBeUndone(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	mon := a.do("create_monitor", map[string]any{"name": "Router", "type": "ping", "target": "192.0.2.1", "retries": 3})["id"]
	target := fmt.Sprintf("monitor:%v", mon)
	a.do("edit_monitor", map[string]any{"monitorId": mon, "retries": 5})
	first := a.lastChange(target)["id"]
	a.do("edit_monitor", map[string]any{"monitorId": mon, "name": "Gateway"})
	a.do("undo_change", map[string]any{"auditId": first})
	if m := a.do("get_monitor", map[string]any{"monitorId": mon}); m["name"] != "Router" || m["retries"] != 3.0 {
		t.Fatalf("undone: %v", m)
	}
	redo := a.lastChange(target)
	if redo["action"] != "audit.undo" || redo["undoable"] != true {
		t.Fatalf("the undo cannot be undone: %v", redo)
	}
	if !a.inCase("Router was called Gateway", "undo_change", map[string]any{"auditId": redo["id"]}) {
		t.Error("putting an edit back should not need a card")
	}
	a.undo(target)
	if m := a.do("get_monitor", map[string]any{"monitorId": mon}); m["name"] != "Gateway" || m["retries"] != 5.0 {
		t.Fatalf("the later values are lost: %v", m)
	}

	svc := a.do("create_service", map[string]any{"name": "Recipes", "url": "https://recipes.example.com"})["id"]
	target = fmt.Sprintf("service:%v", svc)
	made := a.do("edit_service", map[string]any{"serviceId": svc, "group": "Kitchen", "createMonitor": true})["monitorId"]
	if made == nil {
		t.Fatal("setup: no monitor")
	}
	a.undo(target)
	if s := a.list("list_services", nil)[0]; s["group"] == "Kitchen" || s["monitorId"] != nil || a.exists(made) {
		t.Fatalf("the monitor the edit created should go: %v", s)
	}
	a.undo(target)
	if s := a.list("list_services", nil)[0]; s["group"] != "Kitchen" || s["monitorId"] != made || !a.exists(made) {
		t.Fatalf("the edit is not back with its monitor: %v", s)
	}
}

// A service and its monitors move together: a later change of one is later for
// the others.
func TestUndoAsksWhenItsServiceChangedLater(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	s := a.do("create_service", map[string]any{"name": "Recipes", "url": "https://recipes.example.com", "createMonitor": true})
	svc, mon := s["id"], s["monitorId"]
	class := func(id any) mcp.Class {
		return a.mcp.Judge(context.Background(), a.who, "undo_change", map[string]any{"auditId": id}, mcp.Case{}).Class
	}
	a.do("edit_monitor", map[string]any{"monitorId": mon, "retries": 5})
	edit := a.lastChange(fmt.Sprintf("monitor:%v", mon))["id"]
	if class(edit) != mcp.Reversible {
		t.Error("nothing happened later")
	}
	a.do("set_service_state", map[string]any{"serviceId": svc, "action": "archive"})
	if class(edit) != mcp.Ask {
		t.Error("the monitor's service was archived later")
	}
	archive := a.lastChange(fmt.Sprintf("service:%v", svc))["id"]
	if class(archive) != mcp.Reversible {
		t.Error("nothing happened after archiving")
	}
	a.do("edit_monitor", map[string]any{"monitorId": mon, "retries": 4})
	if class(archive) != mcp.Ask {
		t.Error("the service's monitor was edited later")
	}
}

func TestSearchIgnoresAccentsCaseAndSeparators(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	a.do("create_monitor", map[string]any{"name": "Cam\u00e9ra", "type": "ping", "target": "192.0.2.7"})
	a.do("create_service", map[string]any{"name": "Home Assistant", "url": "https://ha.example.com"})
	for _, x := range [][2]string{{"list_monitors", "camera"}, {"list_monitors", "CAM\u00c9RA"}, {"list_audit", "camera"},
		{"list_services", "homeassistant"}, {"list_services", "home-assistant"}, {"list_services", "assistant home"}, {"list_audit", "homeassistant"}} {
		if got := a.list(x[0], map[string]any{"query": x[1]}); len(got) != 1 {
			t.Errorf("%s %q: %v", x[0], x[1], got)
		}
	}
	if res := a.raw("list_monitors", map[string]any{"query": "nowhere"}); !strings.Contains(res.Text, "without query") {
		t.Errorf("nothing matches, and it does not say to list them all: %s", res.Text)
	}
}

func TestListSaysThereAreArchivedToo(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	for i, n := range []string{"Library", "Library old"} {
		m := a.do("create_monitor", map[string]any{"name": n, "type": "ping", "target": "192.0.2.1"})
		s := a.do("create_service", map[string]any{"name": n, "url": "https://library.example.com"})
		if i == 1 {
			a.do("set_monitor_state", map[string]any{"monitorId": m["id"], "action": "archive"})
			a.do("set_service_state", map[string]any{"serviceId": s["id"], "action": "archive"})
		}
	}
	for tool, hint := range map[string]string{"list_monitors": "1 archived monitor (list_monitors state=archived)", "list_services": "1 archived service (list_services archived=true)"} {
		for _, args := range []map[string]any{{"query": "library"}, {}} {
			res := a.raw(tool, args)
			items, _ := res.Structured["items"].([]any)
			if len(items) != 1 || !strings.Contains(res.Text, hint) || !strings.Contains(res.Text, `"Library"`) {
				t.Errorf("%s %v: %s", tool, args, res.Text)
			}
		}
	}
	for tool, args := range map[string]map[string]any{"list_monitors": {"state": "any"}, "list_services": {"archived": true}} {
		if res := a.raw(tool, args); res.Structured["note"] != nil {
			t.Errorf("%s %v lists them already: %v", tool, args, res.Structured["note"])
		}
	}
}

// Ignoring it again removes what Farranest added since, not what a person did.
func TestIgnoringAgainKeepsAMonitorMadeByHand(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	a := newAssistant(c)
	ctx := context.Background()
	c.srv.Fleet.SetContainers(ctx, local, []agentproto.Container{{Name: "web", Image: "nginx", State: "running"}, {Name: "grafana", Image: "grafana", State: "running"}})
	mon := a.list("list_monitors", map[string]any{"query": "grafana"})[0]["id"]
	ref := fmt.Sprintf("%d:grafana", local)
	data, _ := json.Marshal(map[string]any{"items": []map[string]any{{"ref": ref, "monitorId": mon}}})
	if err := c.srv.Fleet.ForgetContainers(ctx, data); err != nil {
		t.Fatal(err)
	}
	a.do("stop_ignoring", map[string]any{"kind": "container", "ref": ref})
	resp, mine := c.do("POST", "/api/v1/monitors", map[string]any{"name": "grafana", "type": "docker", "target": "grafana", "machineId": local}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("setup: %v", mine)
	}
	a.undo("ignored")
	if !a.exists(mine["id"]) {
		t.Fatal("it deleted a monitor a person made")
	}
}
