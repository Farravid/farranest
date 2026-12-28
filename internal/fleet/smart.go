package fleet

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/uptime"
)

// Disk health (SMART). The agent reads its disks every 30 min; the hub keeps
// the last reading of each one and a year of history, and one "smart"
// monitor per disk judges it (ARCHITECTURE.md, "Disk health").
const (
	// SmartStale: an older reading tells nothing about now (a disk asleep is
	// not read, an agent may be down): the monitor is inconclusive.
	SmartStale = 6 * time.Hour
	// SmartRise: a counter that rose within this window warns. The warning
	// ends on its own once a whole window passes without it rising again, so
	// the next rise alerts again instead of hiding behind an old one.
	SmartRise   = 24 * time.Hour
	smartForget = 30 * 24 * time.Hour  // a disk not seen this long is forgotten
	smartKeep   = 365 * 24 * time.Hour // history
	// Readings older than smartFull keep one per smartThin: a year at the
	// agent's 5 minutes would be ~130 MB for a machine with four disks.
	smartFull = 7 * 24 * time.Hour
	smartThin = time.Hour
)

// smartRising are the counters whose rise means damage, with what it means.
var smartRising = []struct{ key, format string }{
	{"reallocated", "Reallocated sectors: from %d to %d in the last 24 h"},
	{"pending", "Sectors pending reallocation: from %d to %d in the last 24 h"},
	{"uncorrectable", "Uncorrectable sectors: from %d to %d in the last 24 h"},
	{"reportedUncorrect", "Uncorrectable read errors: from %d to %d in the last 24 h"},
	{"mediaErrors", "Media integrity errors: from %d to %d in the last 24 h"},
	{"crc", "CRC errors on the connection: from %d to %d in the last 24 h. It is usually the SATA cable or connector, not the disk"},
}

type smartDisk struct {
	agentproto.SmartDisk
	updated time.Time
}

// IngestSmart stores one reading of the machine's disks and gives each new
// disk its monitor.
func (f *Fleet) IngestSmart(ctx context.Context, id int64, r agentproto.SmartReport) {
	now := f.clock()
	at := time.UnixMilli(r.At)
	if r.At == 0 || at.After(now.Add(time.Minute)) {
		at = now
	}
	f.mu.Lock()
	m := f.ms[id]
	if m == nil || m.approval != "approved" {
		f.mu.Unlock()
		return
	}
	m.smartErrors = r.Errors
	byID := map[string]int{}
	for i, d := range m.smart {
		byID[d.ID] = i
	}
	var disks []agentproto.SmartDisk
	recent := map[string]bool{}
	for _, d := range r.Disks {
		if d.ID == "" {
			continue
		}
		if _, ok := byID[d.ID]; !ok && len(m.smart) >= maxDisks {
			continue
		}
		disks = append(disks, d)
		if i, ok := byID[d.ID]; ok {
			if m.smart[i].updated.After(at) {
				recent[d.ID] = true
				continue // an older reading sent again after a reconnect
			}
			recent[d.ID] = at.Sub(m.smart[i].updated) < smartGap
			m.smart[i] = smartDisk{d, at}
		} else {
			byID[d.ID] = len(m.smart)
			m.smart = append(m.smart, smartDisk{d, at})
		}
	}
	sortSmart(m.smart)
	f.mu.Unlock()

	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	for _, d := range disks {
		b, _ := json.Marshal(d)
		c, _ := json.Marshal(d.Counters)
		tx.ExecContext(ctx, `INSERT INTO smart_disks(machine_id,disk_id,data,updated_at) VALUES(?,?,?,?)
			ON CONFLICT(machine_id,disk_id) DO UPDATE SET data=excluded.data, updated_at=excluded.updated_at WHERE excluded.updated_at>=updated_at`,
			id, d.ID, string(b), at.UnixMilli())
		if recent[d.ID] {
			continue
		}
		tx.ExecContext(ctx, `INSERT INTO smart_history(machine_id,disk_id,t,temp,counters) VALUES(?,?,?,?,?) ON CONFLICT DO NOTHING`,
			id, d.ID, at.UnixMilli(), d.TempC, string(c))
	}
	if tx.Commit() != nil {
		return
	}
	f.ensureSmartMonitors(ctx, id, disks)
	f.Hub.Publish("machine", map[string]any{"id": id})
}

func sortSmart(ds []smartDisk) {
	sort.Slice(ds, func(i, j int) bool { return ds[i].Device < ds[j].Device })
}

func smartRef(machine int64, disk string) string { return fmt.Sprintf("%d:%s", machine, disk) }

func diskLabel(d agentproto.SmartDisk) string {
	return fmt.Sprintf("disk %s (%s)", d.Model, strings.TrimPrefix(d.Device, "/dev/"))
}

