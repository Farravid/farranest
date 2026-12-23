package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/network"
	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/proxmox"
	"github.com/farravid/farranest/internal/settings"
)

func (a assistant) undoEntry(id any) mcp.Result {
	a.c.t.Helper()
	return a.raw("undo_change", map[string]any{"auditId": id})
}

// SQLite gives the number of a purged monitor to the next one, and undoing a
// change of the first would write over it.
func TestUndoingAMonitorLeavesTheOneThatTookItsNumber(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	mon := a.do("create_monitor", map[string]any{"name": "Printer", "type": "ping", "target": "192.0.2.1"})["id"]
	target := fmt.Sprintf("monitor:%v", mon)
	a.do("edit_monitor", map[string]any{"monitorId": mon, "retries": 5})
	edited := a.lastChange(target)["id"]
	if resp, out := c.do("DELETE", "/api/v1/monitors/"+fmt.Sprint(mon), nil, true); resp.StatusCode >= 300 {
		t.Fatalf("delete: %d %v", resp.StatusCode, out)
	}
	deleted := a.lastChange(target)["id"]
	if res := a.undoEntry(deleted); res.IsError || !a.exists(mon) {
		t.Fatalf("a deleted monitor whose number is free comes back: %s", res.Text)
	}
	c.do("DELETE", "/api/v1/monitors/"+fmt.Sprint(mon), nil, true)
	deleted = a.lastChange(target)["id"]
	if _, err := c.srv.Store.DB.Exec(`DELETE FROM monitors WHERE id=?`, mon); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond) // the log keeps milliseconds
	if id := a.do("create_monitor", map[string]any{"name": "Router", "type": "ping", "target": "192.0.2.2"})["id"]; id != mon {
		t.Fatalf("setup: %v is not the number of %v", id, mon)
	}
	for what, entry := range map[string]any{"deletion": deleted, "edit": edited} {
		res := a.undoEntry(entry)
		if m := a.do("get_monitor", map[string]any{"monitorId": mon}); !res.IsError || !strings.Contains(res.Text, "Router") || m["name"] != "Router" {
			t.Errorf("undoing the %s wrote over another monitor: %v (%s)", what, m["name"], res.Text)
		}
	}
	a.do("edit_monitor", map[string]any{"monitorId": mon, "retries": 7})
	a.undo(target)
	if m := a.do("get_monitor", map[string]any{"monitorId": mon}); m["retries"] == 7.0 {
		t.Error("its own changes can still be undone")
	}
}

func TestUndoingTheAutomaticArchive(t *testing.T) {
	c := dockerServer(t)
	a := newAssistant(c)
	ctx := context.Background()
	add := func(name, port string) {
		t.Helper()
		if _, err := c.srv.Store.DB.ExecContext(ctx, `INSERT INTO discovered(name,url,grp,icon,source,source_ref,image,ports,first_seen,last_seen,check_url,protected,unit,container)
			VALUES(?,?,'','','docker',?,'','[]',1,1,'',0,'',?)`, name, "http://localhost:"+port, "data/"+name, name); err != nil {
			t.Fatal(err)
		}
	}
	add("Cache", "6380")
	add("Queue", "6381")
	c.srv.AutoIncorporate(ctx)
	c.srv.Store.DB.ExecContext(ctx, `UPDATE discovered SET check_url='tcp://192.0.2.10:6380'`)
	was, _ := serviceMonitors(c, "Cache")
	c.srv.FixDockerChecks(ctx)
	svc, m := serviceMonitors(c, "Cache")
	if m["http"].ArchivedAt == nil || svc["monitorId"] == was["monitorId"] {
		t.Fatalf("setup: not archived, or the card kept it: %v %+v", svc, m)
	}
	target := fmt.Sprintf("monitor:%d", m["http"].ID)
	a.undo(target)
	if svc, m := serviceMonitors(c, "Cache"); m["http"].ArchivedAt != nil || svc["monitorId"] != was["monitorId"] {
		t.Fatalf("not as it was: %v %+v", svc, m["http"])
	}
	c.srv.FixDockerChecks(ctx)
	if _, m := serviceMonitors(c, "Cache"); m["http"].ArchivedAt != nil {
		t.Fatal("Farranest archived again what a person took back")
	}
	a.undo(target)
	if now, m := serviceMonitors(c, "Cache"); m["http"].ArchivedAt == nil || now["monitorId"] != svc["monitorId"] {
		t.Fatalf("undoing the undo: %v %+v", now, m["http"])
	}

	// Meanwhile a person gives the card another monitor.
	other := a.do("create_monitor", map[string]any{"name": "Broker", "type": "ping", "target": "192.0.2.3"})["id"]
	svc, m = serviceMonitors(c, "Queue")
	a.do("edit_service", map[string]any{"serviceId": svc["id"], "monitorId": other})
	a.undo(fmt.Sprintf("monitor:%d", m["http"].ID))
	if svc, m := serviceMonitors(c, "Queue"); m["http"].ArchivedAt != nil || svc["monitorId"] != other {
		t.Fatalf("the monitor comes back and the card keeps the one a person chose: %v %+v", svc, m["http"])
	}
}

