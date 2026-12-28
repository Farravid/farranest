package fleet

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/l10n"
)

// The agent for Windows only measures. The hub says so by itself: it asks the
// agent nothing, connected or not, and whatever features it claims.
func TestWindowsOnlyMeasures(t *testing.T) {
	ctx := context.Background()
	p := answers(nil)
	f, atlas := checkFleet(t, p)
	id, err := f.PutDemoMachine(ctx, DemoMachine{Name: "study", OS: "windows", Approval: "approved", Power: "intermittent"})
	if err != nil {
		t.Fatal(err)
	}
	task := agentproto.TaskDef{Name: "tidy", Title: "Tidy", Kind: "task", Schedule: "manual", Script: "true"}
	repo := RepoInput{Name: "r", MachineID: id, URL: "/srv/r", PasswordFile: "/etc/restic/pass"}
	same := func(when string) {
		t.Helper()
		m, ok := f.Machine(id)
		if !ok || m.Checks != "unsupported" || m.Look != "unsupported" || m.Edit != "unsupported" {
			t.Errorf("%s: checks %q, look %q, edit %q", when, m.Checks, m.Look, m.Edit)
		}
		if _, err := f.LookProcesses(ctx, id); !errors.Is(err, ErrMeasureOnly) {
			t.Errorf("%s: look: %v", when, err)
		}
		for what, err := range map[string]error{
			"check": errors.New(f.probeFrom(ctx, checkCfg(id, "http://127.0.0.1"), noHub(t)).Message),
			"task":  func() error { _, err := f.CreateTask(ctx, id, task, "t"); return err }(),
			"repo": func() error {
				_, err := f.CreateRepo(ctx, repo, "t")
				return err
			}(),
			"init": func() error {
				_, err := f.InitRepo(ctx, InitRepoInput{RepoInput: repo, Saved: true}, "t")
				return err
			}(),
		} {
			if err == nil || !strings.Contains(err.Error(), "Windows") {
				t.Errorf("%s: %s: %v", when, what, err)
			} else if l10n.Translate("es", err.Error()) == err.Error() {
				t.Errorf("no Spanish for %q", err)
			}
		}
	}
	same("off")
	f.attach(ctx, id, p, agentproto.Inventory{OS: "windows", Features: []string{agentproto.FeatureChecks, agentproto.FeatureLook, agentproto.FeatureEdit}})
	same("connected")
	if len(p.asked) != 0 {
		t.Errorf("the agent was asked %v", p.asked)
	}
	if ts, err := f.Tasks(ctx, id); err != nil || len(ts) != 0 {
		t.Errorf("tasks saved: %v, %v", ts, err)
	}
	for _, v := range f.Packages() {
		if v.MachineID == id {
			t.Error("Windows is listed among the system updates")
		}
	}
	if m, _ := f.Machine(atlas); m.Look == "unsupported" {
		t.Error("a Linux machine is taken for Windows")
	}
}
