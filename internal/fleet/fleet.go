// Package fleet is the hub side of phase 2: machines and their agents,
// metrics, thresholds, containers and systemd units (docs/architecture/machines.md).
package fleet

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/uptime"
)

// Peer is a connected agent seen from the hub: it answers the closed command
// set. Real agents speak over the encrypted channel; the demo plugs in its own.
type Peer interface {
	Call(ctx context.Context, name string, args any) (json.RawMessage, error)
	Stream(ctx context.Context, name string, args any, fn func(agentproto.LogLine)) error
}

// HostDocker is Docker on the hub's own host: read through the socket proxy,
// actions through socket-proxy-ops.
type HostDocker interface {
	Snapshot(ctx context.Context) ([]agentproto.Container, error)
	Action(ctx context.Context, id, action string) error
	Logs(ctx context.Context, id string, n int) ([]agentproto.LogLine, error)
	Follow(ctx context.Context, id string, tail int, since int64, fn func(agentproto.LogLine)) error
	// What look.go reads of a container; internal/containers.
	Search(ctx context.Context, q agentproto.LookLogsArgs) (agentproto.LookLogs, error)
	Detail(ctx context.Context, name string) (*agentproto.LookContainer, error)
	Declared(ctx context.Context, name string) (compose, mounts []string, err error)
}

type Fleet struct {
	DB       *sql.DB
	Hub      *events.Hub
	Engine   *uptime.Engine
	Audit    *audit.Log
	Review   *review.Store
	Settings *settings.Service
	Box      *secrets.Box
	Host     HostDocker // nil: no Docker on this host
	Log      *slog.Logger
	Demo     bool
	// DockerAPI lists the hub's Docker API endpoints, which no check may reach.
	DockerAPI func() []string
	// dockerUnresolved are those that did not resolve at the last check.
	dockerUnresolved []string
	smartThinned     time.Time // last thinning of the SMART history
	// AgentDist holds the agent binaries the hub offers; the enrollment
	// command carries their hashes.
	AgentDist string
	// Interval is how often agents report (default 30 s).
	Interval time.Duration
	// Agents asks the update agent in its system modes (internal/agentes);
	// nil or an error means a review by rules.
	Agents perfiles.Runner

	key ed25519.PrivateKey
	mu  sync.Mutex
	ms  map[int64]*mstate
	// restarts tracks crash loops of remote containers between snapshots.
	restarts uptime.RestartTracker
	// Restarts is the one of the Docker checks (uptime.Checker).
	Restarts *uptime.RestartTracker
	now      func() time.Time
	// hostSearches counts the log searches running on the hub's own Docker.
	hostSearches atomic.Int32
	// refusedUID may not use the local agent socket: 0, root. The native
	// agent never runs as root, and farranest-scanner runs as root (without
	// capabilities): even with access to the socket it could not present
	// itself as this host.
	refusedUID int
	// hostPower is what HostPower answers, renewed by refreshStatuses.
	hostPower atomic.Pointer[map[int64]string]
	// connectSyncs are the task syncs attach starts; tests wait for them so a
	// late one doesn't land in the middle of what they check.
	connectSyncs sync.WaitGroup
	// taskSync holds one lock per machine: two task syncs sent at once can
	// reach the agent in either order and leave it with the older set.
	taskSync sync.Map // machine id → *sync.Mutex
}

type sample struct {
	t time.Time
	v map[string]float64
}

type mstate struct {
	id                                                    int64
	name, hostname, os, osVersion, chassis, arch, version string
	power                                                 string
	powerSet, local                                       bool
	nameSet                                               bool // a person named it: the agent's hostname doesn't rename it
	fingerprint                                           string
	pub                                                   []byte
	approval                                              string
	status                                                string
	statusSince                                           time.Time
	lastSeen, byeAt                                       time.Time
	monitorID                                             int64
	latest                                                *agentproto.Metrics
	samples                                               []sample
	minute                                                minuteAcc
	containers                                            []agentproto.Container
	containersAt                                          time.Time // since the hub started; not stored
	units                                                 []agentproto.Unit
	addrs                                                 []agentproto.Addr
	interval                                              time.Duration // the agent's, if it said
	gateway                                               string
	features                                              []string // what the agent said in its last hello
	peer                                                  Peer
	createdAt                                             time.Time
	knocked                                               time.Time // a pending agent's last attempt; not stored
	nextMessage                                           time.Time // throttle's allowance
	monitorCapSaid                                        bool
	pressureSet                                           bool            // pressureKey is in kv
	unmeasured                                            time.Duration   // of reports in a row without memory pressure, since the hub started
	unmeasuredAt                                          time.Time       // the last of them
	conn                                                  *conn           // the open connection, also after a goodbye
	disputes                                              []string        // address disputes not yet in the audit log
	disputeSaid                                           map[string]bool // those already there
	smart                                                 []smartDisk     // last reading of each disk, by device
	smartErrors                                           []string        // what the agent could not read
	jobs                                                  []*jobState     // backup and update jobs (jobs.go)
	stores                                                []agentproto.BackupStore
	jobErrors                                             []string
	jobsAt                                                time.Time
	jobsGen                                               int                        // reports received since the hub started (jobs.go)
	pkgs                                                  *agentproto.PackagesReport // without history (packages.go)
	pkgsAt                                                time.Time
	lastApt                                               *agentproto.AptRun
}