// ensureSmartMonitors gives each disk a monitor under the machine's. One a
// person removed is remembered and not created again.
func (f *Fleet) ensureSmartMonitors(ctx context.Context, id int64, disks []agentproto.SmartDisk) {
	f.mu.Lock()
	m := f.ms[id]
	if m == nil {
		f.mu.Unlock()
		return
	}
	name := m.name
	f.mu.Unlock()
	have := map[string]bool{}
	views := f.Engine.Views()
	create := f.monitorCreator(ctx, id, views)
	for _, v := range views {
		if v.Type == "smart" && v.MachineID == id {
			have[v.Target] = true
		}
	}
	var parent int64
	for _, d := range disks {
		if d.ID == "" || have[d.ID] || review.Ignored(ctx, f.DB, "smart", smartRef(id, d.ID)) {
			continue
		}
		if parent == 0 {
			if parent = f.ensureMonitor(ctx, id); parent == 0 {
				return
			}
		}
		_, err := create(uptime.Config{
			Name: name + " · " + diskLabel(d), Type: "smart", Target: d.ID, MachineID: id,
			// The reading changes every 30 min; a check every 5 is plenty, and
			// one confirmation is enough: the disk itself is the witness.
			Interval: 300, Retries: 1, RetryInterval: 60, Notify: true, System: true, ParentIDs: []int64{parent},
		})
		if errors.Is(err, errMonitorCap) {
			return
		}
		if err != nil {
			f.Log.Warn("disk monitor", "disk", d.ID, "err", err)
		}
	}
}

func (f *Fleet) probeSmart(ctx context.Context, cfg uptime.Config) uptime.Observation {
	now := f.clock()
	f.mu.Lock()
	m := f.ms[cfg.MachineID]
	raw := ""
	var disk *smartDisk
	if m != nil {
		raw = f.rawLocked(m, now)
		for _, d := range m.smart {
			if d.ID == cfg.Target {
				d := d
				disk = &d
			}
		}
	}
	f.mu.Unlock()
	switch {
	case raw != "up":
		return uptime.Observation{At: now, Outcome: uptime.OutcomeInconclusive, Message: "The machine is not reporting right now"}
	case disk == nil:
		return uptime.Observation{At: now, Outcome: uptime.OutcomeInconclusive, Message: "No SMART reading of this disk yet"}
	case now.Sub(disk.updated) > SmartStale:
		return uptime.Observation{At: now, Outcome: uptime.OutcomeInconclusive,
			Message: fmt.Sprintf("No SMART reading for %s (the disk is asleep or the agent no longer sees it)", uptime.HumanDuration(now.Sub(disk.updated)))}
	}
	return SmartObservation(disk.SmartDisk, f.smartWindow(ctx, cfg.MachineID, cfg.Target, now.Add(-SmartRise)), now)
}

// smartWindow: the counters of each reading since from, oldest first.
func (f *Fleet) smartWindow(ctx context.Context, machine int64, disk string, from time.Time) []map[string]int64 {
	rows, err := f.DB.QueryContext(ctx, `SELECT counters FROM smart_history WHERE machine_id=? AND disk_id=? AND t>=? ORDER BY t`, machine, disk, from.UnixMilli())
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []map[string]int64
	for rows.Next() {
		var s string
		var c map[string]int64
		if rows.Scan(&s) == nil && json.Unmarshal([]byte(s), &c) == nil {
			out = append(out, c)
		}
	}
	return out
}

