package fleet

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/review"
)

// Helpers for FARRANEST_DEMO=1: the demo builds machines as if agents had reported.

type DemoMachine struct {
	Name, Hostname, OS, OSVersion, Chassis, Arch, Power, Approval, AgentVersion string
	Local                                                                       bool
	Fingerprint                                                                 string
	LastSeen, ByeAt                                                             time.Time
	Latest                                                                      *agentproto.Metrics
	Units                                                                       []agentproto.Unit
	Addrs                                                                       []agentproto.Addr
	Gateway                                                                     string
}

var demoFeatures = []string{agentproto.FeatureTaskTriggers, agentproto.FeatureResticInit, agentproto.FeatureChecks, agentproto.FeatureLook, agentproto.FeatureEdit, agentproto.FeatureCommandsOff}

// demoCommands: the machine the demo answers for also runs commands.
var demoCommands = append(slices.Clone(demoFeatures[:len(demoFeatures)-1]), agentproto.FeatureCommands)

// PutDemoMachine stores a machine with the state given.
func (f *Fleet) PutDemoMachine(ctx context.Context, d DemoMachine) (int64, error) {
	m := &mstate{name: d.Name, hostname: d.Hostname, os: d.OS, osVersion: d.OSVersion, chassis: d.Chassis, arch: d.Arch, version: d.AgentVersion,
		power: d.Power, local: d.Local, fingerprint: d.Fingerprint, approval: d.Approval, latest: d.Latest, units: d.Units,
		addrs: d.Addrs, gateway: d.Gateway}
	if m.approval == "pending" {
		m.status = "pending"
	}
	if m.os == "linux" {
		m.features = demoFeatures
	}
	if err := f.create(ctx, m); err != nil {
		return 0, err
	}
	m.lastSeen, m.byeAt = d.LastSeen, d.ByeAt
	if !d.ByeAt.IsZero() {
		m.status, m.statusSince = "off", d.ByeAt
	}
	f.mu.Lock()
	f.ms[m.id] = m
	f.saveLocked(ctx, m)
	sameName := f.sameNameLocked(m)
	f.mu.Unlock()
	switch m.approval {
	case "approved":
		f.ensureMonitor(ctx, m.id)
		if d.Latest != nil {
			f.ensureThresholds(ctx, m.id, d.Latest.Disks, d.Latest.GPUs, d.Latest.CPU.TempC != nil, d.Latest.MemPressurePct != nil)
		}
	case "pending":
		f.Review.NeedsApproval(ctx, "machine", m.id, fmt.Sprintf("Trust %s?", m.name),
			trustSummary(d.OSVersion, d.Arch, d.Fingerprint, sameName),
			review.NewAction("machine", map[string]any{"machineId": m.id, "fingerprint": m.fingerprint}))
	}
	return m.id, nil
}

// SetAddrs stores a machine's addresses and gateway as if its agent had sent them.
func (f *Fleet) SetAddrs(ctx context.Context, id int64, addrs []agentproto.Addr, gateway string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m := f.ms[id]; m != nil {
		m.addrs, m.gateway = f.claimAddrsLocked(m, addrs), gateway
		f.saveLocked(ctx, m)
	}
}

// AttachPeer marks a machine as connected through p.
func (f *Fleet) AttachPeer(ctx context.Context, id int64, p Peer) {
	f.mu.Lock()
	if m := f.ms[id]; m != nil && (m.features == nil || slices.Contains(m.features, agentproto.FeatureCommandsOff)) { // nil: a restarted demo, features are not stored
		m.features = demoCommands
	}
	f.mu.Unlock()
	f.attach(ctx, id, p, agentproto.Inventory{})
}

// StartHost begins reading the host's Docker (Start does it when Host is set
// beforehand; the demo sets it after seeding).
func (f *Fleet) StartHost(ctx context.Context) {
	if f.Host != nil {
		go f.hostLoop(ctx)
	}
}

// BackfillMetrics writes history as if the machine had reported: minutes for
// the last 26 h, 15-minute rollups for 30 days, hourly for a year, and the
// last 2 h of samples in memory (thresholds read those). gen returns false
// when the machine was off.
func (f *Fleet) BackfillMetrics(ctx context.Context, id int64, now time.Time, gen func(t time.Time) (agentproto.Metrics, bool)) error {
	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ins := func(q string, args ...any) error {
		_, err := tx.ExecContext(ctx, q, args...)
		return err
	}
	put := func(t time.Time, res int64) error {
		m, ok := gen(t)
		if !ok {
			return nil
		}
		b, _ := json.Marshal(Flatten(m))
		if res == 0 {
			return ins(`INSERT OR REPLACE INTO machine_metrics(machine_id,t,data) VALUES(?,?,?)`, id, t.UnixMilli(), string(b))
		}
		return ins(`INSERT OR REPLACE INTO machine_rollups(machine_id,res,t,data) VALUES(?,?,?,?)`, id, res, t.UnixMilli(), string(b))
	}
	start := now.Truncate(time.Minute)
	for t := start.Add(-26 * time.Hour); !t.After(start); t = t.Add(time.Minute) {
		if err := put(t, 0); err != nil {
			return err
		}
	}
	for t := now.Truncate(15 * time.Minute).Add(-30 * 24 * time.Hour); t.Before(now); t = t.Add(15 * time.Minute) {
		if err := put(t, 900); err != nil {
			return err
		}
	}
	for t := now.Truncate(time.Hour).Add(-365 * 24 * time.Hour); t.Before(now); t = t.Add(time.Hour) {
		if err := put(t, 3600); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.ms[id]
	if m == nil {
		return nil
	}
	for t := now.Add(-keepSamples); !t.After(now); t = t.Add(10 * time.Second) {
		if mt, ok := gen(t); ok {
			m.samples = append(m.samples, sample{t: t, v: Flatten(mt)})
		}
	}
	return nil
}

// BackfillSmart writes 30 days of disk readings (one every 30 min, as the
// agent does) and then ingests the last one, which creates the monitors.
func (f *Fleet) BackfillSmart(ctx context.Context, id int64, now time.Time, gen func(t time.Time) agentproto.SmartReport) error {
	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	start := now.Truncate(30 * time.Minute)
	for t := start.Add(-30 * 24 * time.Hour); t.Before(start); t = t.Add(30 * time.Minute) {
		for _, d := range gen(t).Disks {
			c, _ := json.Marshal(d.Counters)
			if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO smart_history(machine_id,disk_id,t,temp,counters) VALUES(?,?,?,?,?)`, id, d.ID, t.UnixMilli(), d.TempC, string(c)); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	f.IngestSmart(ctx, id, gen(now))
	return nil
}
