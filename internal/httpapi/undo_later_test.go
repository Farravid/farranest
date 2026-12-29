package httpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/uptime"
)

// thLab is the assistant on a machine with the thresholds Farranest gives it.
type thLab struct {
	assistant
	local  int64
	target string
}

func newLab(t *testing.T) thLab {
	t.Helper()
	c, _, local := newFleetServer(t)
	c.setup()
	l := thLab{newAssistant(c), local, fmt.Sprintf("machine:%d", local)}
	l.reading()
	if len(l.thresholds()) < 2 {
		t.Fatal("setup: no thresholds")
	}
	return l
}

// reading is a report of the machine: the one that creates the templates it misses.
func (l thLab) reading() { l.c.srv.Fleet.Ingest(context.Background(), l.local, agentproto.Metrics{}) }

// thresholds, by number: the tool sorts them by name, and theirs begins with the host's.
func (l thLab) thresholds() []map[string]any {
	out := l.list("get_thresholds", map[string]any{"machineId": l.local})
	slices.SortFunc(out, func(a, b map[string]any) int { return cmp.Compare(a["id"].(float64), b["id"].(float64)) })
	return out
}

func (l thLab) show() (out []string) {
	for _, x := range l.thresholds() {
		out = append(out, fmt.Sprint(x["id"], "|", x["name"], "|", x["above"], "|", x["window"], "|", x["severity"], "|", x["enabled"]))
	}
	return out
}

func (l thLab) try(list []map[string]any) mcp.Result {
	l.c.t.Helper()
	b, _ := json.Marshal(list)
	return l.raw("set_thresholds", map[string]any{"machineId": l.local, "thresholds": string(b)})
}

func (l thLab) set(list []map[string]any) {
	l.c.t.Helper()
	if res := l.try(list); res.IsError {
		l.c.t.Fatal(res.Text)
	}
}

func (l thLab) same(what string, want []string) {
	l.c.t.Helper()
	if got := l.show(); !reflect.DeepEqual(got, want) {
		l.c.t.Errorf("%s:\n got %v\nwant %v", what, got, want)
	}
}

// free: the assistant undoes that entry without a card.
func (a assistant) free(entry any) bool {
	return a.mcp.Judge(context.Background(), a.who, "undo_change", map[string]any{"auditId": entry}, mcp.Case{}).Class == mcp.Reversible
}

func (a assistant) checks(id int64, from, n int, o uptime.Outcome) {
	for i := from; i < from+n; i++ {
		a.c.srv.Engine.Apply(id, uptime.Observation{At: time.Now().Add(time.Duration(i) * 10 * time.Minute), Outcome: o, Kind: "threshold", Message: "x"})
	}
}

func (a assistant) openIncident(id int64) (incident int64) {
	a.c.srv.Store.DB.QueryRow(`SELECT id FROM incidents WHERE monitor_id=? AND ended_at IS NULL`, id).Scan(&incident)
	return incident
}

func (a assistant) exec(q string, args ...any) {
	a.c.t.Helper()
	if _, err := a.c.srv.Store.DB.Exec(q, args...); err != nil {
		a.c.t.Fatal(err)
	}
}

// Deleting one closes its incident. Back in the bad state it had, nothing would
// open another while it goes on failing.
func TestUndoingADeletionAlertsAgain(t *testing.T) {
	l := newLab(t)
	list := l.thresholds()
	id := int64(list[0]["id"].(float64))
	del := map[string]func(){
		"threshold": func() { l.set(list[1:]); l.undo(l.target) },
		"off":       func() { off := l.thresholds(); off[0]["enabled"] = false; l.set(off); l.undo(l.target) },
		"monitor": func() {
			l.c.do("DELETE", fmt.Sprintf("/api/v1/monitors/%d", id), nil, true)
			l.undo(fmt.Sprintf("monitor:%d", id))
		},
	}
	for i, what := range []string{"threshold", "off", "monitor"} {
		l.checks(id, i*20, 6, uptime.OutcomeDegraded)
		first := l.openIncident(id)
		if first == 0 {
			t.Fatalf("setup: %s has no incident", what)
		}
		del[what]()
		if l.openIncident(id) != 0 {
			t.Fatalf("%s: its incident goes on", what)
		}
		var state string
		l.c.srv.Store.DB.QueryRow(`SELECT json_extract(state,'$.status') FROM monitors WHERE id=?`, id).Scan(&state)
		if uptime.Status(state).Bad() {
			t.Errorf("%s: after a restart it would still be %s", what, state)
		}
		l.checks(id, i*20+10, 6, uptime.OutcomeDegraded)
		if again := l.openIncident(id); again == 0 || again == first {
			t.Fatalf("%s: it still fails and there is no new incident", what)
		}
	}
}