// SmartObservation judges a disk from its last reading and the readings of
// the last SmartRise (pure, for tests):
//   - failed: the disk says it is failing, or its NVMe spare is under its own
//     threshold → down;
//   - a damage counter rose, the spare dropped, the wear passed 90 %, an
//     eMMC warns of its end of life or the last self-test failed → degraded;
//   - a temperature warning alone is only mentioned: some firmwares raise it
//     on false readings.
func SmartObservation(d agentproto.SmartDisk, window []map[string]int64, now time.Time) uptime.Observation {
	o := uptime.Observation{At: now, Outcome: uptime.OutcomeOK}
	var fail, warn []string
	if d.Health == "failed" {
		fail = append(fail, failedWhy(d))
	}
	c := d.Counters
	spare, okS := c["spare"]
	thr, okT := c["spareThreshold"]
	if okS && okT && thr > 0 && spare < thr {
		fail = append(fail, fmt.Sprintf("Only %d %% of spare capacity is left, below its minimum (%d %%)", spare, thr))
	}
	for _, r := range smartRising {
		cur, ok := c[r.key]
		if !ok {
			continue
		}
		lo, seen := cur, false
		for _, w := range window {
			if v, ok := w[r.key]; ok && (!seen || v < lo) {
				lo, seen = v, true
			}
		}
		if seen && cur > lo {
			warn = append(warn, fmt.Sprintf(r.format, lo, cur))
		}
	}
	if okS {
		hi := spare
		for _, w := range window {
			if v, ok := w["spare"]; ok && v > hi {
				hi = v
			}
		}
		if hi > spare {
			warn = append(warn, fmt.Sprintf("Spare capacity dropped from %d %% to %d %% in the last 24 h", hi, spare))
		}
	}
	if u, ok := c["percentUsed"]; ok && u >= 90 {
		warn = append(warn, fmt.Sprintf("It has used %d %% of its life", u))
	}
	for _, k := range []string{"lifeTimeA", "lifeTimeB"} {
		if v, ok := c[k]; ok && v >= 10 {
			warn = append(warn, "The eMMC estimates it has used over 90 % of its life")
			break
		}
	}
	for _, w := range d.Warnings {
		switch w {
		case "eol_warning":
			warn = append(warn, "The eMMC warns it is nearing the end of its life")
		case "selftest_failed":
			if d.SelfTest != nil {
				warn = append(warn, fmt.Sprintf("The last self-test failed: %s", d.SelfTest.Result))
			}
		}
	}
	switch {
	case len(fail) > 0:
		o.Outcome, o.Kind = uptime.OutcomeFail, "smart_failed"
		o.Message = fmt.Sprintf("%s. Back up what it holds and consider replacing it.", strings.Join(append(fail, warn...), "; "))
	case len(warn) > 0:
		o.Outcome, o.Kind = uptime.OutcomeDegraded, "smart_warning"
		o.Message = strings.Join(warn, "; ")
	default:
		o.Message = smartSummary(d)
	}
	return o
}

func failedWhy(d agentproto.SmartDisk) string {
	for _, a := range d.Attributes {
		if a.Failing == "now" {
			return fmt.Sprintf("Attribute %s is below its threshold", a.Name)
		}
	}
	if cw, ok := d.Counters["criticalWarning"]; ok && cw != 0 {
		var bits []string
		for bit, what := range map[int64]string{0x01: "spare below minimum", 0x04: "degraded reliability", 0x08: "read-only mode", 0x10: "volatile memory backup failed"} {
			if cw&bit != 0 {
				bits = append(bits, what)
			}
		}
		sort.Strings(bits)
		return fmt.Sprintf("The disk warns: %s", strings.Join(bits, ", "))
	}
	if d.Counters["preEOL"] == 3 {
		return "The eMMC warns of urgent end of life"
	}
	return "The disk itself reports its SMART self-assessment as failed"
}

func smartSummary(d agentproto.SmartDisk) string {
	parts := []string{"Healthy"}
	if d.TempC != nil {
		parts = append(parts, fmt.Sprintf("%.0f °C", *d.TempC))
	}
	if d.PowerOnHours != nil {
		parts = append(parts, fmt.Sprintf("%d h powered on", *d.PowerOnHours))
	}
	if u, ok := d.Counters["percentUsed"]; ok {
		parts = append(parts, fmt.Sprintf("%d %% of life used", u))
	}
	s := strings.Join(parts, " · ")
	for _, w := range d.Warnings {
		if w == "temperature" {
			s += ". The disk flags a temperature warning; on its own it raises no alert: some firmwares report it with false readings"
		}
	}
	return s
}

// --- API views ---

// SmartPoint is one reading in a disk's history.
type SmartPoint struct {
	T        int64            `json:"t"`
	TempC    *float64         `json:"tempC"`
	Counters map[string]int64 `json:"counters"`
}

type SmartDiskView struct {
	agentproto.SmartDisk
	UpdatedAt time.Time     `json:"updatedAt"`
	MonitorID int64         `json:"monitorId,omitempty"`
	Status    uptime.Status `json:"status"`
	Message   string        `json:"message"`
	History   []SmartPoint  `json:"history"`
}

type SmartView struct {
	Disks  []SmartDiskView `json:"disks"`
	Errors []string        `json:"errors"`
}

// SmartSummary is a disk in the machine view.
type SmartSummary struct {
	ID       string        `json:"id"`
	Device   string        `json:"device"`
	Model    string        `json:"model"`
	Health   string        `json:"health"`
	TempC    *float64      `json:"tempC"`
	Status   uptime.Status `json:"status"`
	Warnings []string      `json:"warnings,omitempty"`
}

func smartMonitors(id int64, views []uptime.View) map[string]uptime.View {
	out := map[string]uptime.View{}
	for i := range views {
		if v := &views[i]; v.Type == "smart" && v.MachineID == id {
			out[v.Target] = *v
		}
	}
	return out
}

