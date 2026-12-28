package updates

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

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
