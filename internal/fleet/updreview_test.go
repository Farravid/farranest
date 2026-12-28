package fleet

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/uptime"
)

func TestRuleReview(t *testing.T) {
	if r := ruleReview("before", "- proxmox-kernel-7.1 → 7.1.2 [risky]\n"); r.Verdict != "ok" || !strings.Contains(r.Text, "1 risky packages") {
		t.Fatalf("before: %+v", r)
	}
	if r := ruleReview("after", "result ok.\nMonitors that went down from the start of the run until 30 min after: 0.\n"); r.Verdict != "ok" {
		t.Fatalf("clean: %+v", r)
	}
	if r := ruleReview("after", "result ok.\nMonitors that went down from the start of the run until 30 min after: 2.\n"); r.Verdict != "problem" {
		t.Fatalf("monitors fell: %+v", r)
	}
	if r := ruleReview("after", "result failed.\n"); r.Verdict != "problem" {
		t.Fatalf("failed: %+v", r)
	}
	// unattended-upgrades can log a failed package and still exit 0.
	apt := "result ok.\napt on atlas: 1 upgraded, 0 installed, 0 removed (unattended-upgrade). Error: \"Sub-process /usr/bin/dpkg returned an error code (1)\".\nMonitors that went down from the start of the run until 30 min after: 0.\n"
	if r := ruleReview("after", apt); r.Verdict != "problem" || !strings.Contains(r.Text, "apt") {
		t.Fatalf("apt error: %+v", r)
	}
}

func TestReviewUpdatesWithAIAndMonitor(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "pve", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "r", LastSeen: c.now()})
	f.AttachPeer(ctx, id, nil)
	f.Ingest(ctx, id, metricsAt(c.now(), 10))
	pk := agentproto.PackagesReport{Manager: "apt", Pending: []agentproto.PendingPkg{{Name: "pve-manager", From: "9.2.27", To: "10.0.1", Origin: "Proxmox"}}}
	pk.Kernel.Running, pk.Kernel.Newest = "7.0.14-29-pve", "7.0.14-29-pve"
	f.IngestPackages(ctx, id, pk)
	start := c.now().Add(-23 * time.Hour)
	run := agentproto.JobRun{ID: "inv1", Start: start.UnixMilli(), End: start.Add(10 * time.Minute).UnixMilli(), Result: "ok", Message: "1 package kept back"}
	next := c.now().Add(time.Hour).UnixMilli()
	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{{ID: "systemd:upgrade-host.service", Kind: "update", Source: "systemd", Title: "Update the host",
		Unit: "upgrade-host.service", Next: next, Runs: []agentproto.JobRun{run}}}})

	var asked []string
	f.Agents = perfiles.Func(func(ctx context.Context, system, user string) (string, error) {
		asked = append(asked, user)
		if strings.HasPrefix(user, "Phase: before") {
			return `Sure: {"verdict":"review","text":"Proxmox goes from 9 to 10: be there for it."}`, nil
		}
		return "no idea", nil // unusable answer: falls back to rules
	})
	f.reviewUpdates(ctx)
	if len(asked) != 2 || !strings.Contains(asked[0]+asked[1], "pve-manager 9.2.27 → 10.0.1 (Proxmox) [risky]") {
		t.Fatalf("the AI should see the pending packages: %q", asked)
	}
	jv, _ := f.Job(ctx, f.Jobs("update")[0].ID, 30*24*time.Hour)
	if len(jv.Reviews) != 2 {
		t.Fatalf("one review per phase: %+v", jv.Reviews)
	}
	for _, r := range jv.Reviews {
		switch r.Phase {
		case "before":
			if r.By != "ai" || r.Verdict != "review" {
				t.Fatalf("before: %+v", r)
			}
		case "after":
			if r.By != "rules" || r.Verdict != "ok" {
				t.Fatalf("despues falls back to rules: %+v", r)
			}
		}
	}
	// Reviewed once: the next pass asks nothing.
	f.reviewUpdates(ctx)
	if len(asked) != 2 {
		t.Fatalf("reviewed twice: %d", len(asked))
	}
	// "review" for the next run degrades the job's monitor.
	var mon uptime.View
	for _, v := range f.Engine.Views() {
		if v.Type == "job" && v.MachineID == id {
			mon = v
		}
	}
	if o := f.probeJob(mon.Config); o.Outcome != uptime.OutcomeDegraded || !strings.Contains(o.Message, "Proxmox goes from 9 to 10") {
		t.Fatalf("monitor: %s %s", o.Outcome, o.Message)
	}

	// Without AI, rules.
	f.Agents = perfiles.Func(func(context.Context, string, string) (string, error) { return "", errors.New("AI is off") })
	if r := f.judge(ctx, "before", "nothing", perfiles.Call{}); r.By != "rules" {
		t.Fatalf("no AI: %+v", r)
	}
}

