package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/exam"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/uptime"
)

// systemCase is a machine's update task, before its next run or after the last.
type systemCase struct {
	exam.Case `yaml:",inline"`
	Machine   string `yaml:"machine"`
	Job       string `yaml:"job"`
	Kernel    string `yaml:"kernel"`
	Pending   []struct {
		Name   string `yaml:"name"`
		From   string `yaml:"from"`
		To     string `yaml:"to"`
		Origin string `yaml:"origin"`
	} `yaml:"pending"`
	Result   string   `yaml:"result"`
	Message  string   `yaml:"message"`
	Apt      []string `yaml:"apt"` // what apt upgraded during the run
	AptError string   `yaml:"aptError"`
	Fell     []string `yaml:"fell"` // "monitor: message", during the run
	Already  []string `yaml:"already"`
}

func reviewSystem(t *testing.T, c *systemCase, phase string, a perfiles.Runner) string {
	f, clk := newFleet(t)
	ctx := context.Background()
	now := clk.now()
	id, err := f.PutDemoMachine(ctx, DemoMachine{Name: c.Machine, OS: "linux", Power: "always", Approval: "approved", Fingerprint: "x", LastSeen: now})
	if err != nil {
		t.Fatal(err)
	}
	f.AttachPeer(ctx, id, nil)
	f.Ingest(ctx, id, metricsAt(now, 10))
	pk := agentproto.PackagesReport{Manager: "apt"}
	pk.Kernel.Running, pk.Kernel.Newest = c.Kernel, c.Kernel
	for _, p := range c.Pending {
		pk.Pending = append(pk.Pending, agentproto.PendingPkg{Name: p.Name, From: p.From, To: p.To, Origin: p.Origin})
	}
	start := now.Add(-time.Hour)
	job := agentproto.Job{ID: "systemd:system-upgrade.service", Kind: "update", Source: "systemd", Title: c.Job, Unit: "system-upgrade.service"}
	if phase == "before" {
		job.Next = now.Add(time.Hour).UnixMilli()
	} else {
		job.Next = now.Add(7 * 24 * time.Hour).UnixMilli()
		job.Runs = []agentproto.JobRun{{ID: "run-1", Start: start.UnixMilli(), End: start.Add(10 * time.Minute).UnixMilli(), Result: c.Result, Message: c.Message}}
		if len(c.Apt) > 0 {
			pk.History = []agentproto.AptRun{{Start: start.Add(time.Minute).UnixMilli(), End: start.Add(8 * time.Minute).UnixMilli(), Command: "apt-get -y dist-upgrade",
				Upgraded: len(c.Apt), Packages: c.Apt, Error: c.AptError}}
		}
	}
	f.IngestPackages(ctx, id, pk)
	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{job}})

	down := func(list []string, since time.Time) {
		for _, s := range list {
			name, msg, _ := strings.Cut(s, ": ")
			cfg, _ := json.Marshal(uptime.Config{Name: name, Type: "http", Target: "https://app.example.com", Interval: 3600, Timeout: 10})
			st, _ := json.Marshal(uptime.State{Status: uptime.StatusDown, Since: since, LastMessage: msg})
			if _, err := f.DB.Exec(`INSERT INTO monitors(config,state,created_at) VALUES(?,?,?)`, string(cfg), string(st), since.UnixMilli()); err != nil {
				t.Fatal(err)
			}
		}
	}
	down(c.Fell, start.Add(9*time.Minute))
	down(c.Already, start.Add(-20*time.Hour))
	// An engine reads the monitors' state only when it starts.
	eng := &uptime.Engine{DB: f.DB, Hub: f.Hub, Notifier: nopNotifier{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), PublicURL: func() string { return "" },
		Probe: func(context.Context, uptime.Config) uptime.Observation {
			return uptime.Observation{At: time.Now(), Outcome: uptime.OutcomeInconclusive}
		}}
	run, stop := context.WithCancel(ctx)
	t.Cleanup(stop)
	if err := eng.Start(run); err != nil {
		t.Fatal(err)
	}
	f.Engine = eng

	f.Agents = a
	f.reviewUpdates(ctx)
	j, err := f.Job(ctx, f.Jobs("update")[0].ID, 30*24*time.Hour)
	if err != nil || len(j.Reviews) != 1 || j.Reviews[0].Phase != phase {
		t.Fatalf("one review of the phase %s: %+v %v", phase, j.Reviews, err)
	}
	if j.Reviews[0].By != "ai" {
		return ""
	}
	return j.Reviews[0].Verdict
}

// TestExamSystem measures the update agent's reviews of the system packages
// (internal/exam/README.md).
func TestExamSystem(t *testing.T) {
	for _, phase := range []string{"before", "after"} {
		t.Run(phase, func(t *testing.T) {
			exam.Run(t, exam.Exam{Name: "updates-system-" + phase, Order: []string{"ok", "review", "problem"}, Agent: "updates", Modes: []string{"system-" + phase}},
				func(t *testing.T, m *exam.Model, c *systemCase) string { return reviewSystem(t, c, phase, m) })
		})
	}
}

func TestExamSystemFacts(t *testing.T) {
	for _, group := range []string{exam.Adjustment, exam.Reserved} {
		for _, phase := range []string{"before", "after"} {
			cases, err := exam.Load[systemCase](group, "updates-system-"+phase)
			if err != nil {
				t.Fatal(err)
			}
			for i := range cases {
				c := &cases[i]
				var question string
				reviewSystem(t, c, phase, perfiles.Func(func(_ context.Context, _, user string) (string, error) {
					question = user
					return "", errors.New("only the question")
				}))
				for k, q := range c.Quotes {
					if !strings.Contains(question, q) {
						t.Errorf("%s %s: the agent does not get the quote %q", phase, c.ID, k)
					}
				}
				if phase == "after" && (!strings.Contains(question, fmt.Sprintf("until 30 min after: %d.", len(c.Fell))) ||
					!strings.Contains(question, fmt.Sprintf("already down before: %d.", len(c.Already)))) {
					t.Errorf("%s: monitors: %s", c.ID, question)
				}
			}
		}
	}
}