func TestEditMachineAndUndo(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	a := newAssistant(c)
	target := fmt.Sprintf("machine:%d", local)
	state := func() string {
		t.Helper()
		var name, power string
		var nameSet, powerSet bool
		if err := c.srv.Store.DB.QueryRow(`SELECT name, name_set, power, power_set FROM machines WHERE id=?`, local).Scan(&name, &nameSet, &power, &powerSet); err != nil {
			t.Fatal(err)
		}
		m := a.do("get_machine", map[string]any{"machineId": local})
		if m["name"] != name || m["power"] != power {
			t.Fatalf("the database says %s %s and the API %v %v", name, power, m["name"], m["power"])
		}
		return fmt.Sprintln(name, nameSet, power, powerSet)
	}
	names := func() (out []string) {
		for _, v := range c.srv.Engine.Views() {
			if v.Type == "machine" && v.MachineID == local {
				out = append(out, v.Name)
			}
		}
		return out
	}
	was, wereNamed := state(), names()
	a.do("edit_machine", map[string]any{"machineId": local, "name": "Atlas lab", "power": "intermittent"})
	if now := state(); now != "Atlas lab true intermittent true\n" || !reflect.DeepEqual(names(), []string{"Atlas lab"}) {
		t.Fatalf("edited: %s %v", now, names())
	}
	entry := a.lastChange(target)["id"]
	if !a.inCase("the Atlas lab machine was fine before", "undo_change", map[string]any{"auditId": entry}) {
		t.Error("undoing the last change of a machine the person named needs no card")
	}
	a.undo(target)
	if now := state(); now != was || !reflect.DeepEqual(names(), wereNamed) {
		t.Fatalf("not as it was: %s, before %s (%v, before %v)", now, was, names(), wereNamed)
	}
	a.undo(target)
	if now := state(); now != "Atlas lab true intermittent true\n" {
		t.Fatalf("undoing the undo: %s", now)
	}

	// A later change of something else stays.
	a.do("edit_machine", map[string]any{"machineId": local, "power": "always"})
	entry = a.lastChange(target)["id"]
	a.do("edit_machine", map[string]any{"machineId": local, "name": "Atlas two"})
	if a.inCase("undo what you did to Atlas two", "undo_change", map[string]any{"auditId": entry}) {
		t.Error("undoing with a later change in between is asked")
	}
	if res := a.undoEntry(entry); res.IsError {
		t.Fatal(res.Text)
	}
	if now := state(); now != "Atlas two true intermittent true\n" {
		t.Fatalf("undoing the first of two: %s", now)
	}
	before := state()
	if res := a.raw("edit_machine", map[string]any{"machineId": 99, "name": "x"}); !res.IsError {
		t.Error("a machine that does not exist")
	}
	if resp, _ := c.do("PATCH", "/api/v1/machines/"+fmt.Sprint(local), map[string]any{"name": "Other", "power": "no"}, true); resp.StatusCode != 400 || state() != before {
		t.Errorf("a refused change left its name: %d %s", resp.StatusCode, state())
	}
}

