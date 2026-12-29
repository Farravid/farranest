package updates

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/settings"
)

// Updates of different compose projects run side by side (up to
// maxParallel); the same project waits its turn, and so does anything while a
// container that lends its network to others is being updated.
func TestPickRunnable(t *testing.T) {
	keys := map[int64]string{1: "1:ha", 2: "1:jellyfin", 3: "1:ha", 4: "1:*", 7: "2:music", 5: "1:immich", 6: "1:nextcloud"}
	for _, tc := range []struct {
		name    string
		queue   []int64
		running map[int64]string
		want    int64
	}{
		{"idle: first in line", []int64{1, 2}, nil, 1},
		{"another project runs alongside", []int64{2}, map[int64]string{1: "1:ha"}, 2},
		{"same project waits", []int64{3}, map[int64]string{1: "1:ha"}, 0},
		{"a later project overtakes a blocked one", []int64{3, 2}, map[int64]string{1: "1:ha"}, 2},
		{"cap reached", []int64{6}, map[int64]string{1: "1:ha", 2: "1:jellyfin", 5: "1:immich"}, 0},
		{"exclusive waits for the rest", []int64{4}, map[int64]string{1: "1:ha"}, 0},
		{"nothing overtakes a waiting exclusive", []int64{4, 2}, map[int64]string{1: "1:ha"}, 0},
		{"exclusive alone", []int64{4, 2}, nil, 4},
		{"nothing alongside an exclusive", []int64{2}, map[int64]string{4: "1:*"}, 0},
		{"another machine does not wait for an exclusive", []int64{4, 2, 7}, map[int64]string{1: "1:ha"}, 7},
		{"nor does an exclusive wait for another machine", []int64{4}, map[int64]string{7: "2:music"}, 4},
	} {
		if got, _ := pickRunnable(tc.queue, keys, tc.running); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestGroupKey(t *testing.T) {
	for _, tc := range []struct {
		t    Target
		want string
	}{
		{Target{ID: "1:homeassistant", MachineID: 1, Labels: map[string]string{"com.docker.compose.project": "homeassistant"}}, "1:homeassistant"},
		{Target{ID: "1:immich-server", MachineID: 1, Labels: map[string]string{"com.docker.compose.project": "immich"}}, "1:immich"},
		{Target{ID: "4:immich-server", MachineID: 4, Labels: map[string]string{"com.docker.compose.project": "immich"}}, "4:immich"},
		{Target{ID: "1:suelto", MachineID: 1}, "1:suelto"},
		{Target{ID: "1:gluetun", MachineID: 1, Labels: map[string]string{"com.docker.compose.project": "media"}, NetworkFor: []string{"qbittorrent"}}, "1:*"},
	} {
		if got := groupKey(tc.t); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.t.ID, got, tc.want)
		}
	}
}

// Inside the window only what can run now is started: a queued run would
// start whenever its turn came, after 06:00. The rest waits for the next pass.
func TestAutoApplyStartsOnlyWhatCanRunNow(t *testing.T) {
	w := newWorld()
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		w.add(gitTarget("1:"+n, "acme/app:1.2.3"))
	}
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	m.Check(context.Background())
	rs, _ := m.Runs(context.Background(), "", 50)
	if len(rs) != maxParallel {
		t.Fatalf("%d runs started, want %d", len(rs), maxParallel)
	}
	for !m.Idle() {
		time.Sleep(5 * time.Millisecond)
	}
}

// Two callers that both find no active run (the check and the window loop,
// or a person and the loop) start one run, not two.
func TestConcurrentApplyStartsOneRun(t *testing.T) {
	w := newWorld()
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	m.DefaultAuto = "none" // nothing starts alone
	ctx := context.Background()
	m.Check(ctx)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.Apply(ctx, "1:app", "", Actor{Name: "sam", Kind: "user"}, true)
		}()
	}
	wg.Wait()
	if rs, _ := m.Runs(ctx, "", 50); len(rs) != 1 {
		t.Fatalf("%d runs for one container", len(rs))
	}
	for !m.Idle() {
		time.Sleep(5 * time.Millisecond)
	}
}

// A run asked for while it runs (watchPRs re-queued a parked PR and a person
// merged it meanwhile) ran once with the old view and stayed parked.
func TestEnqueueWhileRunningRunsAgain(t *testing.T) {
	m := &Manager{}
	m.init()
	m.running[7] = "g"
	m.enqueue(7)
	if len(m.queue) != 0 {
		t.Fatalf("queued twice while running: %v", m.queue)
	}
	m.ended(7)
	if len(m.queue) != 1 || m.queue[0] != 7 {
		t.Fatalf("not queued again after it ended: %v", m.queue)
	}
	m.queue = nil
	m.running[7] = "g"
	m.ended(7)
	if len(m.queue) != 0 {
		t.Fatalf("queued again without being asked: %v", m.queue)
	}
}

// A change of an app's files and the updates of its project take turns.
func TestHoldTakesTurnsWithUpdates(t *testing.T) {
	m := &Manager{}
	release, ok := m.Hold("1:home")
	if !ok {
		t.Fatal("nobody has it")
	}
	for _, k := range []string{"1:home", "1:*"} {
		if _, ok := m.Hold(k); ok {
			t.Errorf("%s: two at once", k)
		}
	}
	keys := map[int64]string{1: "1:home", 2: "1:*", 3: "1:other"}
	for id, want := range map[int64]int64{1: 0, 2: 0, 3: 3} {
		if got, _ := pickRunnable([]int64{id}, keys, m.running); got != want {
			t.Errorf("an update of %s: %d", keys[id], got)
		}
	}
	other, ok := m.Hold("1:other")
	if !ok {
		t.Fatal("another project waits")
	}
	other()
	release()
	m.running[7] = "1:home"
	if _, ok := m.Hold("1:home"); ok {
		t.Error("during an update")
	}
	delete(m.running, 7)
	if release, ok = m.Hold("1:*"); !ok {
		t.Fatal("not given back")
	}
	if _, ok := m.Hold("1:other"); ok {
		t.Error("while a network is made again")
	}
	release()
	if !m.Idle() {
		t.Error("something is left")
	}
}

// After a restart, the list may not have the app yet: its run still counts as
// part of its compose project.
func TestRunOfAMissingContainerKeepsItsGroup(t *testing.T) {
	app := composeTarget("app", "acme/app:1.2.3")
	app.Labels["com.docker.compose.project"] = "media"
	m, h := setupHost(t, app)
	ctx := context.Background()
	m.Check(ctx)
	run := runsOf(t, m, 1)[0]
	waitIdle(t, m)
	want := m.keyFor(ctx, run.ID)
	h.mu.Lock()
	db := *h.targets["1:app"]
	db.ID, db.Name = "1:db", "db"
	delete(h.targets, "1:app")
	h.mu.Unlock()
	got := m.keyFor(ctx, run.ID)
	if got != want || !overlap(got, groupKey(db)) {
		t.Fatalf("group %q without the container, %q with it; its database is in %q", got, want, groupKey(db))
	}
}
