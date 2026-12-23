package fleet

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/containers"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/uptime"
)

// Template is a threshold Farranest creates on its own (ARCHITECTURE.md, "Umbrales").
type Template struct {
	Metric   string
	Above    float64
	Window   int // minutes
	Severity string
}

var (
	machineTemplates = []Template{
		{"cpu", 90, 5, "warning"},
		{"mem", 92, 10, "warning"},
		{"swap", 50, 15, "warning"},
	}
	diskTemplates = []Template{{"disk", 90, 15, "warning"}, {"disk", 97, 15, "critical"}}
	tempTemplate  = Template{"cpuTemp", 90, 3, "critical"}
	gpuTemplates  = []Template{{"gpuTemp", 90, 3, "critical"}, {"gpuMem", 95, 10, "warning"}}
)

// Key is the metric series a threshold watches.
func Key(metric, target string) string {
	switch metric {
	case "disk":
		return "disk:" + target
	case "gpuTemp":
		return "gpu" + target + ".temp"
	case "gpuMem":
		return "gpu" + target + ".mem"
	case "gpuBusy":
		return "gpu" + target + ".busy"
	}
	return metric
}

func label(metric, target string) string {
	switch metric {
	case "cpu":
		return "CPU"
	case "mem":
		return "RAM"
	case "swap":
		return "swap"
	case "disk":
		return "disk " + target
	case "cpuTemp":
		return "CPU temperature"
	case "gpuTemp":
		return "GPU temperature " + target
	case "gpuMem":
		return "GPU memory " + target
	case "gpuBusy":
		return "GPU usage " + target
	}
	return metric
}

func unit(metric string) string {
	if strings.HasSuffix(metric, "Temp") {
		return " °C"
	}
	return " %"
}

func thresholdRef(machine int64, metric, target, severity string) string {
	return fmt.Sprintf("%d:%s:%s:%s", machine, metric, target, severity)
}

// ensureThresholds creates the templates this machine is missing: per disk,
// per GPU, and the CPU temperature when the machine reports one. A threshold
// a person removed is remembered and not created again.
func (f *Fleet) ensureThresholds(ctx context.Context, id int64, disks []agentproto.Disk, gpus []agentproto.GPU, temp bool) {
	f.mu.Lock()
	m := f.ms[id]
	if m == nil || m.approval != "approved" {
		f.mu.Unlock()
		return
	}
	name := m.name
	f.mu.Unlock()
	parent := f.ensureMonitor(ctx, id)
	if parent == 0 {
		return
	}
	type want struct {
		Template
		target string
	}
	var ws []want
	for _, t := range machineTemplates {
		ws = append(ws, want{t, ""})
	}
	if temp {
		ws = append(ws, want{tempTemplate, ""})
	}
	for _, d := range disks {
		if d.TotalBytes < 1<<30 { // /boot and tiny partitions: not worth an alert
			continue
		}
		for _, t := range diskTemplates {
			ws = append(ws, want{t, d.Mount})
		}
	}
	for _, g := range gpus {
		for _, t := range gpuTemplates {
			ws = append(ws, want{t, strconv.Itoa(g.Index)})
		}
	}
	have := map[string]bool{}
	views := f.Engine.Views()
	create := f.monitorCreator(ctx, id, views)
	for _, v := range views {
		if v.Type == "threshold" && v.MachineID == id {
			have[thresholdRef(id, v.Metric, thresholdTarget(v.Config), v.Severity)] = true
		}
	}
	for _, w := range ws {
		ref := thresholdRef(id, w.Metric, w.target, w.Severity)
		if have[ref] || review.Ignored(ctx, f.DB, "threshold", ref) {
			continue
		}
		if _, err := create(thresholdConfig(id, name, parent, w.Template, w.target)); errors.Is(err, errMonitorCap) {
			return
		}
	}
}

func thresholdTarget(c uptime.Config) string {
	if c.Target == c.Metric {
		return ""
	}
	return c.Target
}

func thresholdConfig(id int64, machine string, parent int64, t Template, target string) uptime.Config {
	tg := target
	if tg == "" {
		tg = t.Metric
	}
	return uptime.Config{
		Name: fmt.Sprintf("%s · %s > %g%s", machine, label(t.Metric, target), t.Above, unit(t.Metric)),
		Type: "threshold", Target: tg, MachineID: id, Metric: t.Metric, Above: t.Above, Window: t.Window, Severity: t.Severity,
		Interval: 60, Retries: 2, RetryInterval: 30, Notify: true, System: true, ParentIDs: []int64{parent},
	}
}

// --- probes for machine, threshold and remote container monitors ---

