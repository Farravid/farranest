package fleet

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// System packages (apt): what an upgrade would install, whether a reboot is
// pending and what was installed. Farranest only reads them; installing is the
// machine's own job (unattended-upgrades, update scripts), and those jobs
// show up as "update" jobs.

// IngestPackages stores the machine's package report and its apt history.
func (f *Fleet) IngestPackages(ctx context.Context, id int64, r agentproto.PackagesReport) {
	now := f.clock()
	f.mu.Lock()
	m := f.ms[id]
	if m == nil || m.approval != "approved" {
		f.mu.Unlock()
		return
	}
	f.mu.Unlock()
	hist := r.History
	r.History = nil
	if r.Pending == nil {
		r.Pending = []agentproto.PendingPkg{}
	}
	var last *agentproto.AptRun
	if n := len(hist); n > 0 {
		l := hist[n-1]
		last = &l
	}
	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	b, _ := json.Marshal(r)
	tx.ExecContext(ctx, `INSERT INTO packages(machine_id,data,updated_at) VALUES(?,?,?)
		ON CONFLICT(machine_id) DO UPDATE SET data=excluded.data, updated_at=excluded.updated_at`, id, string(b), now.UnixMilli())
	for _, h := range hist {
		if h.Start <= 0 {
			continue
		}
		hb, _ := json.Marshal(h)
		tx.ExecContext(ctx, `INSERT INTO apt_runs(machine_id,start,data) VALUES(?,?,?)
			ON CONFLICT(machine_id,start) DO UPDATE SET data=excluded.data`, id, h.Start, string(hb))
	}
	if tx.Commit() != nil {
		return
	}
	f.mu.Lock()
	if m := f.ms[id]; m != nil {
		m.pkgs, m.pkgsAt = &r, now
		if last != nil {
			m.lastApt = last
		}
	}
	f.mu.Unlock()
	f.Hub.Publish("packages", map[string]any{"machineId": id})
}

// PackagesView is one machine on the "System" tab of Updates.
type PackagesView struct {
	MachineID     int64     `json:"machineId"`
	MachineName   string    `json:"machineName"`
	MachineStatus string    `json:"machineStatus"`
	OS            string    `json:"os"`
	OSVersion     string    `json:"osVersion"`
	UpdatedAt     time.Time `json:"updatedAt"`
	// Reported: false when the agent never sent packages (not Linux, an old
	// agent, a system without apt).
	Reported       bool               `json:"reported"`
	Manager        string             `json:"manager,omitempty"`
	ListsAt        int64              `json:"listsAt,omitempty"`
	Pending        int                `json:"pending"`
	Security       int                `json:"security"`
	RebootRequired bool               `json:"rebootRequired"`
	Kernel         KernelView         `json:"kernel"`
	LastRun        *agentproto.AptRun `json:"lastRun"`
	UpdateJobs     []JobView          `json:"updateJobs"`
}

type KernelView struct {
	Running string `json:"running"`
	Newest  string `json:"newest"`
}

// PackagesDetail adds the pending list and the apt history.
type PackagesDetail struct {
	PackagesView
	PendingPkgs []agentproto.PendingPkg `json:"pendingPkgs"`
	RebootPkgs  []string                `json:"rebootPkgs"`
	History     []agentproto.AptRun     `json:"history"` // newest first, a year
	Errors      []string                `json:"errors"`
}

func (f *Fleet) packagesViewLocked(m *mstate, jobs []JobView, now time.Time) PackagesView {
	v := PackagesView{MachineID: m.id, MachineName: m.name, MachineStatus: f.rawLocked(m, now), OS: m.os, OSVersion: m.osVersion,
		UpdatedAt: m.pkgsAt, LastRun: m.lastApt, UpdateJobs: []JobView{}}
	for _, j := range jobs {
		if j.MachineID == m.id {
			v.UpdateJobs = append(v.UpdateJobs, j)
		}
	}
	if p := m.pkgs; p != nil {
		v.Reported, v.Manager, v.ListsAt, v.Pending, v.RebootRequired = true, p.Manager, p.ListsAt, len(p.Pending), p.RebootRequired
		v.Kernel = KernelView{p.Kernel.Running, p.Kernel.Newest}
		for _, x := range p.Pending {
			if x.Security {
				v.Security++
			}
		}
	}
	return v
}

// Packages lists every machine with its package state and update jobs.
func (f *Fleet) Packages() []PackagesView {
	jobs := f.Jobs("update")
	now := f.clock()
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []PackagesView{}
	for _, m := range f.sortedLocked() {
		if m.measuresOnly() {
			continue // its agent never reports packages
		}
		out = append(out, f.packagesViewLocked(m, jobs, now))
	}
	return out
}

// MachinePackages is one machine's pending packages and a year of history.
func (f *Fleet) MachinePackages(ctx context.Context, id int64) (PackagesDetail, error) {
	jobs := f.Jobs("update")
	now := f.clock()
	f.mu.Lock()
	m := f.ms[id]
	if m == nil || m.approval != "approved" {
		f.mu.Unlock()
		return PackagesDetail{}, sql.ErrNoRows
	}
	out := PackagesDetail{PackagesView: f.packagesViewLocked(m, jobs, now), PendingPkgs: []agentproto.PendingPkg{}, RebootPkgs: []string{}, History: []agentproto.AptRun{}, Errors: []string{}}
	if p := m.pkgs; p != nil {
		out.PendingPkgs = append(out.PendingPkgs, p.Pending...)
		out.RebootPkgs = append(out.RebootPkgs, p.RebootPkgs...)
		out.Errors = append(out.Errors, p.Errors...)
	}
	f.mu.Unlock()
	rows, err := f.DB.QueryContext(ctx, `SELECT data FROM apt_runs WHERE machine_id=? AND start>=? ORDER BY start DESC`, id, now.Add(-jobKeep).UnixMilli())
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		var r agentproto.AptRun
		if rows.Scan(&s) == nil && json.Unmarshal([]byte(s), &r) == nil {
			out.History = append(out.History, r)
		}
	}
	return out, rows.Err()
}

func (f *Fleet) loadPackages(ctx context.Context) error {
	rows, err := f.DB.QueryContext(ctx, `SELECT machine_id,data,updated_at FROM packages`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type got struct {
		r  agentproto.PackagesReport
		at time.Time
	}
	loaded := map[int64]got{}
	for rows.Next() {
		var id, at int64
		var data string
		var r agentproto.PackagesReport
		if rows.Scan(&id, &data, &at) == nil && json.Unmarshal([]byte(data), &r) == nil {
			loaded[id] = got{r, time.UnixMilli(at)}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	last := map[int64]agentproto.AptRun{}
	lr, err := f.DB.QueryContext(ctx, `SELECT a.machine_id,a.data FROM apt_runs a JOIN (SELECT machine_id, max(start) s FROM apt_runs GROUP BY machine_id) b ON a.machine_id=b.machine_id AND a.start=b.s`)
	if err != nil {
		return err
	}
	defer lr.Close()
	for lr.Next() {
		var id int64
		var data string
		var r agentproto.AptRun
		if lr.Scan(&id, &data) == nil && json.Unmarshal([]byte(data), &r) == nil {
			last[id] = r
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, g := range loaded {
		if m := f.ms[id]; m != nil {
			r := g.r
			m.pkgs, m.pkgsAt = &r, g.at
		}
	}
	for id, r := range last {
		if m := f.ms[id]; m != nil {
			r := r
			m.lastApt = &r
		}
	}
	return lr.Err()
}
