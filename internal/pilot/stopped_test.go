package pilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/pilotgate"
)

// pilotArchive records the pilot's archive of target at at (ms), as applying
// monitors.archive leaves it.
func (w *world) pilotArchive(t *testing.T, target string, at int64) {
	t.Helper()
	if _, err := w.p.DB.Exec(`INSERT INTO pilot_actions(action,target,title,mode,state,params,created_at,applied_at) VALUES(?,?,'Archive','auto','done','{}',?,?)`,
		pilotgate.MonitorsArchive, target, at, at); err != nil {
		t.Fatal(err)
	}
	w.auditArchive(t, "system", target)
}

func (w *world) auditArchive(t *testing.T, actor, target string) {
	t.Helper()
	kind, _, _ := strings.Cut(target, ":")
	if _, err := w.p.DB.Exec(`INSERT INTO audit(at,actor,action,target) VALUES(?,?,?,?)`, w.now.UnixMilli(), actor, kind+".archive", target); err != nil {
		t.Fatal(err)
	}
}

// archivedService puts a service the pilot archived long ago, with its tray row.
func (w *world) archivedService(t *testing.T, id int64, ref string) {
	t.Helper()
	at := w.now.Add(-ArchivedKeep - time.Hour).UnixMilli()
	w.pilotArchive(t, fmt.Sprintf("service:%d", id), at)
	if _, err := w.p.DB.Exec(`INSERT INTO services(id,name,url,source,source_ref,archived_at,created_at) VALUES(?,?,?,?,?,?,?)`, id, "App "+ref, "http://x", "docker", ref, at, at); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.DB.Exec(`INSERT INTO discovered(name,url,source,source_ref,first_seen,last_seen,state) VALUES(?,?,?,?,?,?,?)`, "App "+ref, "http://x", "docker", ref, at, at, "dismissed"); err != nil {
		t.Fatal(err)
	}
}

func (w *world) discovered(t *testing.T, ref string) bool {
	t.Helper()
	var n int
	w.p.DB.QueryRow(`SELECT count(*) FROM discovered WHERE source_ref=?`, ref).Scan(&n)
	return n > 0
}

// Deleting what was archived a month ago forgets the tray row only when its
// container is gone: one still running (archived to hide it) stays dismissed,
// or the next scan would add it back.
func TestPurgeForgetsOnlyWhatTheSourceDropped(t *testing.T) {
	w := newWorld(t)
	w.archivedService(t, 1, "media/kept")
	w.archivedService(t, 2, "media/gone")
	w.doer.resp = map[string]string{
		"GET " + allMonitors:     `[]`,
		"GET /api/v1/containers": `[{"id":"1:kept","name":"kept","composeProject":"media","composeService":"kept"}]`,
	}
	w.p.purgeArchived(context.Background())
	if !w.doer.called("DELETE /api/v1/services/1") || !w.doer.called("DELETE /api/v1/services/2") {
		t.Fatalf("both are past the month: %v", w.doer.calls)
	}
	if !w.discovered(t, "media/kept") {
		t.Error("still running: its tray row must stay (dismissed)")
	}
	if w.discovered(t, "media/gone") {
		t.Error("its container is gone: discovery must forget it")
	}
}

// The purge deletes: paused, or with monitors.archive not on auto, it does nothing;
// when it acts it leaves a journal line, and that line stops RestoreReturned
// from unarchiving what no longer exists.
func TestPurgeFollowsThePolicyAndIsJournaled(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.archivedService(t, 1, "media/app")
	w.doer.resp = map[string]string{"GET " + allMonitors: `[]`, "GET /api/v1/containers": `[{"id":"1:app","name":"app","composeProject":"media","composeService":"app"}]`}

	w.set.Paused = true
	w.p.purgeArchived(ctx)
	w.set.Paused = false
	w.set.Policies[pilotgate.MonitorsArchive] = "ask"
	w.p.purgeArchived(ctx)
	if w.doer.called("DELETE /api/v1/services/1") {
		t.Fatal("paused or on \"ask\": nothing is deleted")
	}

	// The pilot archived it because its container went; the container is
	// back now (same name), but the service was deleted in between.
	w.p.DB.Exec(`UPDATE pilot_actions SET params=? WHERE target='service:1'`, `{"serviceId":1,"name":"App","ref":"media/app"}`)
	w.set.Policies[pilotgate.MonitorsArchive] = "auto"
	w.p.purgeArchived(ctx)
	if !w.doer.called("DELETE /api/v1/services/1") {
		t.Fatalf("on auto it deletes: %v", w.doer.calls)
	}
	list, _ := w.p.List(ctx, "done", pilotgate.MonitorsArchive, "", 10)
	if len(list) == 0 || list[0].Target != "service:1" || list[0].Mode != "auto" {
		t.Fatalf("the deletion must be in the journal: %+v", list)
	}
	w.p.RestoreReturned(ctx)
	if w.doer.called("POST /api/v1/services/1/unarchive") {
		t.Fatal("RestoreReturned tried to unarchive a deleted service")
	}
}