func TestSetThresholdsAndUndo(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	a := newAssistant(c)
	target := fmt.Sprintf("machine:%d", local)
	set := func(list ...map[string]any) mcp.Result {
		t.Helper()
		b, _ := json.Marshal(list)
		return a.raw("set_thresholds", map[string]any{"machineId": local, "thresholds": string(b)})
	}
	th := func(metric string, above, window float64, severity string) map[string]any {
		return map[string]any{"metric": metric, "above": above, "window": window, "severity": severity, "enabled": true}
	}
	with := func(m map[string]any, k string, v any) map[string]any { m = maps.Clone(m); m[k] = v; return m }
	// The state: what each one is, by number, and what Farranest will not add again.
	state := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, x := range a.list("get_thresholds", map[string]any{"machineId": local}) {
			out[fmt.Sprint(x["id"])] = fmt.Sprint(x["name"], x["metric"], x["above"], x["window"], x["severity"], x["enabled"])
		}
		for _, x := range a.list("list_ignored", nil) {
			out[fmt.Sprint(x["ref"])] = "ignored"
		}
		return out
	}
	get := func(metric string) map[string]any {
		for _, x := range a.list("get_thresholds", map[string]any{"machineId": local}) {
			if x["metric"] == metric {
				return map[string]any{"id": x["id"], "metric": metric, "above": x["above"], "window": x["window"], "severity": x["severity"], "enabled": x["enabled"]}
			}
		}
		return nil
	}
	same := func(what string, want map[string]string) {
		t.Helper()
		if got := state(); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s:\n got %v\nwant %v", what, got, want)
		}
	}
	if res := set(th("cpu", 90, 5, "warning"), th("mem", 95, 10, "warning")); res.IsError {
		t.Fatal(res.Text)
	}
	was, cpu, mem := state(), get("cpu"), get("mem")
	if resp := set(with(cpu, "above", 50), th("cpu", -1, 5, "warning")); !resp.IsError {
		t.Fatal("a wrong threshold was accepted")
	}
	same("a refused list changes nothing", was)

	if res := set(with(with(cpu, "above", 70), "enabled", false), th("swap", 40, 5, "critical")); res.IsError {
		t.Fatal(res.Text)
	}
	changed := state()
	if get("mem") != nil || get("cpu")["above"] != 70.0 || get("cpu")["enabled"] != false || get("swap") == nil {
		t.Fatalf("changed: %v", changed)
	}
	a.undo(target)
	same("undone", was)
	a.undo(target)
	same("undoing the undo", changed)
	a.undo(target)
	same("and again", was)

	// Later: the machine has another name, one more threshold, and the one that was edited is edited again.
	if res := set(with(cpu, "above", 70)); res.IsError {
		t.Fatal(res.Text)
	}
	entry := a.lastChange(target)["id"]
	a.do("edit_machine", map[string]any{"machineId": local, "name": "Atlas lab"})
	if res := set(with(cpu, "above", 60), th("cpuTemp", 85, 5, "warning")); res.IsError {
		t.Fatal(res.Text)
	}
	if res := a.undoEntry(entry); res.IsError {
		t.Fatal(res.Text)
	}
	if get("cpu")["above"] != 90.0 || get("mem")["id"] != mem["id"] || get("cpuTemp") == nil {
		t.Fatalf("undoing the first of two: %v", state())
	}
	for _, x := range a.list("get_thresholds", map[string]any{"machineId": local}) {
		if !strings.HasPrefix(x["name"].(string), "Atlas lab · ") {
			t.Errorf("a threshold with the machine's old name: %v", x["name"])
		}
	}

	// One deleted for good, whose number another monitor has.
	if res := set(get("cpu"), get("cpuTemp")); res.IsError {
		t.Fatal(res.Text)
	}
	if _, err := c.srv.Store.DB.Exec(`UPDATE monitors SET deleted_at=NULL, created_at=?, config=json_set(config,'$.name','Router') WHERE id=?`, time.Now().Add(time.Minute).UnixMilli(), mem["id"]); err != nil {
		t.Fatal(err)
	}
	now := state()
	if res := a.undoEntry(a.lastChange(target)["id"]); !res.IsError || !strings.Contains(res.Text, "Router") {
		t.Errorf("it wrote over another monitor: %s", res.Text)
	}
	same("a refused undo changes nothing", now)
	if res := a.raw("set_thresholds", map[string]any{"machineId": local, "thresholds": "all of them"}); !res.IsError {
		t.Error("thresholds that are not JSON were accepted")
	}
	same("nor does what is not JSON", now)
}

