package updates

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/upd"
)

// Farranest died while it swapped a container in place. The app may be down,
// even missing from the list: the next start leaves it up, or says so.
func TestResumeInPlaceRecoversTheApp(t *testing.T) {
	up := func(w *world) {
		w.targets["1:web"] = &Target{ID: "1:web", Name: "web", Local: true, Image: "acme/web:latest", State: "running", Digests: []string{"docker.io/acme/web@sha256:old"}}
	}
	refused := true
	for name, c := range map[string]struct {
		missing   bool
		recover   func(w *world) (upd.Recovery, error)
		want, why string
		calls     string
	}{
		"the old one was down":     {false, func(w *world) (upd.Recovery, error) { up(w); return upd.Recovery{Restored: true}, nil }, RReverted, "previous image was restored", "recover web"},
		"no container by its name": {true, func(w *world) (upd.Recovery, error) { up(w); return upd.Recovery{Restored: true}, nil }, RReverted, "previous image was restored", "recover web"},
		"the new one is up":        {true, func(w *world) (upd.Recovery, error) { up(w); return upd.Recovery{NewID: "n", OldImageID: "o"}, nil }, RSucceeded, "", "recover web"},
		"nothing had changed":      {false, func(w *world) (upd.Recovery, error) { up(w); return upd.Recovery{}, nil }, RFailed, "before changing anything", "recover web"},
		"it can't be told":         {true, func(w *world) (upd.Recovery, error) { return upd.Recovery{}, errors.New("two copies") }, RRevertFailed, "two copies", "recover web"},
		"Docker is not up yet": {false, func(w *world) (upd.Recovery, error) {
			if refused {
				refused = false
				return upd.Recovery{}, errors.New("dial tcp: connection refused")
			}
			up(w)
			return upd.Recovery{Restored: true}, nil
		}, RReverted, "previous image was restored", "recover web,recover web"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			w.add(Target{ID: "1:web", Name: "web", Local: true, Image: "acme/web:latest", Digests: []string{"docker.io/acme/web@sha256:old"}})
			w.recover = func() (upd.Recovery, error) { return c.recover(w) }
			m, _ := setup(t, w, nil)
			m.DefaultAuto = "none"
			ctx := context.Background()
			m.Check(ctx)
			run := &Run{ContainerID: "1:web", Name: "web", From: Version{Tag: "latest", Digest: "sha256:old"}, To: Version{Tag: "latest", Digest: "sha256:fresh"},
				Mode: "inplace", ChangeKind: "digest", State: RApplying, StartedAt: time.Now(),
				Steps: []Step{{Name: "pull", Status: "ok"}, {Name: "recreate", Status: "running"}, {Name: "verify", Status: "pending"}, {Name: "notify", Status: "pending"}}}
			if err := m.saveRun(ctx, run); err != nil {
				t.Fatal(err)
			}
			w.mu.Lock()
			w.targets["1:web"].State = "exited"
			if c.missing {
				delete(w.targets, "1:web")
			}
			w.mu.Unlock()
			m.enqueue(run.ID)
			got := waitRun(t, m, run.ID)
			waitIdle(t, m)
			w.mu.Lock()
			defer w.mu.Unlock()
			if got.State != c.want || strings.Join(w.inplace, ",") != c.calls || c.why != "" && !strings.Contains(*got.Diagnosis, c.why) || len(w.notified) != 1 {
				t.Fatalf("calls %v, notices %d: %+v", w.inplace, len(w.notified), got)
			}
		})
	}
}

// Farranest restarts during a download: nothing changed and the version is
// not to blame, so it is said once and tried again.
func TestRestartDuringADownloadIsTriedAgain(t *testing.T) {
	w := newWorld()
	w.digests["acme/web:latest"] = "sha256:new"
	w.add(Target{ID: "1:web", Name: "web", Local: true, Image: "acme/web:latest", Digests: []string{"docker.io/acme/web@sha256:old"}})
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	m.mu.Lock()
	base := m.base
	ctx, stop := context.WithCancel(base)
	defer stop()
	m.base = ctx
	m.mu.Unlock()
	w.onPull = func(ctx context.Context) error { stop(); return ctx.Err() }
	m.Check(base)
	waitIdle(t, m)
	run := mustRuns(t, m)[0]
	w.onPull = nil
	m.mu.Lock()
	m.base = base
	m.mu.Unlock()
	m.enqueue(run.ID)
	got := waitRun(t, m, run.ID)
	waitIdle(t, m)
	w.mu.Lock()
	n := len(w.notified)
	w.mu.Unlock()
	if it := m.cached("1:web"); !got.Transient || n != 1 || it.State != StScheduled {
		t.Fatalf("%d notices, %s: %+v", n, it.State, got)
	}
}