// The purge deletes what the pilot archived and nothing else: not what a
// person archived, before or after the pilot, nor what nobody knows who did.
func TestPurgeDeletesOnlyWhatThePilotArchived(t *testing.T) {
	w := newWorld(t)
	old := w.now.Add(-ArchivedKeep - time.Hour)
	// The pilot's times have milliseconds; a monitor's archive time has not.
	at := old.UnixMilli() + 387
	// taken are the checks the service's archive took with it.
	service := func(id, archivedAt int64, taken ...int64) {
		b, _ := json.Marshal(append([]int64{}, taken...))
		if _, err := w.p.DB.Exec(`INSERT INTO services(id,name,url,source,source_ref,archived_at,archived_monitors,created_at) VALUES(?,'App','','manual','',?,?,0)`, id, archivedAt, string(b)); err != nil {
			t.Fatal(err)
		}
	}
	service(1, at, 13) // the pilot's
	w.pilotArchive(t, "service:1", at)
	service(2, at) // a person's
	w.auditArchive(t, "ana", "service:2")
	service(3, at) // nobody knows
	service(4, at) // the pilot's, then unarchived and archived again by a person
	w.pilotArchive(t, "service:4", at)
	w.auditArchive(t, "ana", "service:4")
	service(5, at) // archived again since the pilot did, with no audit entry
	w.pilotArchive(t, "service:5", at-1000)
	service(6, at) // the pilot's, holding a monitor a person had archived
	w.pilotArchive(t, "service:6", at)
	w.auditArchive(t, "ana", "monitor:61")
	service(7, at, 71, 72) // the pilot's, and a person brought one of its checks back
	w.pilotArchive(t, "service:7", at)
	// A person archived its check while the pilot's proposal waited for them.
	service(8, at)
	w.pilotArchive(t, "service:8", at)
	w.p.DB.Exec(`UPDATE pilot_actions SET created_at=created_at-3600000 WHERE target='service:8'`)
	w.auditArchive(t, "ana", "monitor:81")
	service(9, at, 91) // a person brought its check back and archived it again
	w.pilotArchive(t, "service:9", at)
	w.auditArchive(t, "ana", "monitor:91")
	service(15, at, 151) // a person brought back the check its card shows, which is not the service's
	w.pilotArchive(t, "service:15", at)
	// Purged once, then brought back by undoing the deletion.
	w.pilotArchive(t, "monitor:14", at)
	if _, err := w.p.DB.Exec(`INSERT INTO pilot_actions(action,target,title,mode,state,created_at) VALUES(?,'monitor:14','Delete','auto','done',?)`,
		pilotgate.MonitorsArchive, at+1000); err != nil {
		t.Fatal(err)
	}

	w.pilotArchive(t, "monitor:10", at)
	w.auditArchive(t, "ana", "monitor:11")
	stamp := old.UTC().Format(time.RFC3339Nano)
	before := old.Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	meanwhile := old.Add(-30 * time.Minute).UTC().Format(time.RFC3339Nano)
	later := old.Add(time.Minute).UTC().Format(time.RFC3339Nano)
	w.doer.resp = map[string]string{"GET " + allMonitors: `[
		{"id":10,"name":"a","type":"docker","archivedAt":"` + stamp + `"},
		{"id":11,"name":"b","type":"docker","archivedAt":"` + stamp + `"},
		{"id":12,"name":"c","type":"docker","archivedAt":"` + stamp + `"},
		{"id":13,"name":"d","type":"http","serviceId":1,"archivedAt":"` + stamp + `"},
		{"id":14,"name":"f","type":"docker","archivedAt":"` + stamp + `"},
		{"id":61,"name":"e","type":"http","serviceId":6,"archivedAt":"` + before + `"},
		{"id":71,"name":"g","type":"http","serviceId":7,"archivedAt":"` + stamp + `"},
		{"id":72,"name":"h","type":"http","serviceId":7},
		{"id":81,"name":"i","type":"http","serviceId":8,"archivedAt":"` + meanwhile + `"},
		{"id":91,"name":"j","type":"http","serviceId":9,"archivedAt":"` + later + `"},
		{"id":151,"name":"k","type":"http"}]`,
		"GET /api/v1/containers": `[]`}
	w.p.purgeArchived(context.Background())
	for path, want := range map[string]bool{
		"services/1": true, "services/2": false, "services/3": false, "services/4": false, "services/5": false, "services/6": false,
		"monitors/10": true, "monitors/11": false, "monitors/12": false, "monitors/13": true, "monitors/61": false,
		"services/7": false, "monitors/71": false, "monitors/72": false, "services/8": false, "monitors/81": false,
		"services/9": false, "monitors/91": false, "monitors/14": false,
		"services/15": false, "monitors/151": false,
	} {
		if got := w.doer.called("DELETE /api/v1/" + path); got != want {
			t.Errorf("%s deleted=%v, want %v", path, got, want)
		}
	}
}