// Smart returns the machine's disks with their history over rng (thinned
// to about 300 points).
func (f *Fleet) Smart(ctx context.Context, id int64, rng time.Duration) (SmartView, error) {
	f.mu.Lock()
	m := f.ms[id]
	if m == nil {
		f.mu.Unlock()
		return SmartView{}, sql.ErrNoRows
	}
	disks := append([]smartDisk(nil), m.smart...)
	out := SmartView{Disks: []SmartDiskView{}, Errors: append([]string{}, m.smartErrors...)}
	f.mu.Unlock()
	mons := smartMonitors(id, f.Engine.Views())
	from := f.clock().Add(-rng)
	for _, d := range disks {
		v := SmartDiskView{SmartDisk: d.SmartDisk, UpdatedAt: d.updated, Status: uptime.StatusUnknown, History: f.smartHistory(ctx, id, d.ID, from, rng/300)}
		if mv, ok := mons[d.ID]; ok {
			v.MonitorID, v.Status, v.Message = mv.ID, mv.Status, mv.LastMessage
		}
		out.Disks = append(out.Disks, v)
	}
	return out, nil
}

// smartHistory: one point per bucket (the last reading in it).
func (f *Fleet) smartHistory(ctx context.Context, machine int64, disk string, from time.Time, bucket time.Duration) []SmartPoint {
	out := []SmartPoint{}
	rows, err := f.DB.QueryContext(ctx, `SELECT t,temp,counters FROM smart_history WHERE machine_id=? AND disk_id=? AND t>=? ORDER BY t`, machine, disk, from.UnixMilli())
	if err != nil {
		return out
	}
	defer rows.Close()
	b := bucket.Milliseconds()
	for rows.Next() {
		var p SmartPoint
		var c string
		if rows.Scan(&p.T, &p.TempC, &c) != nil {
			continue
		}
		json.Unmarshal([]byte(c), &p.Counters)
		if n := len(out); n > 0 && b > 0 && p.T/b == out[n-1].T/b {
			out[n-1] = p
			continue
		}
		out = append(out, p)
	}
	return out
}

// smartSummaryLocked: the disks for the machine view.
func smartSummaries(ds []smartDisk, mons map[string]uptime.View) []SmartSummary {
	out := make([]SmartSummary, 0, len(ds))
	for _, d := range ds {
		s := SmartSummary{ID: d.ID, Device: d.Device, Model: d.Model, Health: d.Health, TempC: d.TempC, Status: uptime.StatusUnknown, Warnings: d.Warnings}
		if v, ok := mons[d.ID]; ok {
			s.Status = v.Status
		}
		out = append(out, s)
	}
	return out
}

// --- persistence ---

func (f *Fleet) loadSmart(ctx context.Context) error {
	rows, err := f.DB.QueryContext(ctx, `SELECT machine_id,data,updated_at FROM smart_disks`)
	if err != nil {
		return err
	}
	defer rows.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	for rows.Next() {
		var id, at int64
		var data string
		var d agentproto.SmartDisk
		if rows.Scan(&id, &data, &at) != nil || json.Unmarshal([]byte(data), &d) != nil {
			continue
		}
		if m := f.ms[id]; m != nil {
			m.smart = append(m.smart, smartDisk{d, time.UnixMilli(at)})
		}
	}
	for _, m := range f.ms {
		sortSmart(m.smart)
	}
	return rows.Err()
}

// pruneSmart drops history older than a year, and forgets a disk (and its
// monitor) not read for 30 days while the machine read others: it was taken
// out.
func (f *Fleet) pruneSmart(ctx context.Context) {
	now := f.clock()
	f.DB.ExecContext(ctx, `DELETE FROM smart_history WHERE t<?`, now.Add(-smartKeep).UnixMilli())
	if now.Sub(f.smartThinned) >= 24*time.Hour { // it reads the whole history
		f.smartThinned = now
		full, thin := now.Add(-smartFull).UnixMilli(), smartThin.Milliseconds()
		f.DB.ExecContext(ctx, `DELETE FROM smart_history WHERE t<? AND rowid NOT IN (
			SELECT min(rowid) FROM smart_history WHERE t<? GROUP BY machine_id, disk_id, t/?)`, full, full, thin)
	}
	type gone struct {
		machine int64
		disk    string
	}
	var old []gone
	f.mu.Lock()
	for id, m := range f.ms {
		var last time.Time
		for _, d := range m.smart {
			if d.updated.After(last) {
				last = d.updated
			}
		}
		keep := m.smart[:0]
		for _, d := range m.smart {
			if d.updated.Before(last.Add(-smartForget)) {
				old = append(old, gone{id, d.ID})
			} else {
				keep = append(keep, d)
			}
		}
		m.smart = keep
	}
	f.mu.Unlock()
	for _, g := range old {
		f.DB.ExecContext(ctx, `DELETE FROM smart_disks WHERE machine_id=? AND disk_id=?`, g.machine, g.disk)
		if v, ok := smartMonitors(g.machine, f.Engine.Views())[g.disk]; ok {
			f.Engine.Delete(ctx, v.ID)
		}
	}
}