func TestReviewOfAQuietRun(t *testing.T) {
	for name, tc := range map[string]struct {
		result  string
		fall    bool
		pending bool
		message string
		verdict string
	}{
		"ok":                       {"ok", false, false, "", "ok"},
		"failed":                   {"failed", false, false, "", "review"},
		"a monitor fell too":       {"ok", true, false, "", "review"},
		"packages still pending":   {"ok", false, true, "", "ok"},
		"pending, and it says why": {"ok", false, true, "Skipped: dpkg lock held", "review"},
	} {
		t.Run(name, func(t *testing.T) {
			f, c := newFleet(t)
			ctx := context.Background()
			id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "pve", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "r", LastSeen: c.now()})
			f.AttachPeer(ctx, id, nil)
			f.Ingest(ctx, id, metricsAt(c.now(), 10))
			start := time.Now().Add(-10 * time.Minute)
			pk := agentproto.PackagesReport{Manager: "apt"}
			if tc.pending {
				pk.Pending = []agentproto.PendingPkg{{Name: "curl", From: "8.14.1-2", To: "8.14.1-3", Origin: "Debian"}}
			}
			f.IngestPackages(ctx, id, pk)
			f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{{ID: "systemd:upgrade-host.service", Kind: "update", Source: "systemd", Title: "Update the host",
				Unit: "upgrade-host.service", Runs: []agentproto.JobRun{{ID: "inv1", Start: start.UnixMilli(), End: start.Add(time.Minute).UnixMilli(), Result: tc.result, Message: tc.message}}}}})
			if tc.fall {
				m, err := f.Engine.Create(ctx, uptime.Config{Name: "web", Type: "ping", Target: "192.0.2.1", Retries: 0})
				if err != nil {
					t.Fatal(err)
				}
				for range 5 {
					f.Engine.Apply(m.ID, uptime.Observation{At: time.Now(), Outcome: uptime.OutcomeFail})
				}
			}
			// Whenever the AI is asked, it says "review".
			f.Agents = perfiles.Func(func(context.Context, string, string) (string, error) {
				return `{"verdict":"review","text":"Look at it."}`, nil
			})
			c.add(40 * time.Minute)
			f.reviewUpdates(ctx)
			jv, _ := f.Job(ctx, f.Jobs("update")[0].ID, 30*24*time.Hour)
			if len(jv.Reviews) != 1 || jv.Reviews[0].Verdict != tc.verdict {
				t.Fatalf("want %s: %+v", tc.verdict, jv.Reviews)
			}
		})
	}
}

