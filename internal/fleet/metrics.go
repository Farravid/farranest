package fleet

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// Flatten turns a metrics report into named series: cpu, mem, swap, load1,
// cpuTemp, netRx, netTx, disk:<mount>, gpu<i>.busy|temp|power|mem|vram|gtt.
// gpu<i>.mem is the percentage of VRAM + GTT in use (on an APU both are the
// same RAM); vram and gtt are bytes.
func Flatten(m agentproto.Metrics) map[string]float64 {
	v := map[string]float64{}
	put := func(k string, p *float64) {
		if p != nil && !math.IsNaN(*p) {
			v[k] = *p
		}
	}
	put("cpu", m.CPU.Pct)
	put("load1", m.CPU.Load1)
	put("cpuTemp", m.CPU.TempC)
	put("mem", m.Mem.Pct)
	put("swap", m.Swap.Pct)
	put("memPressure", m.MemPressurePct)
	put("netRx", m.Net.RxBps)
	put("netTx", m.Net.TxBps)
	for _, d := range m.Disks {
		v["disk:"+d.Mount] = d.Pct
	}
	for _, g := range m.GPUs {
		p := fmt.Sprintf("gpu%d.", g.Index)
		put(p+"busy", g.BusyPct)
		put(p+"temp", g.TempC)
		put(p+"power", g.PowerW)
		var used, total float64
		if g.VRAMUsed != nil && g.VRAMTotal != nil {
			used += float64(*g.VRAMUsed)
			total += float64(*g.VRAMTotal)
			v[p+"vram"] = float64(*g.VRAMUsed)
		}
		if g.GTTUsed != nil && g.GTTTotal != nil {
			used += float64(*g.GTTUsed)
			total += float64(*g.GTTTotal)
			v[p+"gtt"] = float64(*g.GTTUsed)
		}
		if total > 0 {
			v[p+"mem"] = 100 * used / total
		}
	}
	return v
}

// minuteAcc averages the reports of one minute.
type minuteAcc struct {
	start time.Time
	sum   map[string]float64
	n     map[string]int
}

func (a *minuteAcc) add(t time.Time, v map[string]float64) (flush map[string]float64, at time.Time) {
	m := t.Truncate(time.Minute)
	if !a.start.IsZero() && !m.Equal(a.start) {
		flush, at = a.avg(), a.start
		a.sum, a.n = nil, nil
	}
	a.start = m
	if a.sum == nil {
		a.sum, a.n = map[string]float64{}, map[string]int{}
	}
	for k, x := range v {
		a.sum[k] += x
		a.n[k]++
	}
	return flush, at
}

func (a *minuteAcc) avg() map[string]float64 {
	out := map[string]float64{}
	for k, s := range a.sum {
		if a.n[k] > 0 {
			out[k] = s / float64(a.n[k])
		}
	}
	return out
}

const keepSamples = 2 * time.Hour

