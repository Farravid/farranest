package diagrams

import (
	"slices"
	"testing"

	"github.com/farravid/farranest/internal/homelab"
)

func TestSummarizeDemo(t *testing.T) {
	g := demoGraph(t)
	s := Summarize(g)
	if len(s.Machines) != 2 || s.Machines[0].Name != "atlas" || s.Machines[1].Name != "tower" {
		t.Fatalf("machines: %+v", s.Machines)
	}
	a := s.Machines[0]
	if a.ID != 1 || a.Status != "up" || a.Diagram != "machine-atlas" || a.Containers != 24 || a.Units != 4 {
		t.Fatalf("atlas: %+v", a)
	}
	if a.Services == 0 {
		t.Fatal("atlas runs services")
	}
	var photos *SummaryGroup
	for i, gr := range a.Groups {
		if gr.Label == "photos" {
			photos = &a.Groups[i]
		}
	}
	// Grouped by compose project, as on atlas's diagram.
	if photos == nil || !slices.Contains(photos.Apps, "immich-server") {
		t.Fatalf("photos group: %+v", photos)
	}
	if !slices.Contains(a.Native, "ollama") {
		t.Fatalf("native services: %v", a.Native)
	}
	if tw := s.Machines[1]; tw.Status != "off" || tw.Diagram != "" || len(tw.Groups) != 0 {
		t.Fatalf("tower: %+v", tw)
	}
	if !s.Router || s.Routes == 0 || s.Devices == 0 {
		t.Fatalf("totals: %+v", s)
	}
}

func TestSummarizeProblemsAndEmpty(t *testing.T) {
	if s := Summarize(nil); s.Machines == nil || len(s.Machines) != 0 {
		t.Fatalf("no graph: %+v", s)
	}
	mid := int64(7)
	why := "Exited (1)"
	g := &homelab.Graph{Nodes: []homelab.Node{
		{ID: "machine:7", Kind: "machine", Layer: "machine", Label: "nas", MachineID: &mid, Status: "up"},
		{ID: "ctr:7:wiki", Kind: "container", Layer: "workload", Label: "wiki", MachineID: &mid, Status: "down", StatusText: &why,
			Props: map[string]any{"project": "wiki", "serviceId": float64(3)}},
	}}
	m := Summarize(g).Machines[0]
	if len(m.Problems) != 1 || m.Problems[0] != (Problem{Name: "wiki", Status: "down", Text: why}) || m.Services != 1 {
		t.Fatalf("nas: %+v", m)
	}
}