// Without the template's severity, Farranest creates the template again.
func TestUndoingASeverityLeavesOneThreshold(t *testing.T) {
	l := newLab(t)
	was := l.show()
	list := l.thresholds()
	list[0]["severity"] = "critical"
	l.set(list)
	time.Sleep(2 * time.Millisecond) // the log keeps milliseconds
	l.reading()
	if len(l.show()) != len(was)+1 {
		t.Fatalf("setup: the template did not come back: %v", l.show())
	}
	l.undo(l.target)
	l.reading()
	l.same("undone", was)
}

// The same with one that was deleted and that a person stopped ignoring.
func TestUndoingADeletedThresholdLeavesOne(t *testing.T) {
	l := newLab(t)
	was := l.show()
	l.set(l.thresholds()[1:])
	entry := l.lastChange(l.target)["id"]
	if !l.free(entry) {
		t.Error("nothing happened later and it needs a card")
	}
	time.Sleep(2 * time.Millisecond)
	ignored := l.list("list_ignored", nil)
	if len(ignored) != 1 {
		t.Fatalf("setup: %v", ignored)
	}
	l.do("stop_ignoring", map[string]any{"kind": ignored[0]["kind"], "ref": ignored[0]["ref"]})
	l.reading()
	if l.free(entry) {
		t.Error("a person decided about it later and it needs no card")
	}
	if res := l.undoEntry(entry); res.IsError {
		t.Fatal(res.Text)
	}
	l.same("undone", was)
}

// One it created, purged since, whose number another threshold has.
func TestUndoingLeavesTheThresholdThatTookTheNumber(t *testing.T) {
	l := newLab(t)
	list := l.thresholds()
	l.set(append(list, map[string]any{"metric": "gpuBusy", "target": "0", "above": 50, "window": 5, "severity": "warning"}))
	entry := l.lastChange(l.target)["id"]
	busy := func() any {
		for _, x := range l.thresholds() {
			if x["metric"] == "gpuBusy" {
				return x["id"]
			}
		}
		return nil
	}
	added := busy()
	l.c.do("DELETE", "/api/v1/monitors/"+fmt.Sprint(added), nil, true)
	l.exec(`DELETE FROM monitors WHERE id=?`, added)
	time.Sleep(2 * time.Millisecond)
	l.set(append(list, map[string]any{"metric": "gpuBusy", "target": "1", "above": 60, "window": 5, "severity": "warning"}))
	now := l.show()
	if got := busy(); got != added {
		t.Fatalf("setup: %v is not the number of %v", got, added)
	}
	if res := l.undoEntry(entry); res.IsError {
		t.Fatal(res.Text)
	}
	l.same("it deleted another one", now)
}

func TestUndoingAThresholdKeepsLaterChangesOfTheRest(t *testing.T) {
	l := newLab(t)
	list := l.thresholds()
	id := list[0]["id"]
	list[0]["above"] = 50.0
	l.set(list)
	entry := l.lastChange(l.target)["id"]
	l.do("edit_monitor", map[string]any{"monitorId": id, "name": "Hot kitchen"})
	l.c.do("PATCH", fmt.Sprintf("/api/v1/monitors/%v", id), map[string]any{"window": 7}, true)
	l.do("set_monitor_state", map[string]any{"monitorId": id, "action": "pause"})
	if res := l.undoEntry(entry); res.IsError {
		t.Fatal(res.Text)
	}
	if got := l.thresholds()[0]; got["above"] == 50.0 || got["window"] != 7.0 || got["enabled"] != false || got["name"] != "Hot kitchen" {
		t.Errorf("only the limit was to go back: %v", got)
	}
}