// Ingest records one metrics report from machine id.
func (f *Fleet) Ingest(ctx context.Context, id int64, m agentproto.Metrics) {
	now := f.clock()
	m.Disks, m.GPUs = capped(m.Disks, maxDisks), capped(m.GPUs, maxGPUs)
	if m.At == 0 {
		m.At = now.UnixMilli()
	}
	t := time.UnixMilli(m.At)
	if t.After(now.Add(time.Minute)) || t.Before(now.Add(-10*time.Minute)) {
		t = now // the machine's clock is off: use ours
	}
	flat := Flatten(m)
	f.mu.Lock()
	ms := f.ms[id]
	if ms == nil {
		f.mu.Unlock()
		return
	}
	f.heardLocked(ctx, ms, now)
	ms.latest = &m
	ms.samples = append(ms.samples, sample{t: t, v: flat})
	cut := 0
	for cut < len(ms.samples) && t.Sub(ms.samples[cut].t) > keepSamples {
		cut++
	}
	held := 0
	for i := len(ms.samples) - 1; i >= cut; i-- {
		if held += len(ms.samples[i].v); held > maxSampleValues {
			cut = i + 1
		}
	}
	ms.samples = ms.samples[cut:]
	if m.MemPressurePct != nil {
		ms.unmeasured, ms.unmeasuredAt = 0, time.Time{}
	} else {
		if !ms.unmeasuredAt.IsZero() { // capped: the time a machine is off doesn't count
			ms.unmeasured += min(now.Sub(ms.unmeasuredAt), 2*max(f.interval(), ms.interval))
		}
		ms.unmeasuredAt = now
	}
	flush, at := ms.minute.add(t, flat)
	disks, gpus := ms.latest.Disks, ms.latest.GPUs
	tempOK, pressureOK := m.CPU.TempC != nil, m.MemPressurePct != nil
	f.mu.Unlock()
	if flush != nil {
		b, _ := json.Marshal(flush)
		f.DB.ExecContext(ctx, `INSERT INTO machine_metrics(machine_id,t,data) VALUES(?,?,?) ON CONFLICT DO UPDATE SET data=excluded.data`, id, at.UnixMilli(), string(b))
		f.mu.Lock()
		if ms := f.ms[id]; ms != nil {
			f.saveLocked(ctx, ms)
		}
		f.mu.Unlock()
	}
	f.ensureThresholds(ctx, id, disks, gpus, tempOK, pressureOK)
	f.Hub.Publish("machine", map[string]any{"id": id})
}

// Average is the mean of metric key over the last window, with how much of
// the window the samples cover (0..1).
func (f *Fleet) Average(id int64, key string, window time.Duration) (avg, coverage float64, ok bool) {
	now := f.clock()
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.ms[id]
	if m == nil {
		return 0, 0, false
	}
	var sum float64
	var n int
	var first time.Time
	for _, s := range m.samples {
		if now.Sub(s.t) > window {
			continue
		}
		x, has := s.v[key]
		if !has {
			continue
		}
		if first.IsZero() {
			first = s.t
		}
		sum += x
		n++
	}
	if n == 0 {
		return 0, 0, false
	}
	span := now.Sub(first) + f.interval()
	return sum / float64(n), math.Min(1, span.Seconds()/window.Seconds()), true
}

// --- series for charts ---

type Point struct {
	T int64               `json:"t"`
	V map[string]*float64 `json:"v"`
}

type SeriesOut struct {
	Resolution string  `json:"resolution"`
	Points     []Point `json:"points"`
}

// Series reads stored metrics for a range: 24h at 1 min, 7d at 15 min, 30d at
// 1 h and 1y at 1 d (averaged from hourly rollups).
func (f *Fleet) Series(ctx context.Context, id int64, rng string, keys []string) (SeriesOut, error) {
	now := f.clock()
	var from time.Time
	var q string
	res, group := "1m", int64(0)
	switch rng {
	case "", "24h":
		from = now.Add(-24 * time.Hour)
		q = `SELECT t,data FROM machine_metrics WHERE machine_id=? AND t>=? ORDER BY t`
	case "7d":
		from, res = now.Add(-7*24*time.Hour), "15m"
		q = `SELECT t,data FROM machine_rollups WHERE machine_id=? AND res=900 AND t>=? ORDER BY t`
	case "30d":
		from, res = now.Add(-30*24*time.Hour), "1h"
		q = `SELECT t,data FROM machine_rollups WHERE machine_id=? AND res=3600 AND t>=? ORDER BY t`
	case "1y":
		from, res, group = now.Add(-365*24*time.Hour), "1d", 24*3600*1000
		q = `SELECT t,data FROM machine_rollups WHERE machine_id=? AND res=3600 AND t>=? ORDER BY t`
	default:
		return SeriesOut{}, fmt.Errorf("invalid_range")
	}
	rows, err := f.DB.QueryContext(ctx, q, id, from.UnixMilli())
	if err != nil {
		return SeriesOut{}, err
	}
	defer rows.Close()
	want := map[string]bool{}
	for _, k := range keys {
		want[k] = true
	}
	type acc struct {
		sum map[string]float64
		n   map[string]int
	}
	buckets := map[int64]*acc{}
	var order []int64
	for rows.Next() {
		var t int64
		var data string
		if rows.Scan(&t, &data) != nil {
			continue
		}
		var v map[string]float64
		if json.Unmarshal([]byte(data), &v) != nil {
			continue
		}
		if group > 0 {
			t -= t % group
		}
		a := buckets[t]
		if a == nil {
			a = &acc{sum: map[string]float64{}, n: map[string]int{}}
			buckets[t] = a
			order = append(order, t)
		}
		for k, x := range v {
			if len(want) == 0 || want[k] {
				a.sum[k] += x
				a.n[k]++
			}
		}
	}
	sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })
	out := SeriesOut{Resolution: res, Points: make([]Point, 0, len(order))}
	for _, t := range order {
		a := buckets[t]
		p := Point{T: t, V: map[string]*float64{}}
		for _, k := range keys {
			p.V[k] = nil
		}
		for k, s := range a.sum {
			x := s / float64(a.n[k])
			p.V[k] = &x
		}
		out.Points = append(out.Points, p)
	}
	return out, rows.Err()
}

