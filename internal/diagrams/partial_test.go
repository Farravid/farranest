package diagrams

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/homelab"
	"github.com/farravid/farranest/internal/perfiles"
)

// drawnOnce is a service whose agent has drawn the demo's two diagrams, an
// hour before the clock it leaves.
func drawnOnce(t *testing.T) (*Service, *fakeRenderer, *homelab.Graph, map[string]Diagram) {
	t.Helper()
	g := demoGraph(t)
	s, r := newService(t, g, &fakeModel{reply: deliver(t, "", "")})
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	if err := s.Regenerate(context.Background(), Options{Scope: "all"}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	ds, err := s.Store.All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return s, r, g, ds
}

// A diagram archify keeps refusing stays as it was; the others are kept.
func TestAIPassKeepsTheOthersWhenOneFails(t *testing.T) {
	s, r, g, before := drawnOnce(t)
	ctx := context.Background()
	fingerprint := s.Store.State(ctx).Fingerprint
	setPort(g, "3999/tcp")
	r.refuse[Overview] = 1 << 20
	if err := s.Regenerate(ctx, Options{Scope: "all"}); err != nil {
		t.Fatal(err)
	}
	ds, _ := s.Store.All(ctx)
	if !ds[Overview].GeneratedAt.Equal(before[Overview].GeneratedAt) || !ds["machine-atlas"].GeneratedAt.After(before["machine-atlas"].GeneratedAt) {
		t.Fatalf("overview %v, machine %v", ds[Overview].GeneratedAt, ds["machine-atlas"].GeneratedAt)
	}
	st := s.Store.State(ctx)
	want := []Failure{{Name: Overview, Title: ds[Overview].Title, Reason: "refused", Kept: true}}
	// The version kept counts for the coverage.
	if fmt.Sprint(st.Failed) != fmt.Sprint(want) || len(st.Missing) != 0 || st.Last.Error != "" {
		t.Fatalf("failed %+v, missing %v, error %q", st.Failed, st.Missing, st.Last.Error)
	}
	if st.Fingerprint != fingerprint {
		t.Fatal("the AI no longer owes the change")
	}
	// A run that does not go over it leaves it told; one that draws it does not.
	s.Agents = &fakeModel{reply: func(perfiles.Call, int) string { return `{"diagrams":[]}` }}
	if err := s.Regenerate(ctx, Options{Scope: "one", Diagram: "machine-atlas"}); err != nil {
		t.Fatal(err)
	}
	if got := s.Store.State(ctx).Failed; len(got) != 1 {
		t.Fatalf("forgotten: %+v", got)
	}
	s.Agents = &fakeModel{reply: deliver(t, "", "")}
	r.refuse[Overview] = 0
	if err := s.Regenerate(ctx, Options{Scope: "all"}); err != nil {
		t.Fatal(err)
	}
	if st := s.Store.State(ctx); len(st.Failed) != 0 || st.Fingerprint == fingerprint {
		t.Fatalf("still told: %+v", st.Failed)
	}
}

// A new diagram that fails is not added, and no link to it is left.
func TestAIPassLeavesOutANewDiagramThatFails(t *testing.T) {
	f := From(demoGraph(t))
	var doc map[string]any
	json.Unmarshal(Build(f, "en", nil)[0].IR, &doc)
	doc["components"].([]any)[0].(map[string]any)["href"] = "flow-media.html"
	linked, _ := json.Marshal(doc)
	machine := Build(f, "en", nil)[1]
	other := deliver(t, "", "")
	all := fmt.Sprintf(`{"diagrams":[{"name":"overview","type":"architecture","ir":%s},{"name":"machine-atlas","type":"architecture","ir":%s},{"name":"flow-media","type":"architecture","ir":%s}]}`,
		linked, machine.IR, machine.IR)
	model := &fakeModel{reply: func(c perfiles.Call, n int) string {
		if c.Mode == "regenerate" {
			return all
		}
		return other(c, n)
	}}
	s, r := newService(t, demoGraph(t), model)
	r.refuse["flow-media"] = 1 << 20
	ctx := context.Background()
	if err := s.Regenerate(ctx, Options{Scope: "all"}); err != nil {
		t.Fatal(err)
	}
	ds, _ := s.Store.All(ctx)
	if len(ds) != 2 || ds[Overview].By != "ai" || strings.Contains(ds[Overview].IR, "flow-media") {
		t.Fatalf("stored %d, overview by %s: %s", len(ds), ds[Overview].By, ds[Overview].IR)
	}
	if got := s.Store.State(ctx).Failed; len(got) != 1 || got[0].Name != "flow-media" || got[0].Kept {
		t.Fatalf("failed %+v", got)
	}
}

// An app no diagram in force shows is named; the generation stays.
func TestAIPassNamesTheAppAFailureLeavesOut(t *testing.T) {
	s, r, g, before := drawnOnce(t)
	ctx := context.Background()
	mid := int64(1)
	g.Nodes = append(g.Nodes, homelab.Node{ID: "ctr:1:mealie", Kind: "container", Label: "mealie", MachineID: &mid, Props: map[string]any{"image": "mealie:1", "project": "food"}})
	r.refuse["machine-atlas"] = 1 << 20
	if err := s.Regenerate(ctx, Options{Scope: "all"}); err != nil {
		t.Fatal(err)
	}
	ds, _ := s.Store.All(ctx)
	if !ds[Overview].GeneratedAt.After(before[Overview].GeneratedAt) {
		t.Fatal("the diagram that passed was not kept")
	}
	if got := s.Store.State(ctx).Missing; fmt.Sprint(got) != "[mealie]" {
		t.Fatalf("missing %v", got)
	}
}

// With no diagram passing, nothing changes and the run says why.
func TestAIPassWithNoDiagramPassingKeepsEverything(t *testing.T) {
	s, r, g, before := drawnOnce(t)
	ctx := context.Background()
	setPort(g, "3999/tcp")
	r.refuse[Overview], r.refuse["machine-atlas"] = 1<<20, 1<<20
	err := s.Regenerate(ctx, Options{Scope: "all"})
	if err == nil || !strings.Contains(err.Error(), "archify still refuses") {
		t.Fatalf("error %v", err)
	}
	ds, _ := s.Store.All(ctx)
	for n, d := range before {
		if !ds[n].GeneratedAt.Equal(d.GeneratedAt) || ds[n].IR != d.IR {
			t.Fatalf("%s changed", n)
		}
	}
	if st := s.Store.State(ctx); st.Last.Error == "" || len(st.Failed) != 0 {
		t.Fatalf("state %+v", st)
	}
}
