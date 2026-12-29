package fleet

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/containers"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/uptime"
)

// Template is a threshold Farranest creates on its own (docs/architecture/machines.md).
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
	}
	// A machine has one of these two: swap in use only says that some memory was
	// set aside once, so it is watched only where the pressure isn't measured.
	pressureTemplate = Template{"memPressure", 10, 10, "warning"}
	swapTemplate     = Template{"swap", 50, 15, "warning"}
	diskTemplates    = []Template{{"disk", 90, 15, "warning"}, {"disk", 97, 15, "critical"}}
	tempTemplate     = Template{"cpuTemp", 90, 3, "critical"}
	gpuTemplates     = []Template{{"gpuTemp", 90, 3, "critical"}, {"gpuMem", 95, 10, "warning"}}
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
	case "memPressure":
		return "memory pressure"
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
// per GPU, the CPU temperature when the machine reports one, and memory pressure
// or, where it isn't measured, swap. A threshold a person removed is remembered
// and not created again.
func (f *Fleet) ensureThresholds(ctx context.Context, id int64, disks []agentproto.Disk, gpus []agentproto.GPU, temp, pressure bool) {
	f.mu.Lock()
	m := f.ms[id]
	if m == nil || m.approval != "approved" {
		f.mu.Unlock()
		return
	}
	name, unmeasured := m.name, m.unmeasured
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
	replaced := f.pressureReplacedSwap(ctx, id)
	for _, t := range machineTemplates {
		ws = append(ws, want{t, ""})
	}
	if !pressure && !replaced {
		ws = append(ws, want{swapTemplate, ""})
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
	have := map[string]int64{}
	views := f.Engine.Views()
	// takeOut finds the threshold to change for another one, 0 if there is none.
	// Out of the count too: a machine with all the monitors it can have changes
	// one for the other.
	takeOut := func(t Template) (old int64) {
		views = slices.DeleteFunc(views, func(v uptime.View) bool {
			if v.ConfigKey != "" || !untouchedThreshold(v.Config, id, parent, t) {
				return false
			}
			old = v.ID
			return true
		})
		return old
	}
	var old int64
	switch {
	case pressure && !replaced && !review.Ignored(ctx, f.DB, "threshold", thresholdRef(id, swapTemplate.Metric, "", swapTemplate.Severity)):
		old = takeOut(swapTemplate)
	case !pressure && replaced && unmeasured >= pressureLost:
		old = takeOut(pressureTemplate)
	}
	create := f.monitorCreator(ctx, id, views)
	var anySwap int64
	for _, v := range views {
		if v.Type == "threshold" && v.MachineID == id {
			have[thresholdRef(id, v.Metric, thresholdTarget(v.Config), v.Severity)] = v.ID
			if v.Metric == swapTemplate.Metric {
				anySwap = v.ID
			}
		}
	}
	// ensure gives the threshold's monitor, 0 when a person removed it.
	ensure := func(w want) (int64, error) {
		ref := thresholdRef(id, w.Metric, w.target, w.Severity)
		if have[ref] != 0 || review.Ignored(ctx, f.DB, "threshold", ref) {
			return have[ref], nil
		}
		v, err := create(thresholdConfig(id, name, parent, w.Template, w.target))
		return v.ID, err
	}
	if pressure {
		heir, err := ensure(want{pressureTemplate, ""})
		if errors.Is(err, errMonitorCap) {
			return
		}
		if err == nil && !replaced {
			f.replaceSwap(ctx, id, parent, old, heir, name)
		}
	} else if old != 0 {
		heir, err := ensure(want{swapTemplate, ""})
		if err == nil {
			f.restoreSwap(ctx, id, parent, old, cmp.Or(heir, anySwap), name)
		}
	}
	for _, w := range ws {
		if _, err := ensure(w); errors.Is(err, errMonitorCap) {
			return
		}
	}
}

// pressureKey, in kv, says that machine id already changed its swap threshold
// for the one on memory pressure, or had none to change. It happens once: from
// then on what a person does with either stays. Only restoreSwap removes it.
func pressureKey(id int64) string { return fmt.Sprintf("fleet.memPressure:%d", id) }

func (f *Fleet) pressureReplacedSwap(ctx context.Context, id int64) bool {
	f.mu.Lock()
	m := f.ms[id]
	done := m != nil && m.pressureSet
	f.mu.Unlock()
	if done {
		return true
	}
	var n int
	f.DB.QueryRowContext(ctx, `SELECT count(*) FROM kv WHERE key=?`, pressureKey(id)).Scan(&n)
	if n > 0 {
		f.setPressureReplacedSwap(id, true)
	}
	return n > 0
}

func (f *Fleet) setPressureReplacedSwap(id int64, done bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m := f.ms[id]; m != nil {
		m.pressureSet = done
	}
}

// pressureLost is how long a machine must report without its memory pressure
// for Farranest to watch its swap again.
const pressureLost = time.Hour

// untouchedThreshold: c is the threshold Farranest created from t for machine
// id, and nobody has changed anything of it.
func untouchedThreshold(c uptime.Config, id, parent int64, t Template) bool {
	if c.Type != "threshold" || c.MachineID != id || c.Metric != t.Metric || !autoNamed(c) {
		return false
	}
	was := thresholdConfig(id, "", parent, t, "")
	was.ID, was.Name = c.ID, c.Name // the name follows the machine's
	was.ApplyDefaults()
	c.ApplyDefaults()
	a, _ := json.Marshal(was)
	b, _ := json.Marshal(c)
	return string(a) == string(b)
}

var errThresholdChanged = errors.New("someone has just changed this threshold")

// replaceThreshold puts monitor heir in the place of old, still as Farranest
// created it from t, and runs note, about pressureKey, in the same transaction.
func (f *Fleet) replaceThreshold(ctx context.Context, id, parent, old, heir int64, t Template, note string) error {
	return f.Engine.Replace(ctx, old, heir, func(tx *sql.Tx) error {
		var raw string
		var now uptime.Config
		if err := tx.QueryRowContext(ctx, `SELECT config FROM monitors WHERE id=?`, old).Scan(&raw); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(raw), &now); err != nil {
			return err
		}
		if !untouchedThreshold(now, id, parent, t) {
			return errThresholdChanged
		}
		_, err := tx.ExecContext(ctx, note, pressureKey(id))
		return err
	})
}