func TestMarkGuestPowerAndUndo(t *testing.T) {
	c := newServerWith(t, func(_ context.Context, s *Server) {
		s.Proxmox = &proxmox.Service{DB: s.Store.DB, Settings: s.Settings, Out: s.Out, Engine: s.Engine, Hub: s.Hub, Log: s.Log,
			NewSource: func(settings.Proxmox, string) (proxmox.Source, error) { return stubPVE{}, nil }}
	})
	c.setup()
	a := newAssistant(c)
	if _, err := c.srv.Store.DB.Exec(`INSERT INTO proxmox_objects(ref,power,rtime,name,first_seen) VALUES('qemu/100','always',7,'web',1)`); err != nil {
		t.Fatal(err)
	}
	state := func() (out string) {
		var power string
		var set bool
		c.srv.Store.DB.QueryRow(`SELECT power, power_set FROM proxmox_objects WHERE ref='qemu/100'`).Scan(&power, &set)
		return fmt.Sprint(power, " ", set)
	}
	mark := func(power string) any {
		t.Helper()
		a.do("mark_guest_power", map[string]any{"kind": "qemu", "vmid": 100, "power": power})
		return a.lastChange("proxmox:qemu/100")["id"]
	}
	mark("intermittent")
	if state() != "intermittent true" {
		t.Fatal(state())
	}
	a.undo("proxmox:qemu/100")
	if state() != "always false" {
		t.Fatalf("nobody had marked it: %s", state())
	}
	a.undo("proxmox:qemu/100")
	if state() != "intermittent true" {
		t.Fatalf("undoing the undo: %s", state())
	}
	second := mark("always")
	mark("always")
	if res := a.undoEntry(second); res.IsError || state() != "intermittent true" {
		t.Fatalf("undoing the first of two: %s %s", state(), res.Text)
	}

	third := mark("always")
	c.srv.Store.DB.Exec(`UPDATE proxmox_objects SET rtime=8, name='mail' WHERE ref='qemu/100'`)
	if res := a.undoEntry(third); !res.IsError || !strings.Contains(res.Text, "mail") || state() != "always true" {
		t.Errorf("another guest has its number: %s %s", state(), res.Text)
	}
	if res := a.raw("mark_guest_power", map[string]any{"kind": "lxc", "vmid": 9, "power": "always"}); !res.IsError {
		t.Error("a guest that does not exist")
	}
}