// Git may have the commit already: that is not «before changing anything»,
// and trying again could make it twice.
func TestRestartBeforeAChangeIsKnown(t *testing.T) {
	for name, c := range map[string]struct {
		mode, step, status string
		transient          bool
		why                string
	}{
		"during the commit":            {"commit", "commit", "running", false, "Look at the repository"},
		"during the pull request":      {"pr", "pr", "running", false, "Look at the repository"},
		"before the commit":            {"commit", "commit", "pending", true, "before changing anything"},
		"looking for the compose file": {"compose", "compose", "running", true, "before changing anything"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			w.add(gitTarget("1:app", "acme/app:1.2.3"))
			m, _ := setup(t, w, nil)
			m.DefaultAuto = "none"
			ctx := context.Background()
			m.Check(ctx)
			run := &Run{ContainerID: "1:app", Name: "app", From: Version{Tag: "1.2.3"}, To: Version{Tag: "1.2.4"}, Mode: c.mode, State: RApplying, StartedAt: time.Now(),
				Steps: []Step{{Name: c.step, Status: c.status}, {Name: "notify", Status: "pending"}}}
			if err := m.saveRun(ctx, run); err != nil {
				t.Fatal(err)
			}
			m.enqueue(run.ID)
			got := waitRun(t, m, run.ID)
			if got.State != RFailed || got.Transient != c.transient || !strings.Contains(*got.Diagnosis, c.why) {
				t.Fatalf("%+v: %s", got, *got.Diagnosis)
			}
		})
	}
}

// Farranest died while it put the previous container back. The next start ends
// that, and never takes the previous version for the new one that went well.
func TestResumeInPlaceGoesOnGoingBack(t *testing.T) {
	for name, c := range map[string]struct {
		missing   bool
		rec       upd.Recovery
		err       error
		want, why string
		calls     string
	}{
		"between the two renames":  {missing: true, rec: upd.Recovery{Restored: true, Image: "sha256:old"}, want: RReverted, why: "previous image was restored", calls: "recover web"},
		"the old one was up":       {rec: upd.Recovery{Image: "sha256:old"}, want: RReverted, why: "previous image was restored", calls: "recover web"},
		"the new one was still up": {rec: upd.Recovery{NewID: "n", OldImageID: "sha256:old", Image: "sha256:new"}, want: RReverted, why: "previous image was restored", calls: "recover web,rollback web"},
		"it can't be told":         {missing: true, err: errors.New("two copies"), want: RRevertFailed, why: "two copies", calls: "recover web"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			w.add(Target{ID: "1:web", Name: "web", Local: true, Image: "acme/web:latest", Digests: []string{"docker.io/acme/web@sha256:old"}})
			w.recover = func() (upd.Recovery, error) { return c.rec, c.err }
			m, _ := setup(t, w, nil)
			m.DefaultAuto = "none"
			ctx := context.Background()
			m.Check(ctx)
			run := &Run{ContainerID: "1:web", Name: "web", From: Version{Tag: "latest", Digest: "sha256:old"}, To: Version{Tag: "latest", Digest: "sha256:fresh"},
				Mode: "inplace", ChangeKind: "digest", State: RVerifying, StartedAt: time.Now(), NewID: "n", OldImageID: "sha256:old",
				Steps: []Step{{Name: "pull", Status: "ok"}, {Name: "recreate", Status: "ok"}, {Name: "verify", Status: "failed"}, {Name: "revert", Status: "running"}, {Name: "notify", Status: "pending"}}}
			if err := m.saveRun(ctx, run); err != nil {
				t.Fatal(err)
			}
			if c.missing {
				w.mu.Lock()
				delete(w.targets, "1:web")
				w.mu.Unlock()
			}
			m.enqueue(run.ID)
			got := waitRun(t, m, run.ID)
			waitIdle(t, m)
			w.mu.Lock()
			defer w.mu.Unlock()
			if got.State != c.want || strings.Join(w.inplace, ",") != c.calls || got.Diagnosis == nil || !strings.Contains(*got.Diagnosis, c.why) || len(w.notified) != 1 {
				t.Fatalf("calls %v, notices %d: %+v", w.inplace, len(w.notified), got)
			}
		})
	}
}