// What one thing changes in another: without a card only what nobody touched later.
func TestUndoAsksAfterALaterChangeElsewhere(t *testing.T) {
	limit := func(l thLab, above float64) {
		list := l.thresholds()
		list[0]["above"] = above
		l.set(list)
	}
	monitor := func(l thLab) string { return fmt.Sprintf("monitor:%v", l.thresholds()[0]["id"]) }
	edit := func(l thLab) {
		l.do("edit_monitor", map[string]any{"monitorId": l.thresholds()[0]["id"], "retries": 5})
	}
	for name, tc := range map[string]struct {
		first  func(thLab)
		target func(thLab) string
		later  func(thLab)
	}{
		"thresholds, then one paused": {func(l thLab) { limit(l, 50) }, func(l thLab) string { return l.target },
			func(l thLab) {
				l.do("set_monitor_state", map[string]any{"monitorId": l.thresholds()[0]["id"], "action": "pause"})
			}},
		"thresholds, then one deleted": {func(l thLab) { limit(l, 50) }, func(l thLab) string { return l.target },
			func(l thLab) {
				l.c.do("DELETE", fmt.Sprintf("/api/v1/monitors/%v", l.thresholds()[0]["id"]), nil, true)
			}},
		"a threshold's monitor, then the thresholds": {edit, monitor, func(l thLab) { limit(l, 50) }},
		"a threshold's monitor, then the machine's name": {edit, monitor,
			func(l thLab) { l.do("edit_machine", map[string]any{"machineId": l.local, "name": "Atlas lab"}) }},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t)
			target := tc.target(l)
			tc.first(l)
			entry := l.lastChange(target)["id"]
			if !l.free(entry) {
				t.Error("nothing happened later and it needs a card")
			}
			time.Sleep(2 * time.Millisecond)
			tc.later(l)
			if l.free(entry) {
				t.Error("it goes over a later change without a card")
			}
		})
	}
}

// Its card names the monitor, which is deleted later and says no more whose it was.
func TestUndoingAServiceAsksAfterItsMonitorIsDeleted(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	mon := a.do("create_monitor", map[string]any{"name": "Printer", "type": "ping", "target": "192.0.2.1"})["id"]
	svc := a.do("create_service", map[string]any{"name": "Printer", "url": "http://printer.home.arpa", "monitorId": mon})["id"]
	a.do("edit_service", map[string]any{"serviceId": svc, "name": "Press"})
	entry := a.lastChange(fmt.Sprintf("service:%v", svc))["id"]
	if !a.free(entry) {
		t.Error("nothing happened later and it needs a card")
	}
	time.Sleep(2 * time.Millisecond)
	c.do("DELETE", "/api/v1/monitors/"+fmt.Sprint(mon), nil, true)
	if a.free(entry) {
		t.Error("it would tie the card to a deleted monitor without a card")
	}
}

// Dismissed, no longer ignored and added: going back would propose it twice.
func TestUndoingADismissalOfWhatIsAddedNow(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	a.exec(`INSERT INTO discovered(id,name,url,grp,icon,source,source_ref,image,ports,first_seen,last_seen,check_url,protected,unit,container)
		VALUES(7,'Cache','http://cache.home.arpa','','','docker','data/cache','','[]',1,unixepoch()*1000,'',0,'','cache')`)
	a.do("decide_discovered", map[string]any{"discoveredId": 7, "action": "dismiss"})
	entry := a.lastChange("discovered:7")["id"]
	if !a.free(entry) {
		t.Error("nothing happened later and it needs a card")
	}
	time.Sleep(2 * time.Millisecond)
	a.exec(`INSERT INTO ignored(resource,ref,at) VALUES('service','docker:data/cache',1)`)
	a.do("stop_ignoring", map[string]any{"kind": "service", "ref": "docker:data/cache"})
	if a.free(entry) {
		t.Error("a person decided about it later and it needs no card")
	}
	a.exec(`UPDATE discovered SET state='accepted' WHERE id=7`)
	if res := a.undoEntry(entry); res.IsError {
		t.Fatal(res.Text)
	}
	var state string
	c.srv.Store.DB.QueryRow(`SELECT state FROM discovered WHERE id=7`).Scan(&state)
	if state != "accepted" {
		t.Errorf("it is proposed again: %s", state)
	}
}

