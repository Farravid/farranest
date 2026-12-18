package fleet

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/uptime"
)

func TestRuleReview(t *testing.T) {
	if r := ruleReview("antes", "- proxmox-kernel-7.1 → 7.1.2 [delicado]\n"); r.Verdict != "ok" || !strings.Contains(r.Text, "1 paquetes delicados") {
		t.Fatalf("antes: %+v", r)
	}
	if r := ruleReview("despues", "resultado ok.\nMonitores caídos desde que empezó la ejecución hasta 30 min después: 0.\n"); r.Verdict != "ok" {
		t.Fatalf("clean: %+v", r)
	}
	if r := ruleReview("despues", "resultado ok.\nMonitores caídos desde que empezó la ejecución hasta 30 min después: 2.\n"); r.Verdict != "problema" {
		t.Fatalf("monitors fell: %+v", r)
	}
	if r := ruleReview("despues", "resultado failed.\n"); r.Verdict != "problema" {
		t.Fatalf("failed: %+v", r)
	}
	// unattended-upgrades can log a failed package and still exit 0.
	apt := "resultado ok.\napt en atlas: 1 actualizados, 0 nuevos, 0 quitados (unattended-upgrade). Error: \"Sub-process /usr/bin/dpkg returned an error code (1)\".\nMonitores caídos desde que empezó la ejecución hasta 30 min después: 0.\n"
	if r := ruleReview("despues", apt); r.Verdict != "problema" || !strings.Contains(r.Text, "apt") {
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
	start := c.now().Add(-time.Hour)
	run := agentproto.JobRun{ID: "inv1", Start: start.UnixMilli(), End: start.Add(10 * time.Minute).UnixMilli(), Result: "ok"}
	next := c.now().Add(time.Hour).UnixMilli()
	f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: []agentproto.Job{{ID: "systemd:upgrade-host.service", Kind: "update", Source: "systemd", Title: "Actualizar el host",
		Unit: "upgrade-host.service", Next: next, Runs: []agentproto.JobRun{run}}}})

	var asked []string
	f.Agents = perfiles.Func(func(ctx context.Context, system, user string) (string, error) {
		asked = append(asked, user)
		if strings.HasPrefix(user, "Fase: antes") {
			return `Claro: {"verdict":"revisar","text":"Proxmox pasa de la 9 a la 10: conviene estar delante."}`, nil
		}
		return "no sé", nil // unusable answer: falls back to rules
	})
	f.reviewUpdates(ctx)
	if len(asked) != 2 || !strings.Contains(asked[0]+asked[1], "pve-manager 9.2.27 → 10.0.1 (Proxmox) [delicado]") {
		t.Fatalf("the AI should see the pending packages: %q", asked)
	}
	jv, _ := f.Job(ctx, f.Jobs("update")[0].ID, 30*24*time.Hour)
	if len(jv.Reviews) != 2 {
		t.Fatalf("one review per phase: %+v", jv.Reviews)
	}
	for _, r := range jv.Reviews {
		switch r.Phase {
		case "antes":
			if r.By != "ia" || r.Verdict != "revisar" {
				t.Fatalf("antes: %+v", r)
			}
		case "despues":
			if r.By != "reglas" || r.Verdict != "ok" {
				t.Fatalf("despues falls back to rules: %+v", r)
			}
		}
	}
	// Reviewed once: the next pass asks nothing.
	f.reviewUpdates(ctx)
	if len(asked) != 2 {
		t.Fatalf("reviewed twice: %d", len(asked))
	}
	// «revisar» for the next run degrades the job's monitor.
	var mon uptime.View
	for _, v := range f.Engine.Views() {
		if v.Type == "job" && v.MachineID == id {
			mon = v
		}
	}
	if o := f.probeJob(mon.Config); o.Outcome != uptime.OutcomeDegraded || !strings.Contains(o.Message, "Proxmox pasa de la 9 a la 10") {
		t.Fatalf("monitor: %s %s", o.Outcome, o.Message)
	}

	// Without AI, rules.
	f.Agents = perfiles.Func(func(context.Context, string, string) (string, error) { return "", errors.New("IA apagada") })
	if r := f.judge(ctx, "antes", "nada", perfiles.Call{}); r.By != "reglas" {
		t.Fatalf("no AI: %+v", r)
	}
}
