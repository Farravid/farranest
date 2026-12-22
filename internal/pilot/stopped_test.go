package pilot

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/pilotgate"
)

// archivedService puts a service archived long ago, with its tray row.
func (w *world) archivedService(t *testing.T, id int64, ref string) {
	t.Helper()
	at := w.now.Add(-ArchivedKeep - time.Hour).UnixMilli()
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
	w.p.DB.Exec(`INSERT INTO pilot_actions(action,target,title,reason,source,mode,state,params,created_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		pilotgate.MonitorsArchive, "service:1", "Archive", "", "rule", "auto", "done", `{"serviceId":1,"name":"App","ref":"media/app"}`, w.now.Add(-ArchivedKeep-2*time.Hour).UnixMilli())
	w.p.DB.Exec(`INSERT INTO audit(at,actor,actor_kind,action,target,summary) VALUES(?,?,?,?,?,?)`, w.now.UnixMilli(), "system", "system", "service.archive", "service:1", "")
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
	list, _ := w.p.List(ctx, "done", pilotgate.MonitorsArchive, "", 100)
	if len(list) != purgePerHour {
		t.Fatalf("one hour purges %d, want its own budget %d", len(list), purgePerHour)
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