// Down and degraded are two incidents, and the second inherits the marks of the first.
func TestUndoingAMarkTheNextIncidentInherited(t *testing.T) {
	for action, column := range map[string]string{"acknowledge": "acked_at", "silence": "silenced_until"} {
		t.Run(action, func(t *testing.T) {
			c := newServer(t)
			c.setup()
			a := newAssistant(c)
			id := int64(a.do("create_monitor", map[string]any{"name": "Router", "type": "push", "interval": 86400})["id"].(float64))
			mark := func(in int64) (v any) {
				c.srv.Store.DB.QueryRow(`SELECT `+column+` FROM incidents WHERE id=?`, in).Scan(&v)
				return v
			}
			a.checks(id, 0, 6, uptime.OutcomeFail)
			first := a.openIncident(id)
			target := fmt.Sprintf("incident:%d", first)
			a.do("mute_incident", map[string]any{"incident": first, "action": action})
			entry := a.lastChange(target)["id"]
			a.checks(id, 10, 10, uptime.OutcomeDegraded)
			next := a.openIncident(id)
			if first == 0 || next == 0 || next == first || mark(next) == nil {
				t.Fatalf("setup: %d, then %d with %v", first, next, mark(next))
			}
			set := mark(next)
			if !a.free(entry) {
				t.Error("nobody touched it later and it needs a card")
			}
			if res := a.undoEntry(entry); res.IsError || mark(next) != nil {
				t.Fatalf("it goes on in the next incident: %v %s", mark(next), res.Text)
			}
			undo := a.lastChange(target)["id"]
			a.undo(target)
			if mark(next) != set {
				t.Fatalf("undoing the undo: %v, was %v", mark(next), set)
			}

			// A person marks the second one: that is not what the first did.
			time.Sleep(2 * time.Millisecond)
			a.do("mute_incident", map[string]any{"incident": next, "action": action, "minutes": 5})
			now := mark(next)
			if a.free(undo) || a.free(a.lastChange(target)["id"]) {
				t.Error("it goes over a later change of the next incident without a card")
			}
			a.exec(`UPDATE audit SET undone_at=NULL WHERE id=?`, entry)
			if res := a.undoEntry(entry); !res.IsError || mark(next) != now {
				t.Errorf("it wrote over a person's: %v, was %v (%s)", mark(next), now, res.Text)
			}
		})
	}
}

func TestUndoingAMarkLeavesTheIncidentThatTookItsNumber(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	mon := a.do("create_monitor", map[string]any{"name": "Router", "type": "push", "interval": 86400})["id"]
	add := func(started int, acked any) {
		a.exec(`INSERT INTO incidents(id,monitor_id,status,started_at,cause,acked_at) VALUES(5,?,'down',?,'down',?)`, mon, started, acked)
	}
	add(10, nil)
	a.do("mute_incident", map[string]any{"incident": 5, "action": "acknowledge"})
	a.exec(`DELETE FROM incidents WHERE id=5`)
	add(20, 21)
	res := a.undoEntry(a.lastChange("incident:5")["id"])
	var acked any
	c.srv.Store.DB.QueryRow(`SELECT acked_at FROM incidents WHERE id=5`).Scan(&acked)
	if !res.IsError || acked != int64(21) {
		t.Errorf("it changed another incident: %v (%s)", acked, res.Text)
	}
}

func TestAPurgedMonitorComesBackAsItself(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	mon := a.do("create_monitor", map[string]any{"name": "Printer", "type": "ping", "target": "192.0.2.1"})["id"]
	target := fmt.Sprintf("monitor:%v", mon)
	a.do("edit_monitor", map[string]any{"monitorId": mon, "retries": 5})
	edited := a.lastChange(target)["id"]
	c.do("DELETE", "/api/v1/monitors/"+fmt.Sprint(mon), nil, true)
	a.exec(`DELETE FROM monitors WHERE id=?`, mon)
	time.Sleep(2 * time.Millisecond)
	a.undo(target)
	if res := a.undoEntry(edited); res.IsError {
		t.Errorf("it is taken for another one: %s", res.Text)
	}
}

func TestThresholdsThatAreNotAList(t *testing.T) {
	l := newLab(t)
	was := l.show()
	for _, s := range []string{"null", "{}", "[null]", `""`} {
		if res := l.raw("set_thresholds", map[string]any{"machineId": l.local, "thresholds": s}); !res.IsError {
			t.Errorf("%s was accepted: %s", s, res.Text)
		}
		l.same(s, was)
	}
	// One that does not say whether it is on, is on; and saving the same is no change.
	last := l.lastChange("machine")
	list := l.thresholds()
	for _, x := range list {
		delete(x, "enabled")
	}
	l.set(list)
	l.same("without enabled", was)
	if now := l.lastChange("machine"); !reflect.DeepEqual(now, last) {
		t.Errorf("nothing changed and it is in the log: %v", now)
	}
}

