package diagrams

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/farravid/farranest/internal/homelab"
)

func demoGraph(t *testing.T) *homelab.Graph {
	t.Helper()
	b, err := os.ReadFile("testdata/demo-graph.json")
	if err != nil {
		t.Fatal(err)
	}
	var g homelab.Graph
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return &g
}

// TestDump writes the demo's diagrams to $DIAGRAMS_DUMP, to look at them
// with archify while working on the layout.
func TestDump(t *testing.T) {
	dir := os.Getenv("DIAGRAMS_DUMP")
	if dir == "" {
		t.Skip("set DIAGRAMS_DUMP")
	}
	lang := os.Getenv("DIAGRAMS_LANG")
	if lang == "" {
		lang = "en"
	}
	for _, s := range Build(From(demoGraph(t)), lang, testBrands) {
		os.WriteFile(filepath.Join(dir, s.Name+"."+s.Type+".json"), s.IR, 0o644)
		if s.Story != nil {
			os.WriteFile(filepath.Join(dir, s.Name+".story.json"), s.Story, 0o644)
		}
	}
}

// testBrands are some of archify 3.4.0's brand ids.
var testBrands = []string{"docker", "grafana", "prometheus", "postgresql", "mysql", "mariadb", "mongodb", "redis", "ollama", "influxdb", "github", "gitlab", "wordpress", "node-js"}
