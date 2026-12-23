package demo

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
)

// The demo answers every read: a new one without an answer would look broken there.
func TestDemoAnswersEveryLook(t *testing.T) {
	pid := 7
	a := &agent{units: []agentproto.Unit{{Name: "ollama.service", ActiveState: "active", MainPID: &pid, Ports: []int{11434}}}}
	args := map[string]any{
		"look.logs":  agentproto.LookLogsArgs{Source: "kernel", Lines: 5},
		"look.unit":  agentproto.LookUnitArgs{Unit: "ollama.service"},
		"look.files": agentproto.LookFilesArgs{Container: "web", Compose: []string{"/srv/web/compose.yaml"}},
		"look.file":  agentproto.LookFilesArgs{Container: "web", Compose: []string{"/srv/web/compose.yaml"}, Path: "/srv/web/compose.yaml"},
	}
	for name := range agentproto.Commands {
		// The demo's containers are all on the hub's own host, whose Docker it reads.
		if !strings.HasPrefix(name, "look.") || name == "look.container" {
			continue
		}
		v, err := a.look(name, args[name])
		if b, _ := json.Marshal(v); err != nil || len(b) < 30 {
			t.Errorf("%s: %v %s", name, err, b)
		}
	}
	if _, err := a.look("look.file", agentproto.LookFilesArgs{Compose: []string{"/srv/web/compose.yaml"}, Path: "/etc/hosts"}); err == nil {
		t.Error("a file the app does not declare")
	}
}