// A job that deploys from git every few minutes is not reviewed before each run.
func TestNoReviewBeforeAFrequentJob(t *testing.T) {
	const h = time.Hour
	for name, tc := range map[string]struct {
		ago    []time.Duration // starts of its runs, oldest first
		next   time.Duration
		before bool
	}{
		"every 5 minutes":                  {[]time.Duration{11 * time.Minute, 6 * time.Minute, time.Minute}, 4 * time.Minute, false},
		"every 5 minutes, one run so far":  {[]time.Duration{time.Minute}, 4 * time.Minute, false},
		"never ran":                        {nil, 4 * time.Minute, true},
		"daily":                            {[]time.Duration{47 * h, 23 * h}, h, true},
		"weekly, and run by hand just now": {[]time.Duration{335 * h, 167 * h, time.Minute}, h, true},
	} {
		t.Run(name, func(t *testing.T) {
			f, c := newFleet(t)
			ctx := context.Background()
			id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "pve", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "r", LastSeen: c.now()})
			f.AttachPeer(ctx, id, nil)
			var runs []agentproto.JobRun
			for i, ago := range tc.ago {
				start := c.now().Add(-ago)
				runs = append(runs, agentproto.JobRun{ID: fmt.Sprint("inv", i), Start: start.UnixMilli(), End: start.Add(time.Second).UnixMilli(), Result: "ok"})
			}
			f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{{ID: "systemd:deploy-app.service", Kind: "update", Source: "systemd", Title: "Deploy the app",
				Unit: "deploy-app.service", Next: c.now().Add(tc.next).UnixMilli(), Runs: runs}}})
			f.reviewUpdates(ctx)
			var n int
			f.DB.QueryRow(`SELECT count(*) FROM job_reviews WHERE phase='before'`).Scan(&n)
			if (n == 1) != tc.before {
				t.Fatalf("reviews before: %d", n)
			}
		})
	}
}

// Of a job that runs between two passes, the quiet run stays out of the audit
// log and the failed one is still reviewed and written there.
func TestReviewsOfAFrequentJobInTheAudit(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "pve", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "r", LastSeen: c.now()})
	f.AttachPeer(ctx, id, nil)
	run := func(id, result string, ago time.Duration) agentproto.JobRun {
		start := c.now().Add(-ago)
		return agentproto.JobRun{ID: id, Start: start.UnixMilli(), End: start.Add(time.Second).UnixMilli(), Result: result}
	}
	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{{ID: "systemd:deploy-app.service", Kind: "update", Source: "systemd", Title: "Deploy the app",
		Unit: "deploy-app.service", Runs: []agentproto.JobRun{run("old", "failed", time.Hour), run("bad", "failed", 36*time.Minute), run("good", "ok", 31*time.Minute)}}}})
	f.reviewUpdates(ctx)
	var reviews string
	f.DB.QueryRow(`SELECT group_concat(run_id||' '||verdict, ', ') FROM (SELECT * FROM job_reviews ORDER BY run_id)`).Scan(&reviews)
	if reviews != "bad problem, good ok" {
		t.Fatalf("reviews: %q", reviews)
	}
	var audited string
	f.DB.QueryRow(`SELECT group_concat(summary, ' | ') FROM audit WHERE action='update.review'`).Scan(&audited)
	if audited != "Review after “Deploy the app” on pve: problem" {
		t.Fatalf("audit: %q", audited)
	}
}

// The review after a run counts the monitors that fall in the 30 minutes after
// it, so it waits for them.
func TestReviewAfterWaitsForLateFalls(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "pve", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "r", LastSeen: c.now()})
	f.AttachPeer(ctx, id, nil)
	end := c.now()
	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{{ID: "systemd:upgrade-host.service", Kind: "update", Source: "systemd", Title: "Update the host",
		Unit: "upgrade-host.service", Runs: []agentproto.JobRun{{ID: "inv1", Start: end.Add(-time.Minute).UnixMilli(), End: end.UnixMilli(), Result: "ok"}}}}})
	m, err := f.Engine.Create(ctx, uptime.Config{Name: "web", Type: "ping", Target: "192.0.2.1", Retries: 0})
	if err != nil {
		t.Fatal(err)
	}
	f.Agents = perfiles.Func(func(context.Context, string, string) (string, error) { return "", errors.New("AI is off") })
	reviews := func() []UpdateReview {
		f.reviewUpdates(ctx)
		jv, _ := f.Job(ctx, f.Jobs("update")[0].ID, 30*24*time.Hour)
		return jv.Reviews
	}
	c.add(5 * time.Minute)
	if r := reviews(); len(r) != 0 {
		t.Fatalf("reviewed 5 minutes after the run: %+v", r)
	}
	for range 5 {
		f.Engine.Apply(m.ID, uptime.Observation{At: end.Add(10 * time.Minute), Outcome: uptime.OutcomeFail})
	}
	c.add(30 * time.Minute)
	if r := reviews(); len(r) != 1 || r[0].Verdict != "problem" {
		t.Fatalf("the fall at minute 10 is missing: %+v", r)
	}
}