func (f *Fleet) clock() time.Time {
	if f.now != nil {
		return f.now()
	}
	return time.Now()
}

func (f *Fleet) interval() time.Duration {
	if f.Interval > 0 {
		return f.Interval
	}
	return 30 * time.Second
}

// Start loads machines and the hub identity, and runs the status, host
// Docker and compaction loops.
func (f *Fleet) Start(ctx context.Context) error {
	if f.ms == nil {
		f.ms = map[int64]*mstate{}
	}
	if err := f.loadKey(ctx); err != nil {
		return err
	}
	if err := f.load(ctx); err != nil {
		return err
	}
	if err := f.loadSmart(ctx); err != nil {
		return err
	}
	if err := f.loadJobs(ctx); err != nil {
		return err
	}
	if err := f.loadPackages(ctx); err != nil {
		return err
	}
	f.dropPlanInit(ctx)
	f.failCutRepoOps(ctx)
	if f.Audit != nil {
		f.registerUndo()
	}
	go f.statusLoop(ctx)
	go f.compactLoop(ctx)
	go f.reviewLoop(ctx)
	go f.repoLoop(ctx)
	if f.Host != nil {
		go f.hostLoop(ctx)
	}
	return nil
}

// KeyKV is the kv row of the hub's agent identity, sealed for KeyField.
const (
	KeyKV    = "agent_hub_key"
	KeyField = "kv.agent_hub_key"
)

// ErrWrongKey: the hub's identity does not open with FARRANEST_SECRET_KEY.
var ErrWrongKey = errors.New("FARRANEST_SECRET_KEY does not open the secrets of this database: start with the key it was made with (to change keys, set the old one in FARRANEST_SECRET_KEY_PREVIOUS)")