func TestChangesTheDatabaseRefuses(t *testing.T) {
	l := newLab(t)
	was := l.show()
	list := l.thresholds()
	l.exec(fmt.Sprintf(`CREATE TRIGGER full BEFORE UPDATE ON monitors WHEN NEW.id=%v BEGIN SELECT RAISE(ABORT,'disk full'); END`, list[1]["id"]))
	list[0]["above"], list[1]["above"] = 11, 12
	if res := l.try(list); !res.IsError {
		t.Error("half of the thresholds, and it says it went well")
	}
	if reflect.DeepEqual(l.show(), was) {
		t.Fatal("setup: the first one did not change")
	}
	l.undo(l.target)
	l.same("the half that was saved can be undone", was)

	// One it can't delete stays, and is not ignored either.
	if res := l.try(append(l.thresholds()[:1], l.thresholds()[2:]...)); !res.IsError {
		t.Error("it was not deleted, and it says it went well")
	}
	l.same("not deleted", was)
	if ig := l.list("list_ignored", nil); len(ig) != 0 {
		t.Errorf("ignored: %v", ig)
	}
	l.exec(`DROP TRIGGER full`)

	name := func() string {
		t.Helper()
		var name string
		l.c.srv.Store.DB.QueryRow(`SELECT name FROM machines WHERE id=?`, l.local).Scan(&name)
		if m, _ := l.c.srv.Fleet.Machine(l.local); m.Name != name {
			t.Errorf("the database says %q and the memory %q", name, m.Name)
		}
		return name
	}
	l.do("edit_machine", map[string]any{"machineId": l.local, "name": "Atlas lab"})
	l.exec(`CREATE TRIGGER full BEFORE UPDATE OF name ON machines BEGIN SELECT RAISE(ABORT,'disk full'); END`)
	if res := l.undoEntry(l.lastChange(l.target)["id"]); !res.IsError || name() != "Atlas lab" {
		t.Errorf("undoing: %q (%s)", name(), res.Text)
	}
	if res := l.raw("edit_machine", map[string]any{"machineId": l.local, "name": "Atlas two"}); !res.IsError || name() != "Atlas lab" {
		t.Errorf("editing: %q (%s)", name(), res.Text)
	}
}

func TestNamesAPersonChoseStay(t *testing.T) {
	l := newLab(t)
	list := l.thresholds()
	l.do("edit_monitor", map[string]any{"monitorId": list[0]["id"], "name": "Hot kitchen"})
	var own int64
	for _, v := range l.c.srv.Engine.Views() {
		if v.Type == "machine" {
			own = v.ID
		}
	}
	l.do("edit_monitor", map[string]any{"monitorId": own, "name": "The box"})
	was := l.show()

	list[0]["above"], list[1]["above"] = 55, 56
	l.set(list)
	if now := l.thresholds(); now[0]["name"] != "Hot kitchen" || !strings.Contains(now[1]["name"].(string), "> 56") {
		t.Errorf("saved: %v", l.show())
	}
	l.undo(l.target)
	l.same("undone", was)

	l.do("edit_machine", map[string]any{"machineId": l.local, "name": "  Atlas lab "})
	if m, _ := l.c.srv.Fleet.Machine(l.local); m.Name != "Atlas lab" {
		t.Errorf("name: %q", m.Name)
	}
	if v, _ := l.c.srv.Engine.View(own); v.Name != "The box" {
		t.Errorf("the machine's monitor is %q", v.Name)
	}
	for _, n := range []string{"", "  "} {
		if res := l.raw("edit_machine", map[string]any{"machineId": l.local, "name": n}); !res.IsError {
			t.Errorf("the name %q was accepted", n)
		}
	}
	l.undo(l.target)
	l.same("the machine's name undone", was)
}

// For the race detector.
func TestThresholdsAndNameAtOnce(t *testing.T) {
	l := newLab(t)
	list := l.thresholds()
	done := make(chan bool)
	go func() {
		defer close(done)
		for i := range 20 {
			n := fmt.Sprint("Atlas ", i)
			l.c.srv.Fleet.Patch(context.Background(), l.local, &n, nil)
		}
	}()
	for i := range 20 {
		list[0]["above"] = 50 + i
		l.set(list)
	}
	<-done
}