// Prober wraps the normal checker: machine, threshold and remote container
// monitors are answered from what the agents report.
func (f *Fleet) Prober(base uptime.Prober) uptime.Prober {
	return func(ctx context.Context, cfg uptime.Config) uptime.Observation {
		if cfg.CheckFrom != 0 && uptime.CheckableFrom(cfg.Type) {
			return f.probeFrom(ctx, cfg, base)
		}
		switch cfg.Type {
		case "machine":
			return f.probeMachine(cfg)
		case "threshold":
			return f.probeThreshold(cfg)
		case "smart":
			return f.probeSmart(ctx, cfg)
		case "job":
			return f.probeJob(cfg)
		case "units":
			return f.probeUnits(cfg)
		case "docker":
			// Remote containers, and in the demo the host too, are judged from the
			// last snapshot; the real host is inspected directly by the checker.
			if cfg.MachineID != 0 && (cfg.MachineID != f.LocalID() || f.Demo) {
				return f.probeRemoteContainer(cfg)
			}
		}
		return base(ctx, cfg)
	}
}

func (f *Fleet) probeMachine(cfg uptime.Config) uptime.Observation {
	now := f.clock()
	f.mu.Lock()
	m := f.ms[cfg.MachineID]
	if m == nil {
		f.mu.Unlock()
		return uptime.Observation{At: now, Outcome: uptime.OutcomeInconclusive, Message: "The machine no longer exists"}
	}
	raw := f.rawLocked(m, now)
	seen := m.lastSeen
	f.mu.Unlock()
	switch raw {
	case "down":
		msg := "Has never reported"
		if !seen.IsZero() {
			msg = fmt.Sprintf("No news from the agent for %s", uptime.HumanDuration(now.Sub(seen)))
		}
		return uptime.Observation{At: now, Outcome: uptime.OutcomeFail, Kind: "machine_offline", Message: msg}
	case "pending":
		return uptime.Observation{At: now, Outcome: uptime.OutcomeInconclusive, Message: "Waiting for approval"}
	case "off":
		return uptime.Observation{At: now, Outcome: uptime.OutcomeOK, Message: "Off: normal for this machine"}
	}
	return uptime.Observation{At: now, Outcome: uptime.OutcomeOK, Message: "The agent is reporting normally"}
}

// ThresholdObservation judges a window average (pure, for tests).
func ThresholdObservation(cfg uptime.Config, avg, coverage float64, ok bool, now time.Time) uptime.Observation {
	o := uptime.Observation{At: now}
	name := label(cfg.Metric, thresholdTarget(cfg))
	if !ok || coverage < 0.5 {
		o.Outcome, o.Message = uptime.OutcomeInconclusive, fmt.Sprintf("Not enough data yet for the last %d min", cfg.Window)
		return o
	}
	u := unit(cfg.Metric)
	o.Message = fmt.Sprintf("%s: %.0f%s on average over %d min (threshold %g%s)", strings.ToUpper(name[:1])+name[1:], avg, u, cfg.Window, cfg.Above, u)
	if avg > cfg.Above {
		o.Outcome, o.Kind = uptime.OutcomeDegraded, "threshold"
		if cfg.Severity == "critical" {
			o.Outcome = uptime.OutcomeFail
		}
		return o
	}
	o.Outcome = uptime.OutcomeOK
	return o
}

func (f *Fleet) probeThreshold(cfg uptime.Config) uptime.Observation {
	now := f.clock()
	f.mu.Lock()
	m := f.ms[cfg.MachineID]
	raw := ""
	if m != nil {
		raw = f.rawLocked(m, now)
	}
	f.mu.Unlock()
	if raw != "up" {
		return uptime.Observation{At: now, Outcome: uptime.OutcomeInconclusive, Message: "The machine is not reporting right now"}
	}
	avg, cov, ok := f.Average(cfg.MachineID, Key(cfg.Metric, thresholdTarget(cfg)), time.Duration(cfg.Window)*time.Minute)
	return ThresholdObservation(cfg, avg, cov, ok, now)
}

func (f *Fleet) probeRemoteContainer(cfg uptime.Config) uptime.Observation {
	now := f.clock()
	f.mu.Lock()
	m := f.ms[cfg.MachineID]
	var ct *agentproto.Container
	raw, listed := "", 0
	if m != nil {
		raw, listed = f.rawLocked(m, now), len(m.containers)
		for i := range m.containers {
			if m.containers[i].Name == cfg.Target {
				c := m.containers[i]
				ct = &c
			}
		}
	}
	f.mu.Unlock()
	if raw != "up" {
		return uptime.Observation{At: now, Outcome: uptime.OutcomeInconclusive, Message: "The machine is not reporting right now"}
	}
	if ct == nil && listed == 0 {
		// An empty list is more likely Docker unreachable on the agent than every container removed.
		return uptime.Observation{At: now, Outcome: uptime.OutcomeInconclusive, Message: "The machine reports no containers"}
	}
	if ct == nil && listed >= maxReported {
		return uptime.Observation{At: now, Outcome: uptime.OutcomeInconclusive, Message: "The machine reports more containers than Farranest keeps and this one is not among them"}
	}
	if ct == nil {
		return uptime.ContainerGone(now, "on the machine")
	}
	return uptime.ContainerObservation(containers.AsInspect(*ct), &f.restarts, cfg.ID, now)
}