// Two machines can run a container with the same name: each keeps its own
// compose, and one that went is forgotten.
func TestComposesAreRememberedPerMachine(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	kept := map[string]bool{"/a/compose.yaml": true}
	running := map[string]ComposeLoc{
		"1:web": {MachineID: 1, Files: []string{"/a/compose.yaml"}},
		"2:web": {MachineID: 2, Files: []string{"/b/compose.yaml"}},
		"2:old": {MachineID: 2, Files: []string{"/b/old.yaml"}},
	}
	w.p.Composes = func() map[string]ComposeLoc { return running }
	w.p.ComposeKept = func(ctx context.Context, loc ComposeLoc) (bool, bool) { return kept[loc.Files[0]], true }
	w.p.LocalMachine = func() int64 { return 1 }
	w.p.rememberComposes(ctx, nil)
	if !w.p.stopped(ctx, monRow{Type: "docker", Target: "web"}) {
		t.Error("the hub's web keeps its compose: stopped")
	}
	if w.p.stopped(ctx, monRow{Type: "docker", Target: "web", MachineID: 2}) {
		t.Error("machine 2's web has no compose left: not stopped")
	}
	running = map[string]ComposeLoc{}
	w.p.rememberComposes(ctx, []monRow{{Type: "docker", Target: "web"}, {Type: "docker", Target: "web", MachineID: 2}})
	if ks := w.p.composeKeys(ctx); len(ks["old"]) != 0 || len(ks["web"]) != 2 {
		t.Errorf("what no monitor watches is forgotten, the rest kept: %v", ks)
	}
}

// A compose split in several files is still there if any of them is, even
// when another can't be looked at.
func TestKeptAnyTriesEveryFile(t *testing.T) {
	exists := func(f string) (bool, error) {
		switch f {
		case "/outside/base.yaml":
			return false, errors.New("fuera de compose.roots")
		case "/srv/app/compose.yaml":
			return true, nil
		}
		return false, nil
	}
	if kept, known := KeptAny([]string{"/outside/base.yaml", "/srv/app/compose.yaml"}, exists); !kept || !known {
		t.Errorf("one file left: kept, got %v %v", kept, known)
	}
	if kept, known := KeptAny([]string{"/outside/base.yaml", "/srv/gone.yaml"}, exists); kept || known {
		t.Errorf("none found, one unreadable: unknown, got %v %v", kept, known)
	}
	if kept, known := KeptAny([]string{"/srv/gone.yaml"}, exists); kept || !known {
		t.Errorf("all gone: deleted, got %v %v", kept, known)
	}
}

