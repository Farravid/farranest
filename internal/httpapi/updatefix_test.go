package httpapi

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/demo"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/upd"
	"github.com/farravid/farranest/internal/updates"
	"github.com/farravid/farranest/internal/versions"
)

// newFixServer has the demo's containers and updates; the run is the failed
// one of nextcloud, without a proposal yet.
func newFixServer(t *testing.T) (*client, *updates.Manager, updates.Run) {
	t.Helper()
	var m *updates.Manager
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		s.Review = review.New(s.Store.DB, s.Hub)
		f := &fleet.Fleet{DB: s.Store.DB, Hub: s.Hub, Audit: s.Audit, Review: s.Review, Engine: s.Engine, Box: mustBox(), Log: s.Log}
		if err := f.Start(ctx); err != nil {
			t.Fatal(err)
		}
		if err := demo.SeedFleet(ctx, f, time.Now()); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 100 && len(f.Containers(f.LocalID())) == 0; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		s.Fleet = f
		w := demo.NewUpdatesWorld(time.Now())
		m = &updates.Manager{DB: s.Store.DB, Settings: func() settings.Updates { return s.Settings.Get().Updates },
			Inventory: updates.FleetInventory{Fleet: f}, Registry: w, Notes: w, Assessor: w, Fixer: w, Doer: s, Publish: s.Hub.Publish, Review: s.Review,
			GitOps: func() upd.GitOps { return w },
			Infer:  versions.Infer, Select: versions.Select, Classify: versions.Classify,
			AllowedWithoutApproval: versions.AllowedWithoutApproval, Eligible: versions.Eligible, IsDatabase: versions.IsDatabase,
			PollEvery: 50 * time.Millisecond}
		demo.SeedUpdates(ctx, s.Store.DB, f.LocalID(), time.Now())
		s.Updates = m
	})
	c.setup()
	ctx := context.Background()
	c.raw("PUT", "/api/v1/settings/updates", map[string]any{"enabled": true, "checkEveryMinutes": 360, "windows": []any{}, "minAgeDays": 90,
		"verifySeconds": 600, "deployTimeoutSeconds": 900, "defaultMode": "commit", "inPlace": false,
		"git": map[string]any{"url": "", "repos": []any{}}, "registries": []any{}, "releaseNotes": map[string]any{"github": false}})
	m.Check(ctx)
	var nc updates.Run
	runs, _ := m.Runs(ctx, "", 20)
	for _, r := range runs {
		if r.Name == "nextcloud" && r.State == updates.RReverted {
			nc = r
		}
	}
	if nc.ID == 0 || nc.Fix != nil {
		t.Fatalf("seeded nextcloud run: %+v", nc)
	}
	return c, m, nc
}

// The update assistant on the demo world: nextcloud's reverted update gets
// a proposal with masked secrets, read keys can only look, and the PR is a
// new update run.
func TestUpdateFixRoutes(t *testing.T) {
	c, m, nc := newFixServer(t)
	ctx := context.Background()
	fixPath := fmt.Sprintf("/api/v1/updates/runs/%d/fix", nc.ID)

	ro := c.newKey("lector", []string{"read"}, false)
	if st, out := c.bearer(ro, "POST", fixPath, nil); st != 403 || out["required"] != "update" {
		t.Fatalf("read key proposing: %d %v", st, out)
	}
	if st, _ := c.bearer(ro, "GET", fixPath, nil); st != 404 {
		t.Fatalf("no proposal yet: %d", st)
	}

	raw := c.raw("POST", fixPath, nil)
	for _, secret := range []string{"Tromba-Azul-1977", "Farranest-demo-2026", "8f2c1e9a7b3d"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("secret %s in the proposal: %s", secret, raw)
		}
	}
	st, fix := c.bearer(ro, "GET", fixPath, nil)
	if st != 200 || fix["state"] != "proposed" || fix["confidence"] != "medium" || len(fix["files"].([]any)) != 2 {
		t.Fatalf("proposal: %d %v", st, fix)
	}
	if !strings.Contains(raw, `"+","text":"NEXTCLOUD_UPDATE=1"`) || !strings.Contains(raw, "PAPERLESS_SECRET_KEY=‹hidden›") || !strings.Contains(raw, `{"op":"-","text":"    image: nextcloud:32.0.1-apache"},{"op":"+","text":"    image: nextcloud:32.0.2-apache"}`) ||
		!strings.Contains(raw, "image: nextcloud:32.0.2-apache") || !strings.Contains(raw, "start_period: 5m") {
		t.Fatalf("diff: %s", raw)
	}
	fixID := int64(fix["id"].(float64))
	prPath := fmt.Sprintf("/api/v1/updates/fixes/%d/pr", fixID)
	if st, _ := c.bearer(ro, "POST", prPath, nil); st != 403 {
		t.Fatalf("read key opening the PR: %d", st)
	}
	if st, _ := c.bearer(ro, "POST", fmt.Sprintf("/api/v1/updates/fixes/%d/discard", fixID), nil); st != 403 {
		t.Fatalf("read key discarding: %d", st)
	}
	if _, run := c.do("GET", fmt.Sprintf("/api/v1/updates/runs/%d", nc.ID), nil, false); run["fix"].(map[string]any)["state"] != "proposed" {
		t.Fatalf("run.fix: %v", run["fix"])
	}

	tok := c.newKey("hermes", []string{"read", "update"}, false)
	st, out := c.bearer(tok, "POST", prPath, nil)
	if st != 200 || out["state"] != "pr_open" || out["prRunId"] == nil {
		t.Fatalf("open PR: %d %v", st, out)
	}
	prRun := int64(out["prRunId"].(float64))
	deadline := time.Now().Add(5 * time.Second)
	var run updates.Run
	for time.Now().Before(deadline) {
		run, _ = m.Run(ctx, prRun)
		if run.State == updates.RPROpen || run.State == updates.RFailed {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if run.State != updates.RPROpen || run.Mode != "pr" || run.PR == nil || run.Fix == nil || run.Fix.ID != fixID || run.ActorKind != "apikey" {
		t.Fatalf("PR run: %+v", run)
	}
	if st, out := c.bearer(tok, "POST", prPath, nil); st != 409 || out["error"] != "fix_state" {
		t.Fatalf("twice: %d %v", st, out)
	}
	if st, out := c.bearer(tok, "GET", fmt.Sprintf("/api/v1/updates/runs/%d/fix", prRun), nil); st != 200 || out["pr"] == nil {
		t.Fatalf("fix from its PR run: %d %v", st, out)
	}
}