// --- API ---

type Threshold struct {
	ID       int64         `json:"id"`
	Metric   string        `json:"metric"`
	Target   *string       `json:"target"`
	Above    float64       `json:"above"`
	Window   int           `json:"window"`
	Severity string        `json:"severity"`
	Enabled  bool          `json:"enabled"`
	Status   uptime.Status `json:"status"`
	Name     string        `json:"name,omitempty"`
	Message  string        `json:"message,omitempty"`
}

func (f *Fleet) Thresholds(id int64) []Threshold {
	out := []Threshold{}
	for _, v := range f.Engine.Views() {
		if v.Type != "threshold" || v.MachineID != id {
			continue
		}
		t := Threshold{ID: v.ID, Metric: v.Metric, Above: v.Above, Window: v.Window, Severity: v.Severity, Enabled: !v.Paused, Status: v.Status, Name: v.Name, Message: v.LastMessage}
		if tg := thresholdTarget(v.Config); tg != "" {
			t.Target = &tg
		}
		out = append(out, t)
	}
	return out
}

var metrics = map[string]bool{"cpu": true, "mem": true, "swap": true, "disk": true, "cpuTemp": true, "gpuTemp": true, "gpuMem": true, "gpuBusy": true}

// PutThresholds replaces the machine's list: entries with an id are updated,
// new ones created, missing ones deleted (and remembered, so the template
// does not bring them back). It tells how to undo it.
func (f *Fleet) PutThresholds(ctx context.Context, id int64, list []Threshold) ([]Threshold, *audit.Undo, error) {
	f.mu.Lock()
	m := f.ms[id]
	f.mu.Unlock()
	if m == nil {
		return nil, nil, sql.ErrNoRows
	}
	parent := f.ensureMonitor(ctx, id)
	cur := map[int64]uptime.Config{}
	for _, v := range f.Engine.Views() {
		if v.Type == "threshold" && v.MachineID == id {
			cur[v.ID] = v.Config
		}
	}
	keep := map[int64]bool{}
	// All of the list first: a wrong entry must not leave the ones before it applied.
	for _, t := range list {
		if !metrics[t.Metric] || t.Above <= 0 || t.Window < 1 || t.Window > 240 || (t.Severity != "warning" && t.Severity != "critical") {
			return nil, nil, fmt.Errorf("invalid_threshold")
		}
		if t.ID != 0 {
			if _, ok := cur[t.ID]; !ok || keep[t.ID] {
				return nil, nil, fmt.Errorf("invalid_threshold")
			}
			keep[t.ID] = true
		}
	}
	was := thresholdsUndo{Machine: id, Name: m.name}
	for _, t := range list {
		target := ""
		if t.Target != nil {
			target = *t.Target
		}
		if t.ID != 0 {
			cfg := cur[t.ID]
			if cfg.Above != t.Above || cfg.Window != t.Window || cfg.Severity != t.Severity || cfg.Paused == t.Enabled {
				was.Put = append(was.Put, oldThreshold{Config: cfg})
			}
			cfg.Above, cfg.Window, cfg.Severity = t.Above, t.Window, t.Severity
			cfg.Name = thresholdName(m.name, cfg)
			if _, err := f.Engine.Update(ctx, cfg); err != nil {
				return nil, nil, err
			}
			if cfg.Paused == t.Enabled {
				f.Engine.SetPaused(ctx, t.ID, !t.Enabled)
			}
			continue
		}
		v, err := f.Engine.Create(ctx, thresholdConfig(id, m.name, parent, Template{t.Metric, t.Above, t.Window, t.Severity}, target))
		if err != nil {
			return nil, nil, err
		}
		was.Drop = append(was.Drop, v.ID)
		if !t.Enabled {
			f.Engine.SetPaused(ctx, v.ID, true)
		}
	}
	for tid, cfg := range cur {
		if !keep[tid] {
			was.Put = append(was.Put, oldThreshold{cfg, true})
			if ref := cfgRef(cfg); !review.Ignored(ctx, f.DB, "threshold", ref) {
				was.Unignore = append(was.Unignore, ref)
				review.Ignore(ctx, f.DB, "threshold", ref)
			}
			f.Engine.Delete(ctx, tid)
		}
	}
	f.Hub.Publish("machine", map[string]any{"id": id})
	return f.Thresholds(id), audit.NewUndo("thresholds.restore", was), nil
}

// ThresholdValue is the current window average of a threshold monitor (for
// the agent webhook).
func (f *Fleet) ThresholdValue(cfg uptime.Config) (float64, bool) {
	v, _, ok := f.Average(cfg.MachineID, Key(cfg.Metric, thresholdTarget(cfg)), time.Duration(cfg.Window)*time.Minute)
	return v, ok
}