// loadKey reads (or creates) the hub's ed25519 identity, sealed at rest. A
// stored identity that does not open means the wrong FARRANEST_SECRET_KEY:
// the hub stops instead of making a new one, which would leave every agent
// unable to recognise it. Only the demo, whose key changes every run, makes
// a new one.
func (f *Fleet) loadKey(ctx context.Context) error {
	var sealed string
	err := f.DB.QueryRowContext(ctx, `SELECT value FROM kv WHERE key=?`, KeyKV).Scan(&sealed)
	if err == nil {
		var s string
		if json.Unmarshal([]byte(sealed), &s) == nil {
			if seed, err := f.Box.Open(KeyField, s); err == nil && len(seed) == ed25519.SeedSize {
				f.key = ed25519.NewKeyFromSeed([]byte(seed))
				return nil
			}
		}
		if !f.Demo {
			return ErrWrongKey
		}
		f.Log.Warn("demo: the hub key for agents could not be opened with this run's key; a new one is generated")
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	s, err := f.Box.Seal(KeyField, string(priv.Seed()))
	if err != nil {
		return err
	}
	b, _ := json.Marshal(s)
	if _, err := f.DB.ExecContext(ctx, `INSERT INTO kv(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, KeyKV, string(b)); err != nil {
		return err
	}
	f.key = priv
	return nil
}

func (f *Fleet) PublicKey() ed25519.PublicKey { return f.key.Public().(ed25519.PublicKey) }

func (f *Fleet) load(ctx context.Context) error {
	rows, err := f.DB.QueryContext(ctx, `SELECT id,name,hostname,os,os_version,chassis,arch,agent_version,power,power_set,name_set,local,fingerprint,pubkey,approval,status,status_since,coalesce(last_seen,0),coalesce(bye_at,0),coalesce(monitor_id,0),coalesce(latest,''),containers,units,created_at,addrs,gateway FROM machines`)
	if err != nil {
		return err
	}
	defer rows.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	for rows.Next() {
		m := &mstate{knocked: f.clock()}
		var since, seen, bye, created int64
		var latest, cts, units, addrs string
		if err := rows.Scan(&m.id, &m.name, &m.hostname, &m.os, &m.osVersion, &m.chassis, &m.arch, &m.version, &m.power, &m.powerSet, &m.nameSet, &m.local, &m.fingerprint, &m.pub, &m.approval, &m.status, &since, &seen, &bye, &m.monitorID, &latest, &cts, &units, &created, &addrs, &m.gateway); err != nil {
			return err
		}
		m.statusSince, m.createdAt = time.UnixMilli(since), time.UnixMilli(created)
		if seen > 0 {
			m.lastSeen = time.UnixMilli(seen)
		}
		if bye > 0 {
			m.byeAt = time.UnixMilli(bye)
		}
		if latest != "" {
			var lm agentproto.Metrics
			if json.Unmarshal([]byte(latest), &lm) == nil {
				m.latest = &lm
			}
		}
		json.Unmarshal([]byte(cts), &m.containers)
		json.Unmarshal([]byte(units), &m.units)
		json.Unmarshal([]byte(addrs), &m.addrs)
		f.ms[m.id] = m
	}
	return rows.Err()
}

// --- power semantics ---

// RawStatus decides a machine's state from what the agent last did
// (docs/architecture/machines.md):
//   - talking: up
//   - said goodbye (shutdown, suspend, service stop): off, never an outage
//   - silent for 3 intervals: off when intermittent, down when always
func RawStatus(approval, power string, connected bool, lastSeen, byeAt, now time.Time, interval time.Duration) string {
	if approval != "approved" {
		return "pending"
	}
	silent := lastSeen.IsZero() || now.Sub(lastSeen) > 3*interval
	if !byeAt.IsZero() && !byeAt.Before(lastSeen) && !connected {
		return "off"
	}
	if connected && !silent {
		return "up"
	}
	if !silent {
		return "up" // just dropped: give it the same 3 intervals
	}
	if lastSeen.IsZero() && byeAt.IsZero() {
		return "off" // never reported yet
	}
	if power == "intermittent" {
		return "off"
	}
	return "down"
}

func (f *Fleet) rawLocked(m *mstate, now time.Time) string {
	return RawStatus(m.approval, m.power, m.peer != nil, m.lastSeen, m.byeAt, now, max(f.interval(), m.interval))
}

// statusLoop refreshes visible statuses and publishes changes.
func (f *Fleet) statusLoop(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		f.refreshStatuses(ctx)
	}
}

func (f *Fleet) refreshStatuses(ctx context.Context) {
	f.mu.Lock()
	ids := make([]int64, 0, len(f.ms))
	power := map[int64]string{}
	now := f.clock()
	for id, m := range f.ms {
		ids = append(ids, id)
		power[id] = hostPower(m.power, f.rawLocked(m, now), m.lastSeen, now, max(f.interval(), m.interval))
	}
	f.mu.Unlock()
	f.hostPower.Store(&power)
	views := f.Engine.Views()
	for _, id := range ids {
		st := f.visibleStatus(id, views)
		f.mu.Lock()
		m := f.ms[id]
		changed := m != nil && m.status != st
		if changed {
			m.status, m.statusSince = st, f.sinceLocked(m, st, views)
		}
		var since time.Time
		if m != nil {
			since = m.statusSince
		}
		f.mu.Unlock()
		if changed {
			f.DB.ExecContext(ctx, `UPDATE machines SET status=?, status_since=? WHERE id=?`, st, since.UnixMilli(), id)
			f.Hub.Publish("machine", map[string]any{"id": id, "status": st})
		}
	}
}

// sinceLocked is when the machine got into the state st, which may be ahead of
// the stored one: it is worked out from what made it change, so reading it
// writes nothing and the status loop stores the same time.
func (f *Fleet) sinceLocked(m *mstate, st string, views []uptime.View) time.Time {
	if st == m.status {
		return m.statusSince
	}
	now := f.clock()
	if st == "down" {
		for i := range views {
			if v := &views[i]; v.ID == m.monitorID && v.StatusSince != nil {
				return *v.StatusSince
			}
		}
	}
	if f.rawLocked(m, now) != "up" {
		switch {
		case !m.byeAt.IsZero() && !m.byeAt.Before(m.lastSeen):
			return m.byeAt
		case !m.lastSeen.IsZero():
			return m.lastSeen.Add(3 * max(f.interval(), m.interval))
		}
		return m.statusSince
	}
	// Running: a threshold started or stopped firing. The first one still
	// firing made it degraded; the last one to clear made it up.
	var t time.Time
	for i := range views {
		v := &views[i]
		if (v.Type != "threshold" && v.Type != "smart") || v.MachineID != m.id || v.Paused || v.StatusSince == nil || v.Status.Bad() != (st == "degraded") {
			continue
		}
		if t.IsZero() || v.StatusSince.Before(t) == (st == "degraded") {
			t = *v.StatusSince
		}
	}
	switch {
	case t.After(m.statusSince):
		return t
	case st == "degraded":
		return m.statusSince
	}
	return now
}

// heardLocked notes that the agent spoke. One that comes back from being away is
// up from this moment, though the status loop has not seen it yet. Away is a
// goodbye or a state already stored as such: silence alone may be the hub's own
// restart, which leaves the time as it was.
func (f *Fleet) heardLocked(ctx context.Context, m *mstate, now time.Time) {
	back := m.approval == "approved" && (!m.byeAt.IsZero() || m.status == "off" || m.status == "down" ||
		m.status == "degraded" && f.rawLocked(m, f.clock()) != "up")
	m.byeAt, m.lastSeen = time.Time{}, now
	if back {
		m.status, m.statusSince = "up", f.clock()
		f.DB.ExecContext(ctx, `UPDATE machines SET status=?, status_since=? WHERE id=?`, m.status, m.statusSince.UnixMilli(), m.id)
	}
}

// HostPower is uptime.Engine.HostPower. It reads the snapshot refreshStatuses
// leaves, without f.mu: the engine asks with its own lock held, and the fleet
// calls the engine with f.mu held.
func (f *Fleet) HostPower(id int64) string {
	if p := f.hostPower.Load(); p != nil {
		return (*p)[id]
	}
	return ""
}

// hostPower: "off" when the machine is switched off on purpose (RawStatus);
// "quiet" when an intermittent machine's agent is late with its report: when
// it shuts down, its services stop before the silence makes it off.
func hostPower(power, raw string, lastSeen, now time.Time, interval time.Duration) string {
	switch {
	case raw == "off":
		return "off"
	case raw == "up" && power == "intermittent" && now.Sub(lastSeen) > interval*3/2:
		return "quiet"
	}
	return ""
}

// visibleStatus adds what the monitors know: a silent always-on machine is
// "degraded" until the confirmation makes it "down"; a firing threshold makes
// a running machine "degraded".
func (f *Fleet) visibleStatus(id int64, views []uptime.View) string {
	f.mu.Lock()
	m := f.ms[id]
	if m == nil {
		f.mu.Unlock()
		return "off"
	}
	raw := f.rawLocked(m, f.clock())
	mon := m.monitorID
	f.mu.Unlock()
	switch raw {
	case "down":
		for i := range views {
			if views[i].ID == mon && views[i].Status == uptime.StatusDown {
				return "down"
			}
		}
		return "degraded"
	case "up":
		if firingThresholds(id, views) > 0 {
			return "degraded"
		}
	}
	return raw
}

func firingThresholds(id int64, views []uptime.View) int {
	n := 0
	for i := range views {
		v := &views[i]
		if (v.Type == "threshold" || v.Type == "smart") && v.MachineID == id && !v.Paused && v.Status.Bad() {
			n++
		}
	}
	return n
}

// --- views ---

type Series struct {
	CPU []float64 `json:"cpu"`
	Mem []float64 `json:"mem"`
}

// Machine is the API view (docs/architecture/machines.md).
type Machine struct {
	ID            int64      `json:"id"`
	Name          string     `json:"name"`
	Hostname      string     `json:"hostname"`
	OS            string     `json:"os"`
	OSVersion     string     `json:"osVersion"`
	Chassis       string     `json:"chassis"`
	Arch          string     `json:"arch"`
	AgentVersion  string     `json:"agentVersion"`
	Power         string     `json:"power"`
	Status        string     `json:"status"`
	StatusSince   time.Time  `json:"statusSince"`
	LastSeen      *time.Time `json:"lastSeen"`
	UptimeSeconds *int64     `json:"uptimeSeconds"`
	Local         bool       `json:"local"`
	Fingerprint   string     `json:"fingerprint"`
	// SameNameAs: a pending machine calls itself like this approved one.
	SameNameAs string         `json:"sameNameAs,omitempty"`
	CPU        agentproto.CPU `json:"cpu"`
	Mem        agentproto.Mem `json:"mem"`
	Swap       agentproto.Mem `json:"swap"`
	// MemPressurePct: null when the machine doesn't measure it.
	MemPressurePct *float64 `json:"memPressurePct"`
	// MemPressureHour: null when MemPressurePct is.
	MemPressureHour *PressureHour     `json:"memPressureHour"`
	Disks           []agentproto.Disk `json:"disks"`
	Net             agentproto.Net    `json:"net"`
	GPUs            []agentproto.GPU  `json:"gpus"`
	Series          Series            `json:"series"`
	Alerts          int               `json:"alerts"`
	MonitorID       int64             `json:"monitorId,omitempty"`
	// Phase 7: addresses and default gateway the agent reports.
	Addrs   []agentproto.Addr `json:"addrs"`
	Gateway string            `json:"gateway,omitempty"`
	// Disk health: the full reading is at /machines/{id}/smart.
	Smart []SmartSummary `json:"smart"`
	// Checks: whether monitors can be checked from here (checks.go).
	Checks string `json:"checks"`
	// Look: whether Farranest can read inside this machine (look.go).
	Look string `json:"look"`
	// Edit: whether Farranest can change its apps' files (edit.go).
	Edit string `json:"edit"`
	// Commands says whether this machine runs the commands a person approves, with
	// the values of Checks (command.go).
	Commands string `json:"commands"`
	// So the list colours a meter with the same thresholds as the detail page.
	Thresholds []Threshold `json:"thresholds"`
	// Truncated: lists of its reports that reached the hub's cap (containers,
	// units, jobs, disks). What is missing from them is not judged.
	Truncated []string `json:"truncated,omitempty"`
}

// PressureHour sums up the memory pressure of the last hour.
type PressureHour struct {
	Mean float64 `json:"mean"`
	Max  float64 `json:"max"`
	// Minutes is how much of the hour was measured.
	Minutes int `json:"minutes"`
}

// pressureHourLocked is nil without a sample in the last hour.
func (f *Fleet) pressureHourLocked(m *mstate) *PressureHour {
	now := f.clock()
	var h PressureHour
	var n int
	var measured time.Duration
	step := max(f.interval(), m.interval)
	last := now.Add(-time.Hour)
	for _, s := range m.samples {
		x, has := s.v["memPressure"]
		if !has || now.Sub(s.t) > time.Hour {
			continue
		}
		h.Mean += x
		h.Max = max(h.Max, x)
		n++
		measured += min(max(s.t.Sub(last), 0), 2*step)
		last = s.t
	}
	if n == 0 {
		return nil
	}
	h.Mean /= float64(n)
	h.Minutes = int(measured.Minutes())
	return &h
}

func (f *Fleet) view(m *mstate, status string, alerts int, smartMons map[string]uptime.View) Machine {
	v := Machine{ID: m.id, Name: m.name, Hostname: m.hostname, OS: m.os, OSVersion: m.osVersion, Chassis: m.chassis, Arch: m.arch, AgentVersion: m.version,
		Power: m.power, Status: status, StatusSince: m.statusSince, Local: m.local, Fingerprint: m.fingerprint, SameNameAs: f.sameNameLocked(m), Alerts: alerts, MonitorID: m.monitorID,
		Disks: []agentproto.Disk{}, GPUs: []agentproto.GPU{}, Series: Series{CPU: []float64{}, Mem: []float64{}},
		Addrs: nonNilA(m.addrs), Gateway: m.gateway, Smart: smartSummaries(m.smart, smartMons), Checks: m.can(canCheck), Look: m.can(canLook), Edit: m.can(canEdit), Commands: m.can(canCommand), Truncated: m.truncatedLocked()}
	if !m.lastSeen.IsZero() {
		t := m.lastSeen
		v.LastSeen = &t
	}
	if l := m.latest; l != nil {
		v.UptimeSeconds, v.CPU, v.Mem, v.Swap, v.MemPressurePct, v.Net = l.UptimeSeconds, l.CPU, l.Mem, l.Swap, l.MemPressurePct, l.Net
		if l.MemPressurePct != nil {
			v.MemPressureHour = f.pressureHourLocked(m)
		}
		if l.Disks != nil {
			v.Disks = l.Disks
		}
		if l.GPUs != nil {
			v.GPUs = l.GPUs
		}
		if status == "off" || status == "down" {
			// Last known values stay visible but are not "now".
			v.UptimeSeconds, v.CPU.Pct, v.MemPressurePct, v.MemPressureHour, v.Net = nil, nil, nil, nil, agentproto.Net{}
		}
	}
	from := len(m.samples) - 30
	for _, s := range m.samples[max(from, 0):] {
		v.Series.CPU = append(v.Series.CPU, s.v["cpu"])
		v.Series.Mem = append(v.Series.Mem, s.v["mem"])
	}
	return v
}

func (f *Fleet) Machines() []Machine {
	f.mu.Lock()
	ids := make([]int64, 0, len(f.ms))
	for id := range f.ms {
		ids = append(ids, id)
	}
	f.mu.Unlock()
	views := f.Engine.Views()
	out := make([]Machine, 0, len(ids))
	for _, id := range ids {
		f.mu.Lock()
		rejected := f.ms[id] != nil && f.ms[id].approval == "rejected"
		f.mu.Unlock()
		if rejected {
			continue
		}
		if v, ok := f.machine(id, views); ok {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Local != out[j].Local {
			return out[i].Local
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (f *Fleet) Machine(id int64) (Machine, bool) { return f.machine(id, f.Engine.Views()) }

// machine is Machine with the monitors already read, once for all the machines.
func (f *Fleet) machine(id int64, views []uptime.View) (Machine, bool) {
	st := f.visibleStatus(id, views)
	alerts := alerts(id, views)
	mons := smartMonitors(id, views)
	ths := thresholds(id, views)
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.ms[id]
	if m == nil {
		return Machine{}, false
	}
	v := f.view(m, st, alerts, mons)
	v.StatusSince = f.sinceLocked(m, st, views)
	v.Thresholds = ths
	return v, true
}

// alerts counts the machine's monitors that are bad now: itself, thresholds
// and its containers.
func alerts(id int64, views []uptime.View) int {
	n := 0
	for i := range views {
		v := &views[i]
		if v.MachineID == id && !v.Paused && v.Status.Bad() {
			n++
		}
	}
	return n
}

// --- persistence helpers ---

func (f *Fleet) saveLocked(ctx context.Context, m *mstate) error {
	var latest any
	if m.latest != nil {
		b, _ := json.Marshal(m.latest)
		latest = string(b)
	}
	cts, _ := json.Marshal(nonNil(m.containers))
	units, _ := json.Marshal(nonNilU(m.units))
	addrs, _ := json.Marshal(nonNilA(m.addrs))
	var seen, bye any
	if !m.lastSeen.IsZero() {
		seen = m.lastSeen.UnixMilli()
	}
	if !m.byeAt.IsZero() {
		bye = m.byeAt.UnixMilli()
	}
	var mon any
	if m.monitorID != 0 {
		mon = m.monitorID
	}
	_, err := f.DB.ExecContext(ctx, `UPDATE machines SET name=?,hostname=?,os=?,os_version=?,chassis=?,arch=?,agent_version=?,power=?,power_set=?,name_set=?,local=?,fingerprint=?,pubkey=?,approval=?,
		status=?,status_since=?,last_seen=?,bye_at=?,monitor_id=?,latest=?,containers=?,units=?,addrs=?,gateway=? WHERE id=?`,
		m.name, m.hostname, m.os, m.osVersion, m.chassis, m.arch, m.version, m.power, m.powerSet, m.nameSet, m.local, m.fingerprint, m.pub, m.approval,
		m.status, m.statusSince.UnixMilli(), seen, bye, mon, latest, string(cts), string(units), string(addrs), m.gateway, m.id)
	return err
}

func nonNil(c []agentproto.Container) []agentproto.Container {
	if c == nil {
		return []agentproto.Container{}
	}
	return c
}

func nonNilA(a []agentproto.Addr) []agentproto.Addr {
	if a == nil {
		return []agentproto.Addr{}
	}
	return a
}

func nonNilU(u []agentproto.Unit) []agentproto.Unit {
	if u == nil {
		return []agentproto.Unit{}
	}
	return u
}

// create inserts a machine and returns its state (not yet in the map).
func (f *Fleet) create(ctx context.Context, m *mstate) error {
	now := f.clock()
	m.createdAt, m.statusSince = now, now
	if m.status == "" {
		m.status = "off"
	}
	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	id, err := lastMachineID(ctx, tx, 1)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO machines(id,name,hostname,os,os_version,chassis,arch,agent_version,power,local,fingerprint,pubkey,approval,status,status_since,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, m.name, m.hostname, m.os, m.osVersion, m.chassis, m.arch, m.version, m.power, m.local, m.fingerprint, m.pub, m.approval, m.status, now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	m.id = id
	return nil
}

// lastMachineID raises the highest machine id ever used by add, saves it and
// returns it. SQLite alone would give a deleted machine's id to the next one,
// and with it what still names the old one: the monitors checked from it,
// deleted ones and those an undo brings back included, carry secrets.
// Those are only searched when the hub has no saved id yet (it has just been
// updated): the audit log is long, and an agent without an account gets here.
func lastMachineID(ctx context.Context, tx *sql.Tx, add int) (id int64, err error) {
	err = tx.QueryRowContext(ctx, `INSERT INTO kv(key,value) SELECT 'machines.last_id', ? + max(
			coalesce((SELECT max(id) FROM machines), 0),
			coalesce(
				(SELECT CAST(value AS INTEGER) FROM kv WHERE key='machines.last_id'
					AND value GLOB '[1-9]*' AND value NOT GLOB '*[^0-9]*' AND length(value) < 19),
				(SELECT max(
					coalesce((SELECT max(json_extract(config, '$.checkFrom')) FROM monitors WHERE json_valid(config)), 0),
					coalesce((SELECT max(max(
						coalesce(json_extract(undo, '$.data.config.checkFrom'), 0),
						coalesce(json_extract(undo, '$.data.monitor.config.checkFrom'), 0))) FROM audit WHERE json_valid(undo)), 0)))))
		WHERE true ON CONFLICT(key) DO UPDATE SET value=excluded.value RETURNING value`, add).Scan(&id)
	return id, err
}

// ensureMonitor creates the machine's own (hidden) reachability monitor.
func (f *Fleet) ensureMonitor(ctx context.Context, id int64) int64 {
	f.mu.Lock()
	m := f.ms[id]
	if m == nil {
		f.mu.Unlock()
		return 0
	}
	if m.monitorID != 0 {
		if _, ok := f.Engine.View(m.monitorID); ok {
			mid := m.monitorID
			f.mu.Unlock()
			return mid
		}
	}
	name := m.name
	f.mu.Unlock()
	v, err := f.Engine.Create(ctx, uptime.Config{Name: name, Type: "machine", Target: strconv.FormatInt(id, 10), MachineID: id,
		Interval: 30, Retries: 3, RetryInterval: 20, Notify: true, System: true})
	if err != nil {
		f.Log.Warn("machine monitor", "err", err)
		return 0
	}
	f.mu.Lock()
	if m := f.ms[id]; m != nil {
		m.monitorID = v.ID
		f.saveLocked(ctx, m)
	}
	f.mu.Unlock()
	return v.ID
}

// Patch changes a machine's name or whether it is always on, by a person's
// choice, and tells how to undo it.
func (f *Fleet) Patch(ctx context.Context, id int64, name *string, power *string) (Machine, *audit.Undo, error) {
	if power != nil && *power != "always" && *power != "intermittent" {
		return Machine{}, nil, errors.New("invalid_power")
	}
	if name != nil {
		n := strings.TrimSpace(*name)
		if n == "" {
			return Machine{}, nil, errors.New("invalid_name")
		}
		name = &n
	}
	ctx = context.WithoutCancel(ctx) // the machine and its monitors change name together
	f.mu.Lock()
	m := f.ms[id]
	if m == nil {
		f.mu.Unlock()
		return Machine{}, nil, sql.ErrNoRows
	}
	was := machineUndo{ID: id}
	before := *m
	if name != nil {
		was.Name = &nameWas{m.name, m.nameSet}
		m.name, m.nameSet = *name, true
	}
	if power != nil {
		was.Power = &powerWas{m.power, m.powerSet}
		m.power, m.powerSet = *power, true
	}
	if err := f.saveLocked(ctx, m); err != nil {
		m.name, m.nameSet, m.power, m.powerSet = before.name, before.nameSet, before.power, before.powerSet
		f.mu.Unlock()
		return Machine{}, nil, err
	}
	f.switchedOffLocked(m)
	newName := m.name
	f.mu.Unlock()
	f.renameMonitors(ctx, id, before.name, newName)
	f.Hub.Publish("machine", map[string]any{"id": id})
	v, _ := f.Machine(id)
	return v, audit.NewUndo("machine.restore", was), nil
}

// switchedOffLocked tells the machine's monitor that a machine now off now and
// then is off. Left to its next check, a monitor that was down would read the
// same silence as a recovery and send "Responding again".
func (f *Fleet) switchedOffLocked(m *mstate) {
	cfg, _, ok := f.Engine.Snapshot(m.monitorID)
	now := f.clock()
	if !ok || cfg.Paused || m.power != "intermittent" || f.rawLocked(m, now) != "off" {
		return
	}
	f.Engine.Apply(m.monitorID, uptime.Observation{At: now, Outcome: uptime.OutcomeHostOff, Message: "Off: normal for this machine"})
}

// renameMonitors carries a machine's new name to its own monitor, to its
// thresholds ("<machine> · <metric> > <limit>") and to its disks
// ("<machine> · disk <model> (<device>)"). One a person named keeps its name.
func (f *Fleet) renameMonitors(ctx context.Context, id int64, old, name string) {
	if old == name {
		return
	}
	for _, v := range f.Engine.Views() {
		if v.MachineID != id {
			continue
		}
		cfg := v.Config
		switch {
		case v.Type == "machine" && v.Name == old:
			cfg.Name = name
		case (v.Type == "threshold" || v.Type == "smart" || v.Type == "job" || v.Type == "units") && strings.HasPrefix(v.Name, old+" · "):
			cfg.Name = name + strings.TrimPrefix(v.Name, old)
		default:
			continue
		}
		f.Engine.Update(ctx, cfg)
	}
}

// Forget removes a machine, its monitors and its data (undo of an addition,
// or rejecting a pending agent).
func (f *Fleet) Forget(ctx context.Context, id int64) error {
	f.mu.Lock()
	m := f.ms[id]
	delete(f.ms, id)
	f.mu.Unlock()
	if m == nil {
		return sql.ErrNoRows
	}
	f.pauseCheckedFrom(ctx, id, m.name)
	for _, v := range f.Engine.Views() {
		if v.MachineID == id {
			f.Engine.Delete(ctx, v.ID)
		}
	}
	f.DB.ExecContext(ctx, `DELETE FROM smart_disks WHERE machine_id=?`, id)
	f.DB.ExecContext(ctx, `DELETE FROM smart_history WHERE machine_id=?`, id)
	f.forgetJobs(ctx, id)
	f.forgetTasks(ctx, id)
	f.forgetRepos(ctx, id)
	err := f.deleteRow(ctx, id)
	f.Hub.Publish("machine", map[string]any{"id": id, "deleted": true})
	return err
}

// MemoryFacts tells a model how short of memory m is, for an incident on metric.
// Swap in use alone does not say it: the kernel sets aside pages nobody asks for
// and leaves them there. Neither does the last sample alone, which is low
// between two bursts and after the kernel kills a process. Empty when the RAM
// isn't known or the machine doesn't answer.
func (m Machine) MemoryFacts(metric string) string {
	if m.Mem.TotalBytes == 0 || m.Status == "off" || m.Status == "down" {
		return ""
	}
	const gib = 1 << 30
	free := float64(m.Mem.TotalBytes) - float64(m.Mem.UsedBytes)
	pct := 100 * free / float64(m.Mem.TotalBytes)
	s := fmt.Sprintf("%.1f GiB of %.1f GiB of RAM available (%.0f %%)", free/gib, float64(m.Mem.TotalBytes)/gib, pct)
	if m.Swap.TotalBytes > 0 {
		s += fmt.Sprintf(", %.1f GiB of %.1f GiB of swap in use", float64(m.Swap.UsedBytes)/gib, float64(m.Swap.TotalBytes)/gib)
	}
	if m.MemPressurePct == nil {
		return s + "; its memory pressure is not measured"
	}
	s += fmt.Sprintf("; memory pressure %.1f %% (share of the time some task waits for memory)", *m.MemPressurePct)
	h := m.MemPressureHour
	if h == nil {
		return s
	}
	s += fmt.Sprintf(", in the last hour mean %.1f %% and max %.1f %%", h.Mean, h.Max)
	if h.Minutes < 55 {
		s += fmt.Sprintf(" (only %d min measured)", h.Minutes)
	}
	switch {
	case pct < 10:
	case h.Max >= pressureTemplate.Above:
		s += ". With RAM available, the wait can come from a container at its own memory limit, which counts for the whole machine: what solves that is its limit, not more RAM"
	case metric != "memPressure" && m.Swap.UsedBytes > 0 && h.Max < 1 && h.Minutes >= 55:
		s += ". The swap in use is pages set aside that nobody is asking for, not a lack of memory"
	}
	return s
}

func (f *Fleet) deleteRow(ctx context.Context, id int64) error {
	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := lastMachineID(ctx, tx, 0); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM machines WHERE id=?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM kv WHERE key=?`, pressureKey(id)); err != nil {
		return err
	}
	return tx.Commit()
}

func (f *Fleet) peer(id int64) (Peer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.ms[id]
	if m == nil {
		return nil, sql.ErrNoRows
	}
	if m.peer == nil {
		return nil, fmt.Errorf("%s is not connected right now", m.name)
	}
	return m.peer, nil
}

// Call sends one command of the closed set to a machine's agent.
func (f *Fleet) Call(ctx context.Context, machineID int64, name string, args any) (json.RawMessage, error) {
	p, err := f.peer(machineID)
	if err != nil {
		return nil, err
	}
	return p.Call(ctx, name, args)
}

// LocalID is the hub's own host, if it has a machine record.
func (f *Fleet) LocalID() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, m := range f.ms {
		if m.local {
			return id
		}
	}
	return 0
}