// SQLite gives the number of a deleted row to the next one: undoing what was
// done to the old one leaves the new one alone.
func TestUndoLeavesTheOneWithItsNumber(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	entries := func(target string) (out []map[string]any) {
		_, list := c.doList("GET", "/api/v1/audit?limit=50")
		for _, e := range list {
			if e["target"] == target && e["undoable"] == true {
				out = append(out, e)
			}
		}
		return out
	}
	refused := func(what string, n int, old []map[string]any, now func() string) {
		t.Helper()
		if len(old) != n {
			t.Fatalf("setup: %s has %d entries: %v", what, len(old), old)
		}
		was := now()
		for _, e := range old {
			if res := a.undoEntry(e["id"]); !res.IsError {
				t.Errorf("%s: undoing %v was accepted", what, e["action"])
			}
			if is := now(); is != was {
				t.Fatalf("%s: undoing %v changed another one:\n%s\n%s", what, e["action"], was, is)
			}
		}
	}

	create := func(name string) string {
		return fmt.Sprint(a.do("create_service", map[string]any{"name": name, "url": "https://" + name + ".example.com"})["id"])
	}
	id := create("films")
	c.do("PUT", "/api/v1/hands-off/service/"+id, nil, true)
	a.do("edit_service", map[string]any{"serviceId": json.Number(id), "group": "Media"})
	c.do("POST", "/api/v1/services/"+id+"/archive", nil, true)
	c.do("DELETE", "/api/v1/services/"+id, nil, true)
	old := entries("service:" + id)
	time.Sleep(2 * time.Millisecond)
	if again := create("notes"); again != id {
		t.Fatalf("setup: number %s, not %s", again, id)
	}
	refused("service", 4, old, func() string { return fmt.Sprint(a.list("list_services", nil)) })
	var marks int
	c.srv.Store.DB.QueryRow(`SELECT count(*) FROM hands_off WHERE kind='service'`).Scan(&marks)
	if marks != 0 {
		t.Error("the new service has the hands off mark of the old one")
	}

	mon := newMonitor(t, c, httpMonitor)
	window := func(reason string) string {
		_, w := c.do("POST", "/api/v1/maintenance", map[string]any{"name": reason, "monitorIds": []any{mon}, "startsAt": time.Now(), "endsAt": time.Now().Add(time.Hour), "reason": reason}, true)
		return fmt.Sprint(w["id"])
	}
	id = window("cabling")
	c.do("DELETE", "/api/v1/maintenance/"+id, nil, true)
	old = entries("maintenance:" + id)
	time.Sleep(2 * time.Millisecond)
	if again := window("painting"); again != id {
		t.Fatalf("setup: number %s, not %s", again, id)
	}
	refused("maintenance", 2, old, func() string { return fmt.Sprint(a.list("list_maintenance", nil)) })

	// Its own changes are still undone, one after another.
	time.Sleep(2 * time.Millisecond)
	c.do("DELETE", "/api/v1/maintenance/"+id, nil, true)
	undoAudit(t, c, lastAudit(t, c, "maintenance.delete"))
	for _, e := range entries("maintenance:" + id) {
		if e["action"] != "maintenance.delete" {
			undoAudit(t, c, e)
			break
		}
	}
	if left := a.list("list_maintenance", nil); len(left) != 0 {
		t.Errorf("windows left: %v", left)
	}
}

func TestDeletionsTheDatabaseRefuses(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	c.do("POST", "/api/v1/apikeys", map[string]any{"name": "probe", "scopes": []string{"read"}}, true)
	svc := a.do("create_service", map[string]any{"name": "Films", "url": "https://films.example.com", "createMonitor": true})
	for _, table := range []string{"api_keys", "services"} {
		a.exec(`CREATE TRIGGER full_` + table + ` BEFORE DELETE ON ` + table + ` BEGIN SELECT RAISE(ABORT,'disk full'); END`)
	}
	var key int
	c.srv.Store.DB.QueryRow(`SELECT max(id) FROM api_keys WHERE name='probe'`).Scan(&key)
	for _, path := range []string{fmt.Sprintf("/api/v1/apikeys/%d", key), fmt.Sprintf("/api/v1/services/%v", svc["id"])} {
		if resp, _ := c.do("DELETE", path, nil, true); resp.StatusCode != 500 {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
	}
	if !a.exists(svc["monitorId"]) {
		t.Error("the service stays and lost its monitor")
	}
	_, list := c.doList("GET", "/api/v1/audit?limit=50")
	for _, e := range list {
		if e["action"] == "apikey.delete" || e["action"] == "service.delete" {
			t.Errorf("in the log and not done: %v", e)
		}
	}
}