func TestMuteIncidentAndUndo(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	mon := a.do("create_monitor", map[string]any{"name": "Router", "type": "ping", "target": "192.0.2.1"})["id"]
	// Paused, so that its checks do not end the incident.
	a.do("set_monitor_state", map[string]any{"monitorId": mon, "action": "pause"})
	if _, err := c.srv.Store.DB.Exec(`INSERT INTO incidents(id,monitor_id,status,started_at,cause) VALUES(5,?,'down',10,'down')`, mon); err != nil {
		t.Fatal(err)
	}
	const target = "incident:5"
	mute := func(action string, more ...any) map[string]any {
		t.Helper()
		args := map[string]any{"incident": 5, "action": action}
		if len(more) > 0 {
			args["minutes"] = more[0]
		}
		return a.do("mute_incident", args)
	}
	state := func() string {
		var acked, by, until any
		if err := c.srv.Store.DB.QueryRow(`SELECT acked_at, acked_by, silenced_until FROM incidents WHERE id=5`).Scan(&acked, &by, &until); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(acked, "|", by, "|", until)
	}
	was := state()
	if in := mute("acknowledge"); in["ackedAt"] == nil {
		t.Fatalf("acknowledged: %v", in)
	}
	acked := state()
	a.undo(target)
	if state() != was {
		t.Fatalf("not as it was: %s", state())
	}
	a.undo(target)
	if state() != acked {
		t.Fatalf("undoing the undo: %s, was %s", state(), acked)
	}
	mute("unacknowledge")
	a.undo(target)
	if state() != acked {
		t.Fatalf("who acknowledged it, and when, comes back: %s, was %s", state(), acked)
	}

	// Silenced later: undoing the acknowledgement leaves that alone.
	mute("unacknowledge")
	ack := a.lastChange(target)["id"]
	if in := mute("silence"); in["silencedUntil"] == nil {
		t.Fatalf("silenced: %v", in)
	}
	silenced := strings.Split(state(), "|")[2]
	if res := a.undoEntry(ack); res.IsError || state() != strings.TrimSuffix(acked, strings.Split(acked, "|")[2])+silenced {
		t.Fatalf("undoing with a silence in between: %s (%s)", state(), res.Text)
	}
	if in := mute("unsilence"); in["silencedUntil"] != nil {
		t.Fatalf("no longer silenced: %v", in)
	}
	a.undo(target)
	if got := strings.Split(state(), "|")[2]; got != silenced {
		t.Fatalf("the silence comes back as it was: %s, was %s", got, silenced)
	}

	mute("silence", 5)
	c.srv.Store.DB.Exec(`UPDATE incidents SET ended_at=20 WHERE id=5`)
	if res := a.undoEntry(a.lastChange(target)["id"]); !res.IsError {
		t.Error("an incident that is over has nothing to undo")
	}
	if res := a.raw("mute_incident", map[string]any{"incident": 5, "action": "acknowledge"}); !res.IsError {
		t.Error("an incident that is over cannot be acknowledged")
	}
}

func TestScanNetworkTool(t *testing.T) {
	scanned := make(chan bool, 1)
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		s.Network = &network.Service{DB: s.Store.DB, Hub: s.Hub, Notify: s.Notify, Audit: s.Audit, Settings: s.Settings,
			Log: slog.New(slog.NewTextHandler(io.Discard, nil)), PublicURL: func() string { return "" }}
	})
	c.setup()
	a := newAssistant(c)
	if res := a.raw("scan_network", nil); !res.IsError {
		t.Fatal("there is no scanner")
	}
	c.srv.Network.DemoScan = func() { scanned <- true }
	a.do("scan_network", nil)
	select {
	case <-scanned:
	case <-time.After(5 * time.Second):
		t.Fatal("nothing was scanned")
	}
}