// A backlog of old archives (the apps retired at the end of November reach
// their 30 days together) must not use up the hourly limit: the restart an
// alert needs comes after, and still runs.
func TestPurgeBacklogDoesNotStarveTheHourlyLimit(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	for i := int64(1); i <= 15; i++ {
		w.archivedService(t, i, "media/app"+id64s(i))
	}
	w.doer.resp = map[string]string{"GET " + allMonitors: `[]`, "GET /api/v1/containers": `[]`}
	w.p.purgeArchived(ctx)
	var purged int
	w.p.DB.QueryRow(`SELECT count(*) FROM pilot_actions WHERE state='done' AND params IS NULL`).Scan(&purged)
	if purged != purgePerHour {
		t.Fatalf("one hour purges %d, want its own budget %d", purged, purgePerHour)
	}
	if d := w.p.Decide(ctx, req("restart")); d.Mode != pilotgate.Auto {
		t.Fatalf("after purging, an action still runs within the hourly limit: %+v", d)
	}
}

func id64s(i int64) string { return string(rune('a' + i)) }

// Actions are listed by the time they last moved (verified, applied, created)
// and paged by a cursor on that order, so an old action verified just now comes
// first and a page does not skip or repeat rows.
func TestListBeforePagesByActivityTime(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	at := w.now.UnixMilli()
	add := func(target string, created int64, verified any) {
		w.p.DB.Exec(`INSERT INTO pilot_actions(action,target,title,reason,source,mode,state,params,created_at,verified_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			pilotgate.MonitorsArchive, target, "Archive", "", "rule", "auto", "done", `{}`, created, verified)
	}
	add("a", at-5000, nil)
	add("b", at-4000, at) // created early, verified last: newest by activity
	add("c", at-3000, nil)
	add("d", at-2000, nil)
	add("e", at-1000, nil)
	var got []string
	var cursor int64
	for {
		page, err := w.p.ListBefore(ctx, "", "", "", 2, cursor)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range page {
			got = append(got, a.Target)
			cursor = a.ID
		}
		if len(page) < 2 {
			break
		}
	}
	if want := "[b e d c a]"; fmt.Sprint(got) != want {
		t.Fatalf("pages gave %v, want %s", got, want)
	}
}

// A machine that reports more containers than Farranest keeps proves nothing
// about the ones that are not listed: nothing is archived or forgotten.
func TestCutContainerListProvesNothingGone(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.doer.resp = map[string]string{
		"GET /api/v1/services":       `[{"id":1,"name":"App","source":"docker","sourceRef":"media/app"}]`,
		"GET /api/v1/monitors?all=1": `[]`,
		"GET " + allMonitors:         `[]`,
		"GET /api/v1/containers":     `[{"id":"1:other","name":"other"}]`,
		"GET /api/v1/machines":       `[{"id":1,"truncated":["containers"]}]`,
		"DELETE /api/v1/services/2":  `{}`,
	}
	w.p.putState(ctx, "missing:1", w.now.Add(-GoneAfter-time.Hour).Format(time.RFC3339))
	w.archivedService(t, 2, "media/hidden")
	if got := w.p.detectGone(ctx); len(got) != 0 {
		t.Fatalf("archives with a cut list: %+v", got)
	}
	w.p.purgeArchived(ctx)
	if !w.discovered(t, "media/hidden") {
		t.Fatal("the tray forgot a container that may still run")
	}
	w.doer.resp["GET /api/v1/machines"] = `[{"id":1}]`
	if got := w.p.detectGone(ctx); len(got) != 1 {
		t.Fatalf("with the whole list it is gone: %+v", got)
	}
}

// The days a paused monitor's container has been missing start again when it
// comes back.
func TestPausedMissingStartsAgain(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	with, without := `[{"id":"1:other","name":"other"},{"id":"1:app","name":"app"}]`, `[{"id":"1:other","name":"other"}]`
	mons := `[{"id":5,"name":"App","type":"docker","target":"app","paused":true,"status":"paused"}]`
	w.doer.resp = map[string]string{
		"GET /api/v1/services":       `[]`,
		"GET /api/v1/monitors?all=1": mons,
		"GET " + allMonitors:         mons,
		"GET /api/v1/machines":       `[{"id":1}]`,
	}
	look := func(containers string) int {
		w.doer.resp["GET /api/v1/containers"] = containers
		return len(w.p.detectGone(ctx))
	}
	look(without)
	w.now = w.now.Add(time.Hour)
	look(with)
	w.now = w.now.Add(GoneAfter + 24*time.Hour)
	if n := look(without); n != 0 {
		t.Fatalf("it has just gone and %d are archived", n)
	}
	w.now = w.now.Add(GoneAfter + time.Hour)
	if n := look(without); n != 1 {
		t.Fatalf("it has been gone long enough: %d", n)
	}
}