// LocalNetwork is the default gateway and the addresses the agent of the hub's
// own host last said, both empty without one. It reads the database because the
// uptime engine asks before Start loads the machines.
func (f *Fleet) LocalNetwork(ctx context.Context) (gateway string, own []net.IP, err error) {
	var saved string
	err = f.DB.QueryRowContext(ctx, `SELECT addrs, gateway FROM machines WHERE local=1`).Scan(&saved, &gateway)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	var addrs []agentproto.Addr
	json.Unmarshal([]byte(saved), &addrs)
	for _, a := range addrs {
		if ip, _, err := net.ParseCIDR(a.CIDR); err == nil {
			own = append(own, ip)
		}
	}
	return gateway, own, nil
}

// NamedMachine is a machine's identity without its readings.
type NamedMachine struct {
	ID        int64
	Name      string
	Hostname  string
	MonitorID int64
	Power     string   // always | intermittent
	PowerSet  bool     // a person chose Power; otherwise its agent did
	MACs      []string // of its interfaces with an address; may repeat
	// ContestedMACs: the ones another machine held when this one reported them.
	ContestedMACs []string
}

// Named lists the approved machines by name, without building their views
// (the Proxmox link runs every 30 s).
func (f *Fleet) Named() []NamedMachine {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]NamedMachine, 0, len(f.ms))
	for _, m := range f.ms {
		if m.approval == "approved" {
			n := NamedMachine{ID: m.id, Name: m.name, Hostname: m.hostname, MonitorID: m.monitorID, Power: m.power, PowerSet: m.powerSet}
			for _, a := range m.addrs {
				switch {
				case a.MAC == "":
				case a.ContestedMAC():
					n.ContestedMACs = append(n.ContestedMACs, a.MAC)
				default:
					n.MACs = append(n.MACs, a.MAC)
				}
			}
			out = append(out, n)
		}
	}
	return out
}