func TestUpdateTools(t *testing.T) {
	c, _, failed := newFixServer(t)
	a := newAssistant(c)
	fix := a.do("propose_update_fix", map[string]any{"runId": failed.ID})
	if got := a.do("discard_update_fix", map[string]any{"fixId": fix["id"]}); got["state"] != "discarded" {
		t.Fatalf("discarded: %v", got["state"])
	}
	var ctr, tag any
	for _, u := range a.list("list_updates", nil) {
		if av, _ := u["available"].(map[string]any); u["state"] == "available" && av != nil {
			ctr, tag = u["containerId"], av["tag"]
			break
		}
	}
	if ctr == nil {
		t.Fatal("setup: the demo has no update available")
	}
	if got := a.do("skip_update", map[string]any{"container": ctr, "tag": tag}); got["state"] != "skipped" || got["skippedTag"] != tag {
		t.Fatalf("skipped: %v %v", got["state"], got["skippedTag"])
	}
	if got := a.do("skip_update", map[string]any{"container": ctr}); got["state"] != "available" {
		t.Fatalf("offered again: %v", got["state"])
	}
}

func TestRestoreTaskVersionTool(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	c.srv.Fleet.AttachPeer(context.Background(), local, &tasksPeer{})
	a := newAssistant(c)
	task := a.do("create_task", map[string]any{"machineId": local, "name": "sweep", "title": "Sweep", "kind": "task", "schedule": "every 5m", "script": "echo one"})["id"]
	a.do("set_task_script", map[string]any{"taskId": task, "script": "echo two"})
	if got := a.do("restore_task_version", map[string]any{"taskId": task, "version": 1}); got["version"] != 3.0 || !strings.Contains(fmt.Sprint(got["script"]), "echo one") {
		t.Fatalf("task: %v", got)
	}
	if res := a.raw("restore_task_version", map[string]any{"taskId": task, "version": 9}); !res.IsError {
		t.Error("a version that does not exist")
	}
}

func TestRestoreAgentVersionTool(t *testing.T) {
	c := newAgentsServer(t, func(*Server) {})
	a := newAssistant(c)
	if resp, out := c.do("PUT", "/api/v1/agents/updates", map[string]any{"criteria": "Be brief.", "note": "shorter"}, true); resp.StatusCode != 200 {
		t.Fatalf("setup: %d %v", resp.StatusCode, out)
	}
	before := a.do("get_agent", map[string]any{"agentId": "updates"})
	got := a.do("restore_agent_version", map[string]any{"agentId": "updates", "version": 0, "note": "the original was better"})
	if got["criteria"] == before["criteria"] || got["criteria"] == "" || got["criteria"] == nil {
		t.Fatalf("agent: %v, before %v", got["criteria"], before["criteria"])
	}
}

func TestUndoPilotActionTool(t *testing.T) {
	undone := 0
	c := newServerWith(t, func(_ context.Context, s *Server) {
		p := &pilot.Pilot{DB: s.Store.DB, Doer: s, Audit: s.Audit, Log: s.Log, Settings: runningPilot}
		p.Register(&pilot.Handler{ID: "devices.name", Undo: func(context.Context, *pilot.Pilot, *pilot.Action) error { undone++; return nil }})
		for _, r := range p.Routes() {
			s.AddRoutes(Route{Method: r.Method, Path: r.Path, Scopes: []string{r.Scope}, OperationID: r.OperationID, Handle: r.Handler})
		}
	})
	c.setup()
	a := newAssistant(c)
	if _, err := c.srv.Store.DB.Exec(`INSERT INTO pilot_actions(id,action,target,title,reason,source,mode,state,created_at,undo) VALUES(3,'devices.name','device:x','Name the printer','r','rule','auto','done',1,'{}')`); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"actionId": 3.0}
	if v := a.mcp.Judge(context.Background(), a.who, "undo_pilot_action", args, mcp.Case{}); v.Class != mcp.Ask || !strings.Contains(v.Says, "Name the printer") {
		t.Errorf("the card must say what is undone: %+v", v)
	}
	if got := a.do("undo_pilot_action", args); got["state"] != "undone" || undone != 1 {
		t.Fatalf("undone %d times: %v", undone, got)
	}
	if res := a.raw("undo_pilot_action", args); !res.IsError {
		t.Error("undone twice")
	}
}
