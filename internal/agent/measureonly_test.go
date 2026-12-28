package agent

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
)

func TestWindowsAgentOnlyMeasures(t *testing.T) {
	cfg := &Config{StateDir: t.TempDir(), Interval: 30, Power: "auto"}
	yes := true
	cfg.Tasks.Enabled, cfg.Checks.Enabled, cfg.Allow.Look, cfg.Allow.Edit, cfg.Allow.Commands = true, true, &yes, true, true
	cfg.Units.Restartable = []string{"plex.service"}
	cfg.Docker.Endpoint, cfg.Docker.Actions = "tcp://127.0.0.1:1", "tcp://127.0.0.1:1"
	st, err := LoadState(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	a := newFor("windows", cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)), "1")
	if f := a.inventory().Features; len(f) != 0 {
		t.Fatalf("features announced: %v", f)
	}
	if a.Docker != nil || a.Ops != nil {
		t.Fatal("Docker is wired")
	}
	for name := range agentproto.Commands {
		var got []agentproto.Message
		a.Handle(context.Background(), agentproto.Message{Type: "cmd", ID: "1", Name: name}, func(m agentproto.Message) { got = append(got, m) })
		if len(got) != 1 || !strings.Contains(got[0].Error, "only measures") {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
