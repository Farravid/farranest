package diagrams

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/homelab"
	"github.com/farravid/farranest/internal/perfiles"
)

const againMark = "YOUR PREVIOUS ANSWER"

// A model that decides nothing needs to change and says so in a paragraph,
// without the JSON, gets one more call for that answer as the JSON.
func TestAIPassAsksAgainForTheJSON(t *testing.T) {
	model := &fakeModel{}
	model.reply = func(c perfiles.Call, n int) string {
		if !strings.Contains(c.User, againMark) {
			return "Nothing needs to change: the diagrams already match the facts."
		}
		return `{"diagrams": [], "deleted": [], "summary": "Nothing changes."}`
	}
	s, _ := newService(t, demoGraph(t), model)
	ctx := context.Background()
	if err := s.Regenerate(ctx, Options{Scope: "changed"}); err != nil {
		t.Fatal(err)
	}
	if got := model.modes(); fmt.Sprint(got) != "[regenerate regenerate]" {
		t.Fatalf("calls %v", got)
	}
	again := model.calls[1]
	if !strings.Contains(again.User, model.calls[0].User) || !strings.Contains(again.User, `<<<untrusted_data origin="your previous answer">>>`) ||
		!strings.Contains(again.User, "Nothing needs to change: the diagrams already match") || !strings.HasSuffix(again.Subject, "(JSON again)") {
		t.Fatalf("the second call does not carry the message and the previous answer: %q", again.Subject)
	}
	ds, _ := s.Store.List(ctx)
	if len(ds) != 2 || ds[0].By != "rules" {
		t.Fatalf("the rules' new diagrams should be kept: %+v", ds)
	}
	if st := s.Store.State(ctx); st.Last.Error != "" || st.Last.Tokens != 200 || st.Last.Summary != "Nothing changes." {
		t.Fatalf("run %+v", st.Last)
	}
}

// Once only: a second answer without the JSON fails the run, and the
// diagrams in force stay.
func TestAIPassGivesUpAfterOneMoreCall(t *testing.T) {
	model := &fakeModel{}
	model.reply = func(perfiles.Call, int) string { return "I looked and everything is fine." }
	s, _ := newService(t, demoGraph(t), model)
	ctx := context.Background()
	err := s.Regenerate(ctx, Options{Scope: "changed"})
	if err == nil || !strings.Contains(err.Error(), "not the JSON") {
		t.Fatalf("err %v", err)
	}
	if got := model.modes(); fmt.Sprint(got) != "[regenerate regenerate]" {
		t.Fatalf("calls %v", got)
	}
	// Nothing was drawn before, so the rules' diagrams stand in.
	ds, _ := s.Store.List(ctx)
	if len(ds) == 0 {
		t.Fatal("nothing stored")
	}
	for _, d := range ds {
		if d.By != "rules" {
			t.Fatalf("stored %+v", d)
		}
	}
}

// Repair and review get the same second call.
func TestRepairAndReviewAskAgainForTheJSON(t *testing.T) {
	f := From(demoGraph(t))
	model := &fakeModel{}
	base := deliver(t, "", "")
	model.reply = func(c perfiles.Call, n int) string {
		switch {
		case c.Mode == "repair" && !strings.Contains(c.User, againMark):
			return "The enum is wrong; I would change the type of that node."
		case c.Mode == "repair":
			return `{"ir": ` + string(Build(f, "en", nil)[0].IR) + `}`
		case c.Mode == "review" && !strings.Contains(c.User, againMark):
			return "It reads well, no change."
		case c.Mode == "review":
			return `{"ok": true, "notes": "reads well"}`
		}
		return base(c, n)
	}
	s, r := newService(t, demoGraph(t), model)
	r.refuse["overview"] = 1
	if err := s.Regenerate(context.Background(), Options{Scope: "changed"}); err != nil {
		t.Fatal(err)
	}
	if got := model.modes(); fmt.Sprint(got) != "[regenerate repair repair review review review review]" {
		t.Fatalf("calls %v", got)
	}
}

func TestFactsCarryUsesAndJobs(t *testing.T) {
	f := mutate(t, func(g *homelab.Graph) {
		label := "REDIS_HOSTNAME"
		g.Edges = append(g.Edges, homelab.Edge{ID: "references:x", Kind: "references", From: "ctr:1:immich-server", To: "ctr:1:immich-redis", Label: &label})
	})
	m, _ := f.Machine("atlas")
	for _, c := range m.Containers {
		if c.Name == "immich-server" && fmt.Sprint(c.Uses) != "[immich-redis (REDIS_HOSTNAME)]" {
			t.Fatalf("uses %v", c.Uses)
		}
	}
	before := f.Fingerprint()
	f.AddJobs([]Job{
		{Machine: "atlas", Name: "Photos to the cloud", Kind: "backup", Tool: "restic", Schedule: "*-*-* 03:00:00",
			Paths: []string{"/srv/photos"}, To: "rclone:offsite:photos", Keep: "7 daily"},
		{Machine: "atlas", Name: "apt upgrade", Kind: "update"},
		{Machine: "ghost", Name: "Gone", Kind: "task"},
	}, []BackupStore{{Machine: "tower", Kind: "pbs", Name: "main", Keeps: []string{"vm/101", "host/atlas"}}})
	if len(f.Jobs) != 1 || f.Jobs[0].Machine != "atlas" || len(f.Stores) != 1 || f.Stores[0].Machine != "tower" {
		t.Fatalf("jobs %+v stores %+v", f.Jobs, f.Stores)
	}
	if f.Fingerprint() == before || !contains(f.Lines(), "atlas|job|Photos to the cloud|backup|restic|*-*-* 03:00:00|to=rclone:offsite:photos|paths=/srv/photos|keep=7 daily") {
		t.Fatalf("lines %v", f.Lines())
	}
}

