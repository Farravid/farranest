package mcp

import (
	"testing"

	"github.com/farravid/farranest/internal/caller"
)

func TestHomelabToolsForReadKey(t *testing.T) {
	s := &Server{}
	got := map[string]bool{}
	for _, ti := range s.ToolsFor(caller.Caller{Kind: "apikey", Scopes: []string{"read"}}) {
		got[ti.Name] = ti.ReadOnly
	}
	for _, name := range []string{"get_homelab_map", "get_homelab_node", "homelab_changes"} {
		if ro, ok := got[name]; !ok || !ro {
			t.Fatalf("%s missing or not read-only for a read key", name)
		}
	}
	tl := find("get_homelab_node")
	if c := tl.Build(args{"nodeId": "lan:192.168.1.0/24"}); c.Path != "/api/v1/homelab/nodes/lan:192.168.1.0%2F24" {
		t.Fatalf("path %s", c.Path)
	}
}