// replaceSwap changes the swap threshold, 0 if there is none to change, for the
// one on memory pressure, and notes that it is done. On an error it is tried
// again with the next report.
func (f *Fleet) replaceSwap(ctx context.Context, id, parent, swap, pressure int64, name string) {
	note := `INSERT OR IGNORE INTO kv(key,value) VALUES(?,'1')`
	err := errThresholdChanged
	if swap != 0 {
		err = f.replaceThreshold(ctx, id, parent, swap, pressure, swapTemplate, note)
	}
	if err == nil {
		f.Audit.Record(ctx, "system", "thresholds.pressure", fmt.Sprintf("machine:%d", id),
			fmt.Sprintf("“%s” now reports its memory pressure: a threshold on it replaces the one on swap", name), nil)
	} else if errors.Is(err, errThresholdChanged) || errors.Is(err, uptime.ErrManaged) {
		_, err = f.DB.ExecContext(ctx, note, pressureKey(id))
	}
	if err != nil {
		f.Log.Warn("could not replace the swap threshold", "machine", id, "err", err)
		return
	}
	f.setPressureReplacedSwap(id, true)
}

// restoreSwap is the way back, for a machine that stopped sending its memory
// pressure: that threshold has no data, and an incident of it would never
// close. It forgets that swap was replaced, so pressure can replace it again.
func (f *Fleet) restoreSwap(ctx context.Context, id, parent, pressure, swap int64, name string) {
	err := f.replaceThreshold(ctx, id, parent, pressure, swap, pressureTemplate, `DELETE FROM kv WHERE key=?`)
	if err != nil {
		if !errors.Is(err, errThresholdChanged) {
			f.Log.Warn("could not replace the memory pressure threshold", "machine", id, "err", err)
		}
		return
	}
	f.setPressureReplacedSwap(id, false)
	f.Audit.Record(ctx, "system", "thresholds.pressure", fmt.Sprintf("machine:%d", id),
		fmt.Sprintf("“%s” no longer reports its memory pressure: the threshold on swap is back in its place", name), nil)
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

// UnmarshalJSON: one that does not say whether it is on is on. Saved as off, it
// would never alert and nobody would have asked for that.
func (t *Threshold) UnmarshalJSON(b []byte) error {
	type plain Threshold
	p := plain{Enabled: true}
	err := json.Unmarshal(b, &p)
	*t = Threshold(p)
	return err
}

func (f *Fleet) Thresholds(id int64) []Threshold { return thresholds(id, f.Engine.Views()) }

func thresholds(id int64, views []uptime.View) []Threshold {
	out := []Threshold{}
	for i := range views {
		v := &views[i]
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

var metrics = map[string]bool{"cpu": true, "mem": true, "swap": true, "memPressure": true, "disk": true, "cpuTemp": true, "gpuTemp": true, "gpuMem": true, "gpuBusy": true}

// PutThresholds replaces the machine's list: entries with an id are updated,
// new ones created, missing ones deleted (and remembered, so the template
// does not bring them back). It tells how to undo what it changed, nil when
// that is nothing: with an error too, if it had already changed something.
func (f *Fleet) PutThresholds(ctx context.Context, id int64, list []Threshold) ([]Threshold, *audit.Undo, error) {
	f.mu.Lock()
	m := f.ms[id]
	if m == nil {
		f.mu.Unlock()
		return nil, nil, sql.ErrNoRows
	}
	name := m.name
	f.mu.Unlock()
	ctx = context.WithoutCancel(ctx) // whoever asked may leave with half of them saved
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
	was := thresholdsUndo{Machine: id, Name: name}
	err := f.putThresholds(ctx, &was, list, cur, keep, parent)
	f.Hub.Publish("machine", map[string]any{"id": id})
	if was.empty() {
		return f.Thresholds(id), nil, err
	}
	return f.Thresholds(id), audit.NewUndo("thresholds.restore", was), err
}

// putThresholds saves a checked list, and notes in was each change once it is made.
func (f *Fleet) putThresholds(ctx context.Context, was *thresholdsUndo, list []Threshold, cur map[int64]uptime.Config, keep map[int64]bool, parent int64) error {
	for _, t := range list {
		if t.ID == 0 {
			target := ""
			if t.Target != nil {
				target = *t.Target
			}
			v, err := f.Engine.Create(ctx, thresholdConfig(was.Machine, was.Name, parent, Template{t.Metric, t.Above, t.Window, t.Severity}, target))
			if err != nil {
				return err
			}
			was.Drop = append(was.Drop, v.ID)
			if !t.Enabled {
				if _, err := f.Engine.SetPaused(ctx, v.ID, true); err != nil {
					return err
				}
			}
			continue
		}
		old := cur[t.ID]
		next := old
		next.Above, next.Window, next.Severity = t.Above, t.Window, t.Severity
		if ch := changed(old, next); len(ch) > 0 {
			if _, err := f.Engine.Update(ctx, follow(was.Name, old, next)); err != nil {
				return err
			}
			was.Put = append(was.Put, oldThreshold{Config: old, Changed: ch})
		}
		if old.Paused == t.Enabled {
			if _, err := f.Engine.SetPaused(ctx, t.ID, !t.Enabled); err != nil {
				return err
			}
			was.Put = append(was.Put, oldThreshold{Config: old, Changed: []string{"paused"}})
		}
	}
	for tid, cfg := range cur {
		if keep[tid] {
			continue
		}
		ref := cfgRef(cfg)
		ignored := review.Ignored(ctx, f.DB, "threshold", ref)
		created := f.Engine.CreatedAt(ctx, tid)
		err := f.Engine.DeleteWith(ctx, tid, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO ignored(resource,ref,at) VALUES('threshold',?,?)`, ref, time.Now().UnixMilli())
			return err
		})
		if errors.Is(err, sql.ErrNoRows) {
			continue // someone else deleted it meanwhile
		}
		if err != nil {
			return err
		}
		was.Put = append(was.Put, oldThreshold{Config: cfg, Gone: true, Created: created})
		if !ignored {
			was.Unignore = append(was.Unignore, ref)
		}
	}
	return nil
}

// ThresholdValue is the current window average of a threshold monitor (for
// the agent webhook).
func (f *Fleet) ThresholdValue(cfg uptime.Config) (float64, bool) {
	v, _, ok := f.Average(cfg.MachineID, Key(cfg.Metric, thresholdTarget(cfg)), time.Duration(cfg.Window)*time.Minute)
	return v, ok
}