// --- compaction ---

func (f *Fleet) compactLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		f.Compact(ctx)
		f.pruneEgress(ctx)
		f.pruneSmart(ctx)
		f.pruneJobs(ctx)
	}
}

// Compact rebuilds recent 15 min and 1 h rollups from the per-minute rows and
// drops what is past its retention: minutes 48 h, 15 min 30 days, 1 h 1 year.
func (f *Fleet) Compact(ctx context.Context) {
	now := f.clock()
	for _, res := range []int64{900, 3600} {
		from := now.Add(-3 * time.Hour).UnixMilli()
		from -= from % (res * 1000)
		rows, err := f.DB.QueryContext(ctx, `SELECT machine_id,t,data FROM machine_metrics WHERE t>=?`, from)
		if err != nil {
			continue
		}
		type key struct{ m, t int64 }
		sums := map[key]map[string]float64{}
		ns := map[key]map[string]int{}
		for rows.Next() {
			var mid, t int64
			var data string
			if rows.Scan(&mid, &t, &data) != nil {
				continue
			}
			var v map[string]float64
			if json.Unmarshal([]byte(data), &v) != nil {
				continue
			}
			k := key{mid, t - t%(res*1000)}
			if sums[k] == nil {
				sums[k], ns[k] = map[string]float64{}, map[string]int{}
			}
			for name, x := range v {
				sums[k][name] += x
				ns[k][name]++
			}
		}
		rows.Close()
		for k, s := range sums {
			avg := map[string]float64{}
			for name, x := range s {
				avg[name] = x / float64(ns[k][name])
			}
			b, _ := json.Marshal(avg)
			f.DB.ExecContext(ctx, `INSERT INTO machine_rollups(machine_id,res,t,data) VALUES(?,?,?,?) ON CONFLICT DO UPDATE SET data=excluded.data`, k.m, res, k.t, string(b))
		}
	}
	f.DB.ExecContext(ctx, `DELETE FROM machine_metrics WHERE t<?`, now.Add(-48*time.Hour).UnixMilli())
	f.DB.ExecContext(ctx, `DELETE FROM machine_rollups WHERE res=900 AND t<?`, now.Add(-30*24*time.Hour).UnixMilli())
	f.DB.ExecContext(ctx, `DELETE FROM machine_rollups WHERE res=3600 AND t<?`, now.Add(-365*24*time.Hour).UnixMilli())
	f.DB.ExecContext(ctx, `DELETE FROM idempotency WHERE created_at<?`, now.Add(-24*time.Hour).UnixMilli())
	f.DB.ExecContext(ctx, `DELETE FROM enroll_tokens WHERE expires_at<? AND used_at IS NULL`, now.Add(-7*24*time.Hour).UnixMilli())
}

// ParseKeys reads ?metrics=cpu,mem,gpu0.busy.
func ParseKeys(s string) []string {
	var out []string
	for _, k := range strings.Split(s, ",") {
		if k = strings.TrimSpace(k); k != "" && len(k) < 200 {
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		out = []string{"cpu", "mem"}
	}
	return out
}