// A change of jobs touches the agent's diagram that draws them, and no
// diagram of the rules.
func TestAffectedByJobs(t *testing.T) {
	withJobs := func(schedule string) Facts {
		f := From(demoGraph(t))
		f.AddJobs([]Job{{Machine: "atlas", Name: "Photos to the cloud", Kind: "backup", Schedule: schedule}}, nil)
		return f
	}
	base := withJobs("03:00")
	specs := map[string]Spec{}
	cur := map[string]Diagram{}
	for _, sp := range Build(base, "en", nil) {
		specs[sp.Name] = sp
		cur[sp.Name] = Diagram{Name: sp.Name, Type: sp.Type, IR: string(sp.IR)}
	}
	cur["flow-backups"] = Diagram{Name: "flow-backups", Type: "dataflow", IR: `{"diagram_type":"dataflow","meta":{},"nodes":[{"id":"p","label":"Photos to the cloud"}]}`}
	got := Affected(withJobs("04:00"), &base, false, specs, cur)
	if len(got) != 1 || got["flow-backups"] == "" {
		t.Fatalf("affected %v", got)
	}
}

const flowBackups = `{"name":"flow-backups","type":"dataflow","ir":{"schema_version":1,"diagram_type":"dataflow","meta":{"title":"Copies","parentHref":"overview.html"},"nodes":[{"id":"a","label":"atlas"}]}}`

// An analysis (scope all, or the weekly pass) tells the model it may add
// topic diagrams and how many fit, sends the references of their types, and
// keeps a topic diagram that passes.
func TestAnalysisAddsTopicDiagrams(t *testing.T) {
	model := &fakeModel{}
	model.reply = deliver(t, "", flowBackups)
	s, r := newService(t, demoGraph(t), model)
	ctx := context.Background()
	if err := s.Regenerate(ctx, Options{Scope: "all"}); err != nil {
		t.Fatal(err)
	}
	msg := model.calls[0].User
	if !strings.Contains(msg, "ANALYSIS") || !strings.Contains(msg, "Room for new diagrams: 8 (at most 10 in all)") {
		t.Fatalf("the message does not ask for an analysis")
	}
	if got := fmt.Sprint(r.refTypes()); got != "[architecture dataflow sequence]" {
		t.Fatalf("references %s", got)
	}
	ds, _ := s.Store.List(ctx)
	if len(ds) != 3 || ds[2].Name != "flow-backups" || ds[2].By != "ai" {
		t.Fatalf("stored %+v", ds)
	}
	if st := s.Store.State(ctx); st.LastAnalysis.IsZero() {
		t.Fatalf("the analysis is not recorded")
	}
	// What changed, after that, is no analysis.
	g := s.Graph()
	for i := range g.Nodes {
		if g.Nodes[i].ID == "ctr:1:grafana" {
			g.Nodes[i].Props["ports"] = []string{"3999/tcp"}
		}
	}
	model.reply = func(perfiles.Call, int) string { return `{"diagrams": [], "deleted": [], "summary": "No change."}` }
	n := len(model.calls)
	if err := s.Regenerate(ctx, Options{Scope: "changed"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(model.calls[n].User, "ANALYSIS") {
		t.Fatalf("a regeneration of what changed is not an analysis")
	}
}

// With the AI on and nothing changed, the agent looks at the whole homelab
// once a week.
func TestWeeklyAnalysis(t *testing.T) {
	model := &fakeModel{}
	model.reply = func(perfiles.Call, int) string { return `{"diagrams": [], "deleted": [], "summary": "No change."}` }
	s, _ := newService(t, demoGraph(t), model)
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	s.Step(ctx) // first generation
	if len(model.calls) != 1 {
		t.Fatalf("calls %v", model.modes())
	}
	now = now.Add(3 * 24 * time.Hour)
	s.Step(ctx)
	if len(model.calls) != 1 {
		t.Fatalf("an analysis before the week: %v", model.modes())
	}
	now = now.Add(5 * 24 * time.Hour)
	s.Step(ctx)
	if len(model.calls) != 2 || !strings.Contains(model.calls[1].User, "ANALYSIS") {
		t.Fatalf("no weekly analysis: %v", model.modes())
	}
	s.Step(ctx)
	if len(model.calls) != 2 {
		t.Fatalf("the analysis ran twice")
	}
}
