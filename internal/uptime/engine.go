package uptime

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	mrand "math/rand/v2"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/outbound"
)

type Prober func(ctx context.Context, cfg Config) Observation

type Notifier interface{ Send(n notify.Notification) }

// View is a monitor as the API returns it: configuration plus live state.
type View struct {
	Config
	PushURL       string     `json:"pushUrl,omitempty"`
	Status        Status     `json:"status"`
	StatusSince   *time.Time `json:"statusSince"`
	LastCheck     *time.Time `json:"lastCheck"`
	LastMessage   string     `json:"lastMessage"`
	LatencyMs     *float64   `json:"latencyMs"`
	Uptime24h     *float64   `json:"uptime24h"`
	Uptime30d     *float64   `json:"uptime30d"`
	Flapping      bool       `json:"flapping"`
	SuppressedBy  *int64     `json:"suppressedBy"`
	CertExpiresAt *time.Time `json:"certExpiresAt,omitempty"`
	// CertIssuedAt: when the certificate began, so its age can be compared
	// with its lifetime. Nil from an agent that doesn't say it.
	CertIssuedAt *time.Time `json:"certIssuedAt,omitempty"`
	// DomainExpiresAt: when the domain's registration ends (domain monitors).
	DomainExpiresAt *time.Time `json:"domainExpiresAt,omitempty"`
	// HasAuthSecret: a password or token is saved (the value itself is never sent).
	HasAuthSecret bool `json:"hasAuthSecret,omitempty"`
	// ConfigKey is the monitor's entry in the configuration file that manages
	// it: only the file changes it (see managed.go).
	ConfigKey string `json:"configKey,omitempty"`
}

type Heartbeat struct {
	MonitorID int64    `json:"monitorId,omitempty"`
	T         int64    `json:"t"` // epoch milliseconds
	Status    Status   `json:"status"`
	Latency   *float64 `json:"latency"`
	Message   string   `json:"message"`
}

type Incident struct {
	ID           int64      `json:"id"`
	MonitorID    int64      `json:"monitorId"`
	MonitorName  string     `json:"monitorName"`
	Status       Status     `json:"status"`
	StartedAt    time.Time  `json:"startedAt"`
	EndedAt      *time.Time `json:"endedAt"`
	Cause        string     `json:"cause"`
	Kind         string     `json:"kind"`
	Message      string     `json:"message"`
	Notified     bool       `json:"notified"`
	SuppressedBy *int64     `json:"suppressedBy"`
	// EndReason is set when Farranest closed the incident because the monitor
	// stopped being watched, not because the service recovered.
	EndReason string `json:"endReason,omitempty"`
	// AckedAt: a person acknowledged it; people get no more notices about it
	// until it resolves. SilencedUntil: the same, until that time.
	AckedAt       *time.Time `json:"ackedAt"`
	AckedBy       string     `json:"ackedBy,omitempty"`
	SilencedUntil *time.Time `json:"silencedUntil"`
}

type runner struct {
	cfg       Config
	state     State
	pushToken string
	created   time.Time
	cancel    context.CancelFunc
	wake      chan struct{}
	// openIncident / closedIncident link notices to incidents (the webhook's alertId).
	openIncident   int64
	closedIncident int64
	configKey      string // see View.ConfigKey
	// closeSeen: already woken for the window that closed (its check may not
	// have been able to tell, and has its own pace to look again).
	closeSeen bool
	// nextCheck: when the loop looks again.
	nextCheck time.Time
}

type Engine struct {
	DB        *sql.DB
	Hub       *events.Hub
	Notifier  Notifier
	Probe     Prober
	Self      *SelfCheck
	PublicURL func() string
	// Location is the time zone of Settings, for the hours people read.
	Location func() *time.Location
	Log      *slog.Logger
	// HostPower says, for a machine monitor's machine, "off" (switched off on
	// purpose), "quiet" (an intermittent machine whose agent has missed a
	// report: it may be shutting down) or "" (anything else). Set before Start.
	HostPower func(machineID int64) string
	// Seal encrypts the secrets of HTTP monitors (settings' Box) before they
	// are stored. Without it, a monitor with a secret can't be saved.
	Seal func(field, plain string) (string, error)
	// Reveal opens a sealed secret ("" when it can't); Restore uses it to
	// keep the current secret when the saved one no longer opens.
	Reveal func(field, sealed string) string
	// CanCheckFrom says whether a machine may be a monitor's CheckFrom. It is
	// called without the engine's lock: the fleet calls the engine holding its own.
	CanCheckFrom func(machineID int64) bool

	mu      sync.Mutex
	ctx     context.Context
	mons    map[int64]*runner // changed through putLocked and dropLocked
	order   []*runner         // mons by name, for Views; nil when mons changed
	windows []Window
	// announceMu serializes announceWindows, kv write included. announced:
	// planned windows open at the last look, by occurrence (nil until read
	// from kv); announceUnsaved: kv is behind it.
	announceMu      sync.Mutex
	announced       map[string]string
	announceUnsaved bool

	checks singleflight.Group // one check at a time per runner

	selfDown      bool
	selfDownSince time.Time

	upMu  sync.Mutex // guards the shared uptime reading; see allUptimes
	upAll atomic.Pointer[map[int64]uptimes]
	upAt  time.Time
}

// gatewayKey keeps the gateway that answers pings, "" if none does.
const gatewayKey = "uptime.gateway"

func (e *Engine) Start(ctx context.Context) error {
	e.ctx = ctx
	e.mons = map[int64]*runner{}
	if err := e.loadWindows(ctx); err != nil {
		return err
	}
	rows, err := e.DB.QueryContext(ctx, `SELECT id, config, state, coalesce(push_token,''), created_at FROM monitors WHERE deleted_at IS NULL`)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		r, err := scanRunner(rows)
		if err != nil {
			rows.Close()
			return err
		}
		e.mons[r.cfg.ID] = r
		ids = append(ids, r.cfg.ID)
	}
	rows.Close()
	if err := e.loadManaged(ctx); err != nil {
		return err
	}
	if e.Self != nil {
		e.DB.QueryRowContext(ctx, `SELECT value FROM kv WHERE key=?`, gatewayKey).Scan(&e.Self.seen)
		e.Self.keep = func(gw string) {
			if _, err := e.DB.Exec(`INSERT INTO kv(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, gatewayKey, gw); err != nil {
				e.Log.Error("store gateway", "err", err)
			}
		}
	}
	e.mu.Lock()
	for _, id := range ids {
		e.sweepOrphanIncidentsLocked(ctx, e.mons[id])
		e.startLocked(id)
	}
	e.mu.Unlock()
	// Deleted monitors are not loaded: close what they left open.
	e.DB.ExecContext(ctx, `UPDATE incidents SET ended_at=?, end_reason=? WHERE ended_at IS NULL AND monitor_id IN (SELECT id FROM monitors WHERE deleted_at IS NOT NULL)`,
		time.Now().UnixMilli(), reasonDeleted)
	go e.compactLoop(ctx)
	go e.announceLoop(ctx)
	return nil
}

func scanRunner(rows interface{ Scan(...any) error }) (*runner, error) {
	var id, created int64
	var cfgJSON, stateJSON, token string
	if err := rows.Scan(&id, &cfgJSON, &stateJSON, &token, &created); err != nil {
		return nil, err
	}
	r := &runner{state: NewState(), pushToken: token, created: time.UnixMilli(created)}
	if err := json.Unmarshal([]byte(cfgJSON), &r.cfg); err != nil {
		return nil, err
	}
	r.cfg.ID = id
	r.cfg.ApplyDefaults()
	json.Unmarshal([]byte(stateJSON), &r.state)
	if r.cfg.Type == "push" && r.state.PushFrom.IsZero() {
		// Saved before the wait was kept: one that was up got its last push at
		// its last check.
		r.state.PushFrom = r.created
		if r.state.Status == StatusUp {
			r.state.LastPush = r.state.LastCheck
		}
	}
	if r.state.Status == "" {
		r.state.Status = StatusUnknown
	}
	return r, nil
}

// putLocked is how a monitor enters e.mons or gets a new configuration.
func (e *Engine) putLocked(id int64, r *runner) {
	e.mons[id] = r
	e.order = nil
}

func (e *Engine) dropLocked(id int64) {
	delete(e.mons, id)
	e.order = nil
}

// orderLocked is every monitor by name, sorted again only when one changed.
func (e *Engine) orderLocked() []*runner {
	if e.order == nil {
		e.order = slices.SortedFunc(maps.Values(e.mons), func(a, b *runner) int {
			return cmp.Or(strings.Compare(strings.ToLower(a.cfg.Name), strings.ToLower(b.cfg.Name)), cmp.Compare(a.cfg.ID, b.cfg.ID))
		})
	}
	return e.order
}

func (e *Engine) startLocked(id int64) {
	r := e.mons[id]
	if r == nil || r.cfg.Inactive() || r.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(e.ctx)
	r.cancel = cancel
	r.wake = make(chan struct{}, 1)
	go e.loop(ctx, id, r.wake)
}

func (e *Engine) stopLocked(id int64) {
	if r := e.mons[id]; r != nil && r.cancel != nil {
		r.cancel()
		r.cancel = nil
	}
}

func (e *Engine) loop(ctx context.Context, id int64, wake chan struct{}) {
	e.mu.Lock()
	r := e.mons[id]
	if r == nil {
		e.mu.Unlock()
		return
	}
	first := spread(r.cfg)
	r.nextCheck = time.Now().Add(first)
	e.mu.Unlock()
	t := time.NewTimer(first)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-wake:
		}
		next := e.tick(ctx, id)
		if next <= 0 {
			return
		}
		if !t.Stop() {
			select {
			case <-t.C:
			default:
			}
		}
		t.Reset(next)
		e.mu.Lock()
		r.nextCheck = time.Now().Add(next)
		e.mu.Unlock()
	}
}

// checkAgainIn brings the loop's next check forward to d from now, so a
// failure seen by hand is confirmed at the pace of the retries and not at the
// interval's. The second leaves alone a loop that shared the same check.
func (e *Engine) checkAgainIn(r *runner, d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	at := time.Now().Add(d)
	if r.wake == nil || !r.nextCheck.After(at.Add(time.Second)) {
		return
	}
	r.nextCheck = at
	time.AfterFunc(d, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if r.nextCheck.Equal(at) {
			e.wakeLocked(r)
		}
	})
}

// spread is a random delay, so that many monitors don't check at once.
func spread(cfg Config) time.Duration {
	return time.Duration(mrand.Int64N(int64(min(time.Duration(cfg.Interval)*time.Second, 20*time.Second)) + 1))
}

// tick runs one check and returns the delay before the next one.
func (e *Engine) tick(ctx context.Context, id int64) time.Duration {
	e.mu.Lock()
	r := e.mons[id]
	if r == nil || r.cfg.Inactive() {
		e.mu.Unlock()
		return 0
	}
	cfg := r.cfg
	lastPush, from := r.state.LastPush, r.state.PushFrom
	e.mu.Unlock()

	if cfg.Type == "push" {
		interval := time.Duration(cfg.Interval) * time.Second
		grace := time.Duration(cfg.Grace) * time.Second
		o, due := PushObservation(lastPush, from, interval, grace, time.Now())
		if !due {
			e.closePushWindow(id)
			return time.Until(pushDeadline(lastPush, from, interval, grace)) + time.Second
		}
		if ctx.Err() != nil {
			return 0
		}
		_, next := e.Apply(id, o)
		return next
	}
	c, err := e.check(ctx, r, cfg, false)
	if err != nil || ctx.Err() != nil {
		return 0
	}
	return c.next
}

type checked struct {
	hb   Heartbeat
	next time.Duration
}

// check probes r and applies the result, or waits for the check of r under
// way and returns the same. It fails only if whoever began it was canceled.
func (e *Engine) check(ctx context.Context, r *runner, cfg Config, byHand bool) (checked, error) {
	v, err, _ := e.checks.Do(fmt.Sprintf("%p", r), func() (any, error) {
		obs := e.look(ctx, cfg)
		if err := ctx.Err(); err != nil {
			return checked{}, err
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.mons[cfg.ID] != r { // edited or deleted meanwhile
			return checked{hb: obs.heartbeat(cfg.ID)}, nil
		}
		hb, next := e.applyLocked(r, obs, byHand)
		return checked{hb, next}, nil
	})
	return v.(checked), err
}

// look probes a monitor. A failure while Farranest itself has no network does
// not count.
func (e *Engine) look(ctx context.Context, cfg Config) Observation {
	started := time.Now()
	obs := e.Probe(ctx, cfg)
	if ctx.Err() != nil {
		return obs
	}
	if obs.Outcome == OutcomeFail && obs.NetError && e.Self != nil {
		if !e.Self.OK(ctx) {
			obs.Outcome = OutcomeInconclusive
			obs.Message = "Farranest has no network right now; this check does not count"
			e.markSelf(false)
		} else {
			e.markSelf(true)
		}
	} else if obs.Outcome == OutcomeOK && cfg.CheckFrom == 0 && e.Self != nil {
		switch cfg.Type {
		case "http", "tcp", "ping", "tls":
			e.Self.Reached(ctx, targetHost(cfg.Target), started)
		}
		e.mu.Lock()
		down := e.selfDown
		e.mu.Unlock()
		// With the router off, what is at home still answers: that alone does not
		// bring the network back.
		if down && e.Self.OK(ctx) {
			e.markSelf(true)
		}
	}
	return obs
}

func (e *Engine) markSelf(ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case !ok && !e.selfDown:
		e.selfDown, e.selfDownSince = true, time.Now()
		e.Log.Warn("Farranest lost its own network; failures are not counted")
		e.Notifier.Send(notify.Notification{Kind: "self-network", Title: "Farranest has lost its network", Message: "Checks that fail in the meantime do not count as downtime.", Severity: notify.SeverityWarning, Tags: []string{"warning"}})
	case ok && e.selfDown:
		e.selfDown = false
		e.Notifier.Send(notify.Notification{Kind: "self-network", Title: "Farranest has its network back", Message: "It was offline for " + HumanDuration(time.Since(e.selfDownSince)) + ".", Severity: notify.SeverityInfo, RouteSeverity: notify.SeverityWarning, Tags: []string{"white_check_mark"}})
	}
}

func (e *Engine) inMaintenanceLocked(id int64, now time.Time) bool {
	for _, w := range e.windows {
		if w.Covers(id) && w.ActiveAt(now) {
			return true
		}
	}
	return false
}

// MaintenanceAll reports whether a window that covers every monitor is open:
// alerts outside the monitors (device presence) follow it.
func (e *Engine) MaintenanceAll(now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, w := range e.windows {
		if len(w.MonitorIDs) == 0 && w.ActiveAt(now) {
			return true
		}
	}
	return false
}

func (e *Engine) envLocked(r *runner, now time.Time) Env {
	env := Env{InMaintenance: e.inMaintenanceLocked(r.cfg.ID, now)}
	for _, p := range r.cfg.ParentIDs {
		pr := e.mons[p]
		if pr == nil || pr.cfg.Inactive() {
			continue
		}
		if pr.state.Status == StatusDown && env.DownParent == 0 {
			env.DownParent = p
		}
		if pr.state.Status == StatusRetired && env.RetiredParent == 0 {
			env.RetiredParent = p
		}
		if pr.state.FailCount > 0 && pr.state.Suspect == StatusDown {
			env.ParentSuspect = true
		}
		if pr.cfg.Type == "pve" && pr.state.Status == StatusOff && env.HostOff == 0 {
			// A Proxmox guest stopped on purpose: what runs inside it is off too.
			env.HostOff = p
		}
		if pr.cfg.Type == "machine" && e.HostPower != nil {
			switch e.HostPower(pr.cfg.MachineID) {
			case "off":
				if env.HostOff == 0 {
					env.HostOff = p
				}
			case "quiet":
				// Its services stop before the agent goes quiet for good:
				// wait for the machine to count as off before blaming them.
				env.ParentSuspect = true
			}
		}
	}
	return env
}

// Apply folds an observation into monitor id, persists it and runs effects.
func (e *Engine) Apply(id int64, obs Observation) (Heartbeat, time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.mons[id]
	if r == nil || r.cfg.ArchivedAt != nil {
		return Heartbeat{}, 0
	}
	return e.applyLocked(r, obs, false)
}

func (o Observation) heartbeat(id int64) Heartbeat {
	return Heartbeat{MonitorID: id, T: o.At.UnixMilli(), Status: o.status(), Latency: o.LatencyMs, Message: o.Message}
}

func (e *Engine) applyLocked(r *runner, obs Observation, byHand bool) (Heartbeat, time.Duration) {
	id := r.cfg.ID
	if obs.At.IsZero() {
		obs.At = time.Now()
	}
	prev := r.state
	env := e.envLocked(r, obs.At)
	if r.cfg.Type == "push" && obs.Kind != "push_missing" {
		env.ParentSuspect = false // the job says it once: nothing would check it again
	}
	if r.cfg.loadMetric() && (obs.Outcome == OutcomeFail || obs.Outcome == OutcomeDegraded) && !prev.Status.Bad() {
		since := obs.At // the gap that counts is from the last incident to where this failure began
		if prev.FailCount > 0 && !prev.FailSince.IsZero() {
			since = prev.FailSince
		}
		e.DB.QueryRow(`SELECT id FROM incidents WHERE monitor_id=? AND ended_at>=? AND end_reason='' AND notified=1 AND suppressed_by IS NULL AND id=(SELECT max(id) FROM incidents WHERE monitor_id=?)`,
			id, since.Add(-loadReopenIn).UnixMilli(), id).Scan(&env.ReopenID)
	}
	if env.RetiredParent != 0 && (obs.Outcome == OutcomeFail || obs.Outcome == OutcomeDegraded) {
		// Its container is gone: of course it fails, and nobody needs telling.
		obs.Outcome = OutcomeGone
		obs.Message = fmt.Sprintf("'%s' no longer exists (%s)", e.mons[env.RetiredParent].cfg.Name, obs.Message)
	} else if env.HostOff != 0 && (obs.Outcome == OutcomeFail || obs.Outcome == OutcomeDegraded) {
		obs.Outcome = OutcomeHostOff
		obs.Message = fmt.Sprintf("'%s' is switched off (%s)", e.mons[env.HostOff].cfg.Name, obs.Message)
	}
	// Pressing "check now" several times in a short cut does not confirm it.
	if retry := r.cfg.Policy().norm().RetryInterval; byHand && prev.FailCount > 0 && obs.At.Sub(prev.LastCheck) < retry &&
		(obs.Outcome == OutcomeFail || obs.Outcome == OutcomeDegraded) {
		return obs.heartbeat(id), retry
	}
	st, effs, next := Step(r.state, obs, r.cfg.Policy(), env)
	if st.Status == StatusRetired && prev.Status != StatusRetired && obs.Kind == KindContainerGone {
		st.Since = e.containerGoneSinceLocked(id, obs.At)
	}
	r.state = st
	if !st.ReleasedAt.IsZero() && obs.At.Sub(st.ReleasedAt) < releaseWait && obs.Retry == 0 {
		next = min(next, releaseRetry)
	}

	hb := obs.heartbeat(id)
	if st.InMaintenance {
		hb.Status = StatusMaintenance
	}
	if obs.Outcome != OutcomeOK && st.FailCount > 0 {
		hb.Message = fmt.Sprintf("%s (failure %d of %d, retrying)", obs.Message, st.FailCount, r.cfg.Retries)
		if r.cfg.loadMetric() {
			hb.Message = fmt.Sprintf("%s (failing for %s, confirmed after %s)", obs.Message, HumanDuration(obs.At.Sub(st.FailSince)), HumanDuration(loadConfirm))
		}
	}
	ctx := context.Background()
	if _, err := e.DB.ExecContext(ctx, `INSERT INTO heartbeats(monitor_id,t,status,latency,message) VALUES(?,?,?,?,?)`, id, hb.T, string(hb.Status), hb.Latency, hb.Message); err != nil {
		e.Log.Error("store heartbeat", "err", err)
	}
	e.saveStateLocked(r)

	for _, ef := range effs {
		e.runEffectLocked(ctx, r, ef, obs.At)
	}
	// An open incident keeps the reason of its latest check, not of the one
	// that opened it: a certificate counting down to expiry or a disk filling
	// up would otherwise show a reason that is out of date, and too mild.
	if st.Status.Bad() && st.Status == prev.Status && (obs.Outcome == OutcomeFail || obs.Outcome == OutcomeDegraded) && obs.Message != "" {
		if res, err := e.DB.ExecContext(ctx, `UPDATE incidents SET message=? WHERE monitor_id=? AND ended_at IS NULL AND message<>?`, obs.Message, id, obs.Message); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				e.Hub.Publish("incident", map[string]any{"id": e.openIncidentLocked(ctx, r), "monitorId": id})
			}
		}
	}
	if prev.Status.Bad() && st.Status == StatusUp {
		e.releaseChildrenLocked(r, prev.Status, obs.At)
	}
	if (obs.Outcome == OutcomeFail || obs.Outcome == OutcomeDegraded) && (st.FailCount > 0 || st.Status != prev.Status) {
		e.wakeContainersLocked(r)
	}
	e.Hub.Publish("heartbeat", hb)
	e.Hub.Publish("monitor", checkedView{e.viewLocked(r, e.lastUptimes(id)), r.cfg.Type != "push" && sameState(prev, st)})
	return hb, next
}

// checkedView is a monitor after a check. Same tells the web UI that the event
// brings everything the check changed, so it doesn't fetch the lists again. A
// push monitor never says so: its event is also how a job's run gets noticed.
type checkedView struct {
	View
	Same bool `json:"same,omitempty"`
}

// sameState tells whether a check left what a person sees as it was, except
// for the time, message and latency of the latest check.
func sameState(a, b State) bool {
	eq := func(x, y *time.Time) bool { return x == y || x != nil && y != nil && x.Equal(*y) }
	return a.Status == b.Status && a.Since.Equal(b.Since) && (a.FailCount > 0) == (b.FailCount > 0) &&
		a.Flapping == b.Flapping && a.SuppressedBy == b.SuppressedBy && a.InMaintenance == b.InMaintenance &&
		eq(a.CertExpiresAt, b.CertExpiresAt) && eq(a.CertIssuedAt, b.CertIssuedAt) && eq(a.DomainExpires, b.DomainExpires)
}

// containerGoneSinceLocked is when a container monitor first saw its
// container missing: the start of the unbroken run of heartbeats saying so
// (versions before StatusRetired counted it as a failure, so after an upgrade
// that run can be hours long), or now. Called before this observation's
// heartbeat is stored.
func (e *Engine) containerGoneSinceLocked(id int64, now time.Time) time.Time {
	// Rows stored before the messages became English start with the Spanish text.
	const goneEN, goneES = "The container%no longer exists%", "El contenedor%no existe%" // spanish:ok rows stored by older versions
	var first sql.NullInt64
	e.DB.QueryRow(`SELECT min(t) FROM heartbeats WHERE monitor_id=? AND (message LIKE ? OR message LIKE ?)
		AND t > coalesce((SELECT max(t) FROM heartbeats WHERE monitor_id=? AND message NOT LIKE ? AND message NOT LIKE ?), 0)`, id, goneEN, goneES, id, goneEN, goneES).Scan(&first)
	if first.Valid && first.Int64 < now.UnixMilli() {
		return time.UnixMilli(first.Int64)
	}
	return now
}

// wakeContainersLocked checks a failing monitor's container right away: if
// the container was removed, it is retired before this monitor confirms an
// outage, so a removed service sends no alert at all.
func (e *Engine) wakeContainersLocked(r *runner) {
	for _, p := range r.cfg.ParentIDs {
		if pr := e.mons[p]; pr != nil && pr.cfg.Type == "docker" && pr.state.Status != StatusRetired && pr.state.Status != StatusDown && pr.state.FailCount == 0 {
			e.wakeLocked(pr)
		}
	}
}

func (e *Engine) childrenLocked(parent int64) []*runner {
	var out []*runner
	for _, r := range e.mons {
		for _, p := range r.cfg.ParentIDs {
			if p == parent {
				out = append(out, r)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].cfg.Name < out[j].cfg.Name })
	return out
}

func (e *Engine) saveStateLocked(r *runner) {
	stateJSON, _ := json.Marshal(r.state)
	e.DB.Exec(`UPDATE monitors SET state=? WHERE id=?`, string(stateJSON), r.cfg.ID)
}

// releaseChildrenLocked runs when parent recovers: the monitors it was
// silencing are checked again before announceReleased tells of them.
func (e *Engine) releaseChildrenLocked(parent *runner, was Status, at time.Time) {
	for _, k := range e.childrenLocked(parent.cfg.ID) {
		if k.cfg.ArchivedAt != nil || k.state.SuppressedBy != parent.cfg.ID || was != StatusDown && !k.state.ReleasedAt.IsZero() {
			continue
		}
		k.state = Release(k.state, at, e.envLocked(k, at))
		e.saveStateLocked(k)
		e.wakeSoonLocked(k)
	}
}

// announceReleased sends, in one notice per parent, the monitors that stayed
// down after it came back.
func (e *Engine) announceReleased(now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	still := map[int64][]*runner{}
	for _, r := range e.orderLocked() {
		s := &r.state
		if r.cfg.Inactive() || s.ReleasedAt.IsZero() && s.SuppressedBy == 0 || now.Sub(s.ReleasedAt) < releaseWait {
			continue
		}
		env := e.envLocked(r, now)
		if s.ReleasedAt.IsZero() {
			// Its parent stopped being down without coming back: paused, archived,
			// deleted or only degraded. Its own next check may be a day away.
			if env.DownParent != s.SuppressedBy {
				*s = Release(*s, now, env)
				e.saveStateLocked(r)
				e.wakeSoonLocked(r)
			}
			continue
		}
		switch {
		case env.DownParent != 0:
			*s = Release(*s, now, env)
			e.saveStateLocked(r)
		case env.InMaintenance:
			// What it did before the window says nothing of how it is after it.
			if !s.InMaintenance || s.StillBad {
				s.InMaintenance, s.StillBad = true, false
				e.saveStateLocked(r)
			}
		case s.InMaintenance || env.HostOff != 0 || env.RetiredParent != 0:
			// Its next check settles it.
		case env.ParentSuspect && now.Sub(s.ReleasedAt) < parentSuspectWait:
		case r.cfg.Type == "push" && !now.Before(pushDeadline(s.LastPush, s.PushFrom, time.Duration(r.cfg.Interval)*time.Second, time.Duration(r.cfg.Grace)*time.Second)) &&
			now.Sub(s.ReleasedAt) < min(time.Duration(r.cfg.Interval+r.cfg.Grace)*time.Second, parentSuspectWait):
		case s.StillBad || r.cfg.Type == "push": // nobody can check a push monitor: its job's last word stands
			still[s.SuppressedBy] = append(still[s.SuppressedBy], r)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(still)) {
		e.stillDownLocked(e.mons[id], still[id])
	}
}

// stillDownLocked tells of the monitors that stayed down after parent came
// back; parent is nil if it was deleted since. One that was paused or archived,
// or that is not up, did not come back either.
func (e *Engine) stillDownLocked(parent *runner, kids []*runner) {
	ctx := context.Background()
	var names []string
	var alerts []int64
	for _, k := range kids {
		told := k.state.Notified == k.state.Status
		k.state = free(k.state)
		k.state.Notified = k.state.Status
		e.saveStateLocked(k)
		e.DB.Exec(`UPDATE incidents SET notified=1 WHERE monitor_id=? AND ended_at IS NULL`, k.cfg.ID)
		e.Hub.Publish("monitor", e.viewLocked(k, e.lastUptimes(k.cfg.ID)))
		if !k.cfg.Notify {
			continue
		}
		if parent == nil || parent.cfg.Inactive() || parent.state.Status != StatusUp {
			if !told {
				e.send(ctx, e.message(k, Effect{Kind: EffectNotify, Notify: notifyFor(k.state.Status), Status: k.state.Status, Message: k.state.LastMessage}))
			}
			continue
		}
		names = append(names, k.cfg.Name)
		if iid := e.openIncidentLocked(ctx, k); iid != 0 {
			alerts = append(alerts, iid)
		}
	}
	if len(names) > 0 {
		e.send(ctx, notify.Notification{
			Kind:      "dependency",
			Monitor:   parent.cfg.Name,
			Status:    "down",
			Title:     fmt.Sprintf("Still down after %s came back", parent.cfg.Name),
			Message:   fmt.Sprintf("%s is answering again, but these services that depend on it are still not working: %s.", parent.cfg.Name, strings.Join(names, ", ")),
			Severity:  notify.SeverityCritical,
			Tags:      []string{"red_circle"},
			MonitorID: parent.cfg.ID,
			Event:     "alert.opened",
			AlertIDs:  alerts,
		})
	}
}

func (e *Engine) runEffectLocked(ctx context.Context, r *runner, ef Effect, at time.Time) {
	id := r.cfg.ID
	switch ef.Kind {
	case EffectOpenIncident:
		var sup any
		if ef.SuppressedBy != 0 {
			sup = ef.SuppressedBy
		}
		kind := ef.IncidentKind
		if kind == "" {
			kind = string(ef.Status)
		}
		if ef.ReopenID != 0 {
			if _, err := e.DB.ExecContext(ctx, `UPDATE incidents SET ended_at=NULL, status=?, message=? WHERE id=?`, string(ef.Status), ef.Message, ef.ReopenID); err == nil {
				r.openIncident = ef.ReopenID
				e.Hub.Publish("incident", map[string]any{"id": ef.ReopenID, "monitorId": id})
			}
			return
		}
		// A bad → bad change (down ↔ degraded) closes one incident and opens
		// the next in the same step: the new one inherits what people were
		// told, so the final recovery still reaches the channels that got the
		// outage. An acknowledgement or silence carries over only when the
		// monitor did not get worse: degraded → down must sound again.
		res, err := e.DB.ExecContext(ctx, `INSERT INTO incidents(monitor_id,status,started_at,cause,kind,message,notified,suppressed_by,notified_severity,acked_at,acked_by,silenced_until)
			SELECT ?,?,?,?,?,?,?,?,coalesce(p.notified_severity,''),m.acked_at,coalesce(m.acked_by,''),m.silenced_until
			FROM (SELECT 1) LEFT JOIN incidents p ON p.id=? AND p.ended_at=?
			LEFT JOIN incidents m ON m.id=p.id AND (?<>'down' OR p.status='down')`,
			id, string(ef.Status), at.UnixMilli(), ef.Cause, kind, ef.Message, ef.Notified, sup, r.closedIncident, at.UnixMilli(), string(ef.Status))
		if err == nil {
			iid, _ := res.LastInsertId()
			r.openIncident = iid
			e.Hub.Publish("incident", map[string]any{"id": iid, "monitorId": id})
		}
	case EffectCloseIncident:
		r.closedIncident = e.openIncidentLocked(ctx, r)
		r.openIncident = 0
		e.DB.ExecContext(ctx, `UPDATE incidents SET ended_at=? WHERE monitor_id=? AND ended_at IS NULL`, at.UnixMilli(), id)
		e.Hub.Publish("incident", map[string]any{"id": r.closedIncident, "monitorId": id})
	case EffectNotify:
		e.send(ctx, e.message(r, ef))
	}
}

// send notifies and, for a notice about open incidents, records the highest
// severity people were told about each, which its recovery is routed with.
func (e *Engine) send(ctx context.Context, n notify.Notification) {
	if n.Event == "alert.opened" {
		for _, id := range n.AlertIDs {
			e.DB.ExecContext(ctx, `UPDATE incidents SET notified_severity=? WHERE id=? AND (CASE notified_severity WHEN 'critical' THEN 2 WHEN 'warning' THEN 1 ELSE 0 END) < ?`,
				string(n.Effective()), id, notify.Rank(n.Effective()))
		}
	}
	e.Notifier.Send(n)
}

// openIncidentLocked returns the monitor's open incident (after a restart the
// runner no longer remembers it).
func (e *Engine) openIncidentLocked(ctx context.Context, r *runner) int64 {
	if r.openIncident != 0 {
		return r.openIncident
	}
	var id int64
	e.DB.QueryRowContext(ctx, `SELECT id FROM incidents WHERE monitor_id=? AND ended_at IS NULL ORDER BY id DESC LIMIT 1`, r.cfg.ID).Scan(&id)
	return id
}

func dependentsMuted(n int) string {
	if n == 1 {
		return ". Notices for 1 service that depends on it are muted."
	}
	return fmt.Sprintf(". Notices for %d services that depend on it are muted.", n)
}

func (e *Engine) message(r *runner, ef Effect) notify.Notification {
	name := r.cfg.Name
	n := notify.Notification{Kind: string(ef.Notify), MonitorID: r.cfg.ID, Message: ef.Message, Monitor: name, Status: string(ef.Status)}
	ctx := context.Background()
	switch {
	case ef.Notify == NotifyRecovered && r.closedIncident != 0:
		n.Event, n.AlertIDs = "alert.resolved", []int64{r.closedIncident}
		// The recovery reaches every channel that got a notice about the outage.
		var told string
		e.DB.QueryRowContext(ctx, `SELECT notified_severity FROM incidents WHERE id=?`, r.closedIncident).Scan(&told)
		n.RouteSeverity = notify.Severity(told)
	case ef.Notify == NotifyDown || ef.Notify == NotifyDegraded || ef.Status.Bad():
		if id := e.openIncidentLocked(ctx, r); id != 0 {
			n.Event, n.AlertIDs = "alert.opened", []int64{id}
		}
	}
	down, degraded, recovered := "Down: ", "Degraded: ", "Recovered: "
	switch r.cfg.Type {
	case "threshold":
		down, degraded, recovered = "Critical threshold: ", "Threshold exceeded: ", "Back to normal: "
	case "machine":
		down, recovered = "Not responding: ", "Responding again: "
	case "smart":
		down, degraded, recovered = "Disk failing: ", "Disk: ", "Disk clear: "
	case "job":
		down, degraded, recovered = "Task failed: ", "Task with warnings: ", "Task up to date: "
	case "units":
		down, recovered = "Unit failed: ", "No failed units: "
	case "proxies":
		down, recovered = "A Docker proxy has the wrong permissions: ", "Docker proxies in order: "
	case "domain":
		down, degraded, recovered = "Domain lost: ", "Domain expiring: ", "Domain renewed: "
	case "pve":
		down, recovered = "Stopped or offline: ", "Running again: "
	}
	switch ef.Notify {
	case NotifyDown:
		n.Title, n.Severity, n.Tags = down+name, notify.SeverityCritical, []string{"red_circle"}
		if kids := e.childrenLocked(r.cfg.ID); len(kids) > 0 {
			n.Message += dependentsMuted(len(kids))
		}
	case NotifyDegraded:
		n.Title, n.Severity, n.Tags = degraded+name, notify.SeverityWarning, []string{"large_orange_diamond"}
	case NotifyRecovered:
		n.Title, n.Severity, n.Tags = recovered+name, notify.SeverityInfo, []string{"white_check_mark"}
		n.Message = "It was down for " + HumanDuration(ef.Duration) + "."
		if r.cfg.Type == "smart" || r.cfg.Type == "job" || r.cfg.Type == "units" || r.cfg.Type == "proxies" || r.cfg.Type == "domain" { // the disk kept working: what ended is the warning
			n.Message = "The warning lasted " + HumanDuration(ef.Duration) + ". " + ef.Message
		}
	case NotifyFlapping:
		n.Title, n.Severity, n.Tags = "Flapping: "+name, notify.SeverityWarning, []string{"warning"}
		n.Message = "It keeps changing state. No more notices for this service will be sent until it settles. Last result: " + ef.Message
	case NotifyStable:
		n.Title, n.Severity, n.RouteSeverity, n.Tags = "Stable again: "+name, notify.SeverityInfo, notify.SeverityWarning, []string{"white_check_mark"}
		if ef.Status.Bad() {
			n.Title, n.Severity, n.Tags = "Stayed down: "+name, notify.SeverityCritical, []string{"red_circle"}
		}
		n.Message = "It has not changed state for 30 minutes."
	}
	return n
}

// --- maintenance windows ---

func (e *Engine) loadWindows(ctx context.Context) error {
	ws, err := ListWindows(ctx, e.DB, time.Now())
	if err != nil {
		return err
	}
	e.mu.Lock()
	e.windows = ws
	e.mu.Unlock()
	e.announceWindows(time.Now())
	return nil
}

const announcedKey = "uptime.maintenance.announced"

// announceWindows sends a notice when a planned window starts or ends. What
// was open at the last look is kept in kv: a start or end that happened
// while Farranest was stopped is announced when it is back, and a window
// already announced is not announced again. The very first look, with
// nothing kept, only records.
func (e *Engine) announceWindows(now time.Time) {
	type occ struct {
		name string
		end  time.Time
	}
	ctx := context.Background()
	e.announceMu.Lock()
	defer e.announceMu.Unlock()
	e.mu.Lock()
	open := map[string]occ{}
	for _, w := range e.windows {
		if !w.Quiet && w.ActiveAt(now) {
			start, end, _ := w.Occurrence(now)
			open[fmt.Sprintf("%d@%d", w.ID, start.Unix())] = occ{w.Name, end}
		}
	}
	e.mu.Unlock()
	prev := e.announced
	first := false
	if prev == nil {
		var v string
		err := e.DB.QueryRowContext(ctx, `SELECT value FROM kv WHERE key=?`, announcedKey).Scan(&v)
		prev = map[string]string{}
		switch {
		case errors.Is(err, sql.ErrNoRows):
			first, err = true, nil
		case err == nil:
			err = json.Unmarshal([]byte(v), &prev)
		}
		if err != nil {
			// Not knowing what was announced, announcing would repeat or miss
			// notices: wait for the next look.
			e.Log.Warn("could not read the announced maintenance windows", "err", err)
			return
		}
	}
	names := make(map[string]string, len(open))
	for k, o := range open {
		names[k] = o.name
	}
	e.announced = names
	if e.announceUnsaved || first || !maps.Equal(prev, names) {
		b, _ := json.Marshal(names)
		_, err := e.DB.ExecContext(ctx, `INSERT INTO kv(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, announcedKey, string(b))
		e.announceUnsaved = err != nil
		if err != nil {
			e.Log.Warn("could not keep the announced maintenance windows", "err", err)
		}
	}
	if first || e.Notifier == nil {
		return
	}
	for k, o := range open {
		if _, was := prev[k]; !was {
			if e.Location != nil {
				o.end = o.end.In(e.Location())
			}
			e.Notifier.Send(notify.Notification{Kind: "maintenance.started", Severity: notify.SeverityInfo, Tags: []string{"wrench"},
				Title:   fmt.Sprintf("Maintenance started: %s", o.name),
				Message: fmt.Sprintf("Until %s. Its monitors are still checked but do not alert.", o.end.Format("2006-01-02 15:04"))})
		}
	}
	for k, name := range prev {
		if _, still := open[k]; !still {
			e.Notifier.Send(notify.Notification{Kind: "maintenance.ended", Severity: notify.SeverityInfo, Tags: []string{"white_check_mark"},
				Title:   fmt.Sprintf("Maintenance ended: %s", name),
				Message: "Its monitors alert again."})
		}
	}
}

func (e *Engine) announceLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			e.announceWindows(now)
			e.mu.Lock()
			e.wakeClosedLocked(now)
			e.mu.Unlock()
			e.announceReleased(now)
		}
	}
}

// ReloadWindows re-reads maintenance windows and wakes affected monitors.
func (e *Engine) ReloadWindows(ctx context.Context) error {
	if err := e.loadWindows(ctx); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	for _, r := range e.mons {
		if !r.state.InMaintenance && e.inMaintenanceLocked(r.cfg.ID, now) {
			r.state.InMaintenance = true
			e.Hub.Publish("monitor", e.viewLocked(r, nil))
		}
	}
	e.wakeClosedLocked(now)
	return nil
}

// wakeClosedLocked checks the monitors whose window has closed: the state
// machine sees it on their next check, which may be a day away.
func (e *Engine) wakeClosedLocked(now time.Time) {
	for _, r := range e.mons {
		closed := r.state.InMaintenance && !e.inMaintenanceLocked(r.cfg.ID, now)
		if closed && !r.closeSeen {
			e.wakeSoonLocked(r)
		}
		r.closeSeen = closed
	}
}

// closePushWindow ends the maintenance of a push monitor that is not overdue.
// It has no check to make, so a failure its job reported inside the window is
// told now.
func (e *Engine) closePushWindow(id int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.mons[id]
	if r == nil || !r.state.InMaintenance || e.inMaintenanceLocked(id, time.Now()) {
		return
	}
	s := &r.state
	s.InMaintenance = false
	if s.Status.Bad() && s.Notified != s.Status && s.SuppressedBy == 0 && !s.Flapping && r.cfg.Notify {
		s.Notified = s.Status
		e.runEffectLocked(context.Background(), r, Effect{Kind: EffectNotify, Notify: notifyFor(s.Status), Status: s.Status, Message: s.LastMessage}, time.Now())
	}
	e.saveStateLocked(r)
	e.Hub.Publish("monitor", e.viewLocked(r, e.lastUptimes(id)))
}

// wakeSoonLocked is wakeLocked for many monitors at a time.
func (e *Engine) wakeSoonLocked(r *runner) {
	if wake := r.wake; wake != nil {
		time.AfterFunc(spread(r.cfg), func() {
			select {
			case wake <- struct{}{}:
			default:
			}
		})
	}
}

func (e *Engine) wakeLocked(r *runner) {
	if r.wake != nil {
		select {
		case r.wake <- struct{}{}:
		default:
		}
	}
}

func ListWindows(ctx context.Context, db *sql.DB, now time.Time) ([]Window, error) {
	rows, err := db.QueryContext(ctx, `SELECT id,name,monitor_ids,starts_at,ends_at,recurrence,reason,created_by,quiet,created_at FROM maintenance ORDER BY starts_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Window{}
	for rows.Next() {
		var w Window
		var ids string
		var s, en int64
		if err := rows.Scan(&w.ID, &w.Name, &ids, &s, &en, &w.Recurrence, &w.Reason, &w.CreatedBy, &w.Quiet, &w.CreatedAt); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(ids), &w.MonitorIDs)
		if w.MonitorIDs == nil {
			w.MonitorIDs = []int64{}
		}
		w.StartsAt, w.EndsAt = time.UnixMilli(s), time.UnixMilli(en)
		w.NextStartsAt, w.NextEndsAt, _ = w.Occurrence(now)
		w.Active = w.ActiveAt(now)
		out = append(out, w)
	}
	return out, rows.Err()
}

// OpenWindow creates a maintenance window (also used by the updater in phase 4).
func (e *Engine) OpenWindow(ctx context.Context, w Window) (int64, error) {
	if w.Recurrence == "" {
		w.Recurrence = "none"
	}
	if w.MonitorIDs == nil {
		w.MonitorIDs = []int64{}
	}
	if !w.EndsAt.After(w.StartsAt) {
		return 0, errors.New("invalid_window")
	}
	ids, _ := json.Marshal(w.MonitorIDs)
	q := `INSERT INTO maintenance(name,monitor_ids,starts_at,ends_at,recurrence,reason,created_by,created_at,quiet) VALUES(?,?,?,?,?,?,?,?,?)`
	args := []any{w.Name, string(ids), w.StartsAt.UnixMilli(), w.EndsAt.UnixMilli(), w.Recurrence, w.Reason, w.CreatedBy, cmp.Or(w.CreatedAt, time.Now().UnixMilli()), w.Quiet}
	if w.ID != 0 {
		q = `INSERT INTO maintenance(id,name,monitor_ids,starts_at,ends_at,recurrence,reason,created_by,created_at,quiet) VALUES(?,?,?,?,?,?,?,?,?,?)`
		args = append([]any{w.ID}, args...)
	}
	res, err := e.DB.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	return id, e.ReloadWindows(ctx)
}

// moveWindows puts heir where the maintenance windows name id.
func moveWindows(ctx context.Context, tx *sql.Tx, id, heir int64) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,monitor_ids FROM maintenance WHERE EXISTS (SELECT 1 FROM json_each(monitor_ids) WHERE value=?)`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	moved := map[int64]string{}
	for rows.Next() {
		var win int64
		var raw string
		var ids []int64
		if err := rows.Scan(&win, &raw); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(raw), &ids); err != nil {
			return err
		}
		at := slices.Index(ids, id)
		ids = slices.DeleteFunc(ids, func(x int64) bool { return x == id || x == heir })
		b, _ := json.Marshal(slices.Insert(ids, min(at, len(ids)), heir))
		moved[win] = string(b)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for win, ids := range moved {
		if _, err := tx.ExecContext(ctx, `UPDATE maintenance SET monitor_ids=? WHERE id=?`, ids, win); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) CloseWindow(ctx context.Context, id int64) (Window, error) {
	ws, err := ListWindows(ctx, e.DB, time.Now())
	if err != nil {
		return Window{}, err
	}
	var found *Window
	for i := range ws {
		if ws[i].ID == id {
			found = &ws[i]
		}
	}
	if found == nil {
		return Window{}, sql.ErrNoRows
	}
	if _, err := e.DB.ExecContext(ctx, `DELETE FROM maintenance WHERE id=?`, id); err != nil {
		return Window{}, err
	}
	return *found, e.ReloadWindows(ctx)
}

// --- monitor CRUD ---

func newToken() string {
	b := make([]byte, 18)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (e *Engine) Create(ctx context.Context, cfg Config) (View, error) {
	cfg.ID = 0
	cfg.ApplyDefaults()
	cfg.liftURLCredentials()
	if err := sealSecrets(&cfg, nil, e.Seal); err != nil {
		return View{}, err
	}
	if err := cfg.Validate(); err != nil {
		return View{}, err
	}
	if err := e.checkMachine(cfg, nil); err != nil {
		return View{}, err
	}
	return e.insert(ctx, cfg, "", NewState())
}

// Import creates a monitor like Create, keeping a push token brought from
// another tool so its senders only change the address.
func (e *Engine) Import(ctx context.Context, cfg Config, token string) (View, error) {
	cfg.ID = 0
	cfg.ApplyDefaults()
	cfg.liftURLCredentials()
	if err := sealSecrets(&cfg, nil, e.Seal); err != nil {
		return View{}, err
	}
	if err := cfg.Validate(); err != nil {
		return View{}, err
	}
	if err := e.checkMachine(cfg, nil); err != nil {
		return View{}, err
	}
	if cfg.Type != "push" {
		token = ""
	}
	return e.insert(ctx, cfg, token, NewState())
}

func (e *Engine) insert(ctx context.Context, cfg Config, token string, st State) (View, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.insertLocked(ctx, cfg, token, st, "")
}

// pushWait sets in st since when a push monitor saved as cfg waits for its
// signal: as before if it goes on watching the same (old, nil if it is new),
// from now if it was created, resumed or changed.
func pushWait(old *runner, cfg Config, st State, now time.Time) State {
	switch {
	case cfg.Type != "push":
	case old != nil && old.cfg.Inactive() == cfg.Inactive() && old.cfg.Type == cfg.Type && old.cfg.Target == cfg.Target:
		st.LastPush, st.PushFrom = old.state.LastPush, old.state.PushFrom
		if cfg.Interval+cfg.Grace < old.cfg.Interval+old.cfg.Grace {
			st.PushFrom = now
		}
	default:
		st.PushFrom = now
	}
	return st
}

// insertLocked writes a monitor, new or not, and ends its open incidents when
// closeReason is set, in the database and in memory under one hold of the
// lock: the configuration file may take the monitor over at any other time.
func (e *Engine) insertLocked(ctx context.Context, cfg Config, token string, st State, closeReason string) (View, error) {
	if r := e.mons[cfg.ID]; r != nil && r.configKey != "" {
		return View{}, ErrManaged
	}
	if cfg.Type == "push" && token == "" {
		token = newToken()
	}
	var tok any
	if token != "" {
		tok = token
	}
	tx, err := e.DB.BeginTx(ctx, nil)
	if err != nil {
		return View{}, err
	}
	defer tx.Rollback()
	now := time.Now()
	id := cfg.ID
	st = pushWait(e.mons[id], cfg, st, now)
	stJSON, _ := json.Marshal(st)
	if id == 0 {
		res, err := tx.ExecContext(ctx, `INSERT INTO monitors(config,state,created_at) VALUES('{}',?,?)`, string(stJSON), now.UnixMilli())
		if err != nil {
			return View{}, err
		}
		id, _ = res.LastInsertId()
		cfg.ID = id
	}
	cfgJSON, _ := json.Marshal(cfg)
	if _, err := tx.ExecContext(ctx, `INSERT INTO monitors(id,config,state,push_token,created_at) VALUES(?,?,?,?,?)
			ON CONFLICT(id) DO UPDATE SET config=excluded.config, state=excluded.state, push_token=excluded.push_token, deleted_at=NULL`, id, string(cfgJSON), string(stJSON), tok, now.UnixMilli()); err != nil {
		return View{}, err
	}
	closed := false
	if closeReason != "" {
		if closed, err = endIncidents(ctx, tx, id, closeReason); err != nil {
			return View{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return View{}, err
	}
	e.stopLocked(id)
	e.putLocked(id, &runner{cfg: cfg, state: st, pushToken: token, created: now})
	e.startLocked(id)
	v := e.viewLocked(e.mons[id], nil)
	if closed {
		e.Hub.Publish("incident", map[string]any{"monitorId": id})
	}
	e.Hub.Publish("monitor", v)
	return v, nil
}

// Snapshot returns a monitor's configuration and push token (for audit undo).
func (e *Engine) Snapshot(id int64) (Config, string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.mons[id]
	if r == nil {
		return Config{}, "", false
	}
	cfg := r.cfg
	// A copy: the API decodes a partial update on top of it.
	cfg.Headers = slices.Clone(r.cfg.Headers)
	cfg.Tags = slices.Clone(r.cfg.Tags)
	cfg.ParentIDs = slices.Clone(r.cfg.ParentIDs)
	cfg.DegradedCodes = slices.Clone(r.cfg.DegradedCodes)
	return cfg, r.pushToken, true
}

// Restore puts back a monitor saved for undo. A saved secret that no longer
// opens (sealed by an older key or format) gives way to the current one, and
// kept and cleared name them so the caller can tell the person; credentials in the
// saved target move to sealed basic auth, as on any save. created is when it was
// (CreatedAt), 0 if not known: one purged since is not a new monitor (NewerThan).
func (e *Engine) Restore(ctx context.Context, cfg Config, token string, created int64) (kept, cleared []string, err error) {
	e.mu.Lock()
	st := NewState()
	var cur *Config
	if r := e.mons[cfg.ID]; r != nil {
		if r.configKey != "" {
			e.mu.Unlock()
			return nil, nil, ErrManaged
		}
		st = r.state
		c := r.cfg
		cur = &c
	} else {
		var stJSON string
		if e.DB.QueryRowContext(ctx, `SELECT state FROM monitors WHERE id=?`, cfg.ID).Scan(&stJSON) == nil {
			json.Unmarshal([]byte(stJSON), &st)
		}
		// Deleting it closed its incident: a failure from now on is a new outage.
		if st.Status.Bad() {
			st = NewState()
		}
	}
	e.mu.Unlock()
	kept, cleared = e.keepOpenable(&cfg, cur)
	before := cfg.AuthSecret
	cfg.liftURLCredentials()
	if cfg.AuthSecret != before {
		if e.Seal == nil {
			return kept, cleared, errors.New("secrets_unavailable")
		}
		if cfg.AuthSecret, err = e.Seal(FieldAuthSecret, cfg.AuthSecret); err != nil {
			return kept, cleared, err
		}
	}
	if !cfg.Paused && e.checkMachine(cfg, nil) != nil {
		// The machine left since the snapshot: bring the monitor back, but
		// don't check it from a place nobody chose.
		cfg.Paused = true
		if st.Status.Bad() {
			st = NewState()
		}
		st.LastMessage = "Paused: the machine it was checked from is no longer in Farranest"
	}
	// Over one that is checked, what it stops watching ends its incident, as
	// pausing, archiving or a new target do.
	e.mu.Lock()
	reason := ""
	if r := e.mons[cfg.ID]; r != nil {
		if cfg.ArchivedAt != nil && r.cfg.ArchivedAt == nil {
			reason = reasonArchived
			if st.Status.Bad() {
				st = NewState()
			}
		} else {
			st, reason = configTransition(r.cfg, cfg, st)
		}
	}
	_, err = e.insertLocked(ctx, cfg, token, st, reason)
	e.mu.Unlock()
	if err == nil && created != 0 {
		_, err = e.DB.ExecContext(ctx, `UPDATE monitors SET created_at=? WHERE id=? AND created_at>?`, created, cfg.ID, created)
	}
	return kept, cleared, err
}

// CreatedAt is when a monitor was created, in milliseconds; 0 when it can't be told.
func (e *Engine) CreatedAt(ctx context.Context, id int64) (at int64) {
	e.DB.QueryRowContext(ctx, `SELECT created_at FROM monitors WHERE id=?`, id).Scan(&at)
	return at
}

// NewerThan refuses to put back a monitor as it was at a moment when its number
// is now another one's: SQLite gives the number of a purged monitor to the next.
func (e *Engine) NewerThan(ctx context.Context, id int64, at time.Time) error {
	var name string
	err := e.DB.QueryRowContext(ctx, `SELECT coalesce(json_extract(config,'$.name'),'') FROM monitors WHERE id=? AND created_at>?`, id, at.UnixMilli()).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("the monitor no longer exists and “%s” has its number now", name)
}

// checkMachine refuses a CheckFrom that can't check. A paused monitor keeps
// the machine it lost until someone chooses another or resumes it.
func (e *Engine) checkMachine(cfg Config, prev *Config) error {
	if cfg.CheckFrom == 0 || e.CanCheckFrom == nil || (cfg.Inactive() && prev != nil && prev.CheckFrom == cfg.CheckFrom) || e.CanCheckFrom(cfg.CheckFrom) {
		return nil
	}
	return errCheckMachine
}

var errCheckMachine = errors.New("check_machine_unknown")

// PauseCheckedFrom pauses the monitors checked from a machine Farranest no
// longer has or trusts, the configuration file's included: checking them from
// the hub instead would answer another question. why is what they show.
func (e *Engine) PauseCheckedFrom(ctx context.Context, machineID int64, why string) (names []string, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	tx, err := e.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	next := map[int64]*runner{}
	for id, r := range e.mons {
		if r.cfg.CheckFrom != machineID || r.cfg.Paused {
			continue
		}
		n := *r
		n.cfg.Paused, n.cancel, n.wake = true, nil, nil
		if n.state.Status.Bad() {
			n.state = NewState()
		}
		n.state.LastMessage = why
		cfgJSON, _ := json.Marshal(n.cfg)
		stJSON, _ := json.Marshal(n.state)
		if _, err := tx.ExecContext(ctx, `UPDATE monitors SET config=?, state=? WHERE id=?`, string(cfgJSON), string(stJSON), id); err != nil {
			return nil, err
		}
		if _, err := endIncidents(ctx, tx, id, reasonMachineGone); err != nil {
			return nil, err
		}
		next[id] = &n
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	for id, n := range next {
		e.stopLocked(id)
		e.putLocked(id, n)
		names = append(names, n.cfg.Name)
		e.Hub.Publish("monitor", e.viewLocked(n, nil))
	}
	if len(names) > 0 {
		e.Hub.Publish("incident", map[string]any{})
	}
	slices.Sort(names)
	return names, nil
}

// keepOpenable replaces each secret of cfg that Reveal cannot open with the
// current monitor's (cur, may be nil), or blanks it when there is none or the
// current one was typed for checks from another machine.
func (e *Engine) keepOpenable(cfg *Config, cur *Config) (kept, cleared []string) {
	if e.Reveal == nil {
		return nil, nil
	}
	if cur != nil && cur.CheckFrom != cfg.CheckFrom {
		cur = nil
	}
	note := func(v, name string) {
		if v == "" {
			cleared = append(cleared, name)
		} else {
			kept = append(kept, name)
		}
	}
	if cfg.AuthSecret != "" && e.Reveal(FieldAuthSecret, cfg.AuthSecret) == "" {
		cfg.AuthSecret = ""
		if cur != nil && cur.Auth == cfg.Auth {
			cfg.AuthSecret = cur.AuthSecret
		}
		note(cfg.AuthSecret, "auth")
	}
	for i := range cfg.Headers {
		h := &cfg.Headers[i]
		if !h.Secret || h.Value == "" || e.Reveal(FieldHeader, h.Value) != "" {
			continue
		}
		h.Value = ""
		if cur != nil {
			for _, p := range cur.Headers {
				if p.Secret && strings.EqualFold(p.Name, h.Name) {
					h.Value = p.Value // the last one, as requests send
				}
			}
		}
		note(h.Value, "header "+h.Name)
	}
	return kept, cleared
}

func (e *Engine) Update(ctx context.Context, cfg Config) (View, error) {
	cfg.ApplyDefaults()
	e.mu.Lock()
	r := e.mons[cfg.ID]
	if r == nil {
		e.mu.Unlock()
		return View{}, sql.ErrNoRows
	}
	if r.configKey != "" {
		e.mu.Unlock()
		return View{}, ErrManaged
	}
	prev := r.cfg
	e.mu.Unlock()
	cfg.liftURLCredentials()
	if err := sealSecrets(&cfg, &prev, e.Seal); err != nil {
		return View{}, err
	}
	if err := cfg.Validate(); err != nil {
		return View{}, err
	}
	if err := e.checkMachine(cfg, &prev); err != nil {
		return View{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	r = e.mons[cfg.ID]
	if r == nil {
		return View{}, sql.ErrNoRows
	}
	if err := e.cycleCheckLocked(cfg.ID, cfg.ParentIDs); err != nil {
		return View{}, err
	}
	token := r.pushToken
	// Archiving changes only through SetArchived (or an undo's Restore).
	cfg.ArchivedAt = r.cfg.ArchivedAt
	st, closeReason := configTransition(r.cfg, cfg, r.state)
	return e.insertLocked(ctx, cfg, token, st, closeReason)
}

// configTransition is the state a monitor goes on with when its configuration goes
// from prev to next, and why its open incident ends ("" when it stays open).
func configTransition(prev, next Config, st State) (State, string) {
	switch {
	case next.Paused && !prev.Paused:
		// A paused monitor never checks, so it would never leave "down".
		if st.Status.Bad() {
			st = NewState()
		}
		return st, reasonPaused
	case next.Type != prev.Type || next.Target != prev.Target:
		// What was down is no longer watched: its incident ends here, or it
		// would stay open (the fresh state never transitions out of "down").
		if st.Status.Bad() {
			return NewState(), reasonRetargeted
		}
		return NewState(), ""
	case next.CheckFrom != prev.CheckFrom:
		// Seen from another place it is another question, like a new target.
		if st.Status.Bad() {
			return NewState(), reasonRefrom
		}
		return NewState(), ""
	case next.Type == "domain" && next.DomainWarnDays != prev.DomainWarnDays:
		// A new warning window, not a renewal: a "domain renewed" notice
		// would be false. Start over without one.
		if st.Status.Bad() {
			return NewState(), reasonRewarned
		}
		return NewState(), ""
	}
	return st, ""
}

const (
	reasonPaused      = "closed: the monitor was paused"
	reasonArchived    = "closed: the monitor was archived"
	reasonDeleted     = "closed: the monitor was deleted"
	reasonRetargeted  = "closed: the monitor changed target"
	reasonRefrom      = "closed: the monitor is now checked from another machine"
	reasonMachineGone = "closed: the machine it was checked from left Farranest"
	reasonRewarned    = "closed: the monitor's warning changed"
)

// closeIncidents ends a monitor's open incidents without a notice, recording
// why. It never sends the "resolved" message: the service did not recover, it
// just stopped being watched.
func (e *Engine) closeIncidents(ctx context.Context, id int64, reason string) {
	if closed, err := endIncidents(ctx, e.DB, id, reason); err == nil && closed {
		e.Hub.Publish("incident", map[string]any{"monitorId": id})
	}
}

// endIncidents writes what closeIncidents says through db, which may be a
// transaction; closed is whether there was any open.
func endIncidents(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, id int64, reason string) (closed bool, err error) {
	res, err := db.ExecContext(ctx, `UPDATE incidents SET ended_at=?, end_reason=? WHERE monitor_id=? AND ended_at IS NULL`, time.Now().UnixMilli(), reason, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// sweepOrphanIncidentsLocked closes incidents left open by a monitor that is
// already paused or archived (from before these closed them on the spot).
func (e *Engine) sweepOrphanIncidentsLocked(ctx context.Context, r *runner) {
	var reason string
	switch {
	case r.cfg.ArchivedAt != nil:
		reason = reasonArchived
	case r.cfg.Paused:
		reason = reasonPaused
	default:
		return
	}
	e.closeIncidents(ctx, r.cfg.ID, reason)
	if r.state.Status.Bad() {
		// Otherwise resuming would "recover" an incident that no longer exists.
		r.state = NewState()
		b, _ := json.Marshal(r.state)
		e.DB.ExecContext(ctx, `UPDATE monitors SET state=? WHERE id=?`, string(b), r.cfg.ID)
	}
}

func (e *Engine) cycleCheckLocked(id int64, parents []int64) error {
	seen := map[int64]bool{}
	var walk func(int64) bool
	walk = func(p int64) bool {
		if p == id {
			return true
		}
		if seen[p] {
			return false
		}
		seen[p] = true
		if r := e.mons[p]; r != nil {
			for _, pp := range r.cfg.ParentIDs {
				if walk(pp) {
					return true
				}
			}
		}
		return false
	}
	for _, p := range parents {
		if walk(p) {
			return errors.New("dependency_cycle")
		}
	}
	return nil
}

// Delete deletes a monitor and closes its open incidents. If the database
// refuses either, the monitor goes on as it was, instead of disappearing
// until the next start brings it back or leaving an incident nobody closes.
func (e *Engine) Delete(ctx context.Context, id int64) error {
	return e.DeleteWith(ctx, id, nil)
}

// DeleteWith deletes a monitor and runs also in the same transaction, for an
// owner that records the deletion: both are written or neither is.
func (e *Engine) DeleteWith(ctx context.Context, id int64, also func(*sql.Tx) error) error {
	_, err := e.delete(ctx, id, also, false, 0)
	return err
}

// Replace is DeleteWith, and gives heir the place id had: in the parents of
// those that depend on it, except the ones the configuration file manages, and
// in the maintenance windows. With heir 0 there is nobody to give it to.
func (e *Engine) Replace(ctx context.Context, id, heir int64, also func(*sql.Tx) error) error {
	if _, err := e.delete(ctx, id, also, false, heir); err != nil {
		return err
	}
	if err := e.ReloadWindows(ctx); err != nil {
		e.Log.Error("reload maintenance windows", "err", err)
	}
	return nil
}

// Dependent is a monitor that depended on a deleted one, and where in its
// parents that one was.
type Dependent struct {
	ID int64 `json:"id"`
	At int   `json:"at"`
}

// DeleteDetaching is Delete, and takes the monitor out of the parents of those
// that depend on it. The ones the configuration file manages keep theirs: the
// file says what they are.
func (e *Engine) DeleteDetaching(ctx context.Context, id int64) ([]Dependent, error) {
	return e.delete(ctx, id, nil, true, 0)
}

// Dependents names the monitors that DeleteDetaching would take id away from.
func (e *Engine) Dependents(id int64) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, k := range e.childrenLocked(id) {
		if k.configKey == "" {
			out = append(out, k.cfg.Name)
		}
	}
	return out
}

// Reattach undoes the detaching of DeleteDetaching, for the dependents that are
// still there. at is when they were detached: a monitor created later that has
// the number of one of them is another one.
func (e *Engine) Reattach(ctx context.Context, id int64, deps []Dependent, at time.Time) error {
	for _, d := range deps {
		if e.NewerThan(ctx, d.ID, at) != nil {
			continue
		}
		e.mu.Lock()
		r := e.mons[d.ID]
		var err error
		if r != nil && r.configKey == "" && !slices.Contains(r.cfg.ParentIDs, id) && e.cycleCheckLocked(d.ID, []int64{id}) == nil {
			cfg := r.cfg
			cfg.ParentIDs = slices.Insert(slices.Clone(cfg.ParentIDs), min(d.At, len(cfg.ParentIDs)), id)
			_, err = e.insertLocked(ctx, cfg, r.pushToken, r.state, "")
		}
		e.mu.Unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) delete(ctx context.Context, id int64, also func(*sql.Tx) error, detach bool, heir int64) ([]Dependent, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.mons[id] == nil {
		return nil, sql.ErrNoRows
	}
	if e.mons[id].configKey != "" {
		return nil, ErrManaged
	}
	tx, err := e.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE monitors SET deleted_at=? WHERE id=?`, time.Now().UnixMilli(), id); err != nil {
		return nil, err
	}
	closed, err := endIncidents(ctx, tx, id, reasonDeleted)
	if err != nil {
		return nil, err
	}
	var deps []Dependent
	next := map[int64]*runner{}
	if detach || heir != 0 {
		for _, k := range e.childrenLocked(id) {
			if k.configKey != "" {
				continue
			}
			// A new runner, as on any change of configuration.
			n := *k
			n.cancel, n.wake = nil, nil
			at := slices.Index(k.cfg.ParentIDs, id)
			n.cfg.ParentIDs = slices.DeleteFunc(slices.Clone(k.cfg.ParentIDs), func(p int64) bool { return p == id })
			if heir != 0 && !slices.Contains(n.cfg.ParentIDs, heir) && e.cycleCheckLocked(n.cfg.ID, []int64{heir}) == nil {
				n.cfg.ParentIDs = slices.Insert(n.cfg.ParentIDs, at, heir)
			}
			cfgJSON, _ := json.Marshal(n.cfg)
			if _, err := tx.ExecContext(ctx, `UPDATE monitors SET config=? WHERE id=?`, string(cfgJSON), n.cfg.ID); err != nil {
				return nil, err
			}
			deps = append(deps, Dependent{ID: n.cfg.ID, At: at})
			next[n.cfg.ID] = &n
		}
	}
	if heir != 0 {
		if err := moveWindows(ctx, tx, id, heir); err != nil {
			return nil, err
		}
	}
	if also != nil {
		if err := also(tx); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	e.stopLocked(id)
	e.dropLocked(id)
	for kid, n := range next {
		e.stopLocked(kid)
		e.putLocked(kid, n)
		e.startLocked(kid)
		e.Hub.Publish("monitor", e.viewLocked(n, nil))
	}
	if closed {
		e.Hub.Publish("incident", map[string]any{"monitorId": id})
	}
	e.Hub.Publish("monitor", map[string]any{"id": id, "deleted": true})
	return deps, nil
}

func (e *Engine) SetPaused(ctx context.Context, id int64, paused bool) (View, error) {
	if cfg, _, ok := e.Snapshot(id); ok && !paused {
		cfg.Paused = false
		if err := e.checkMachine(cfg, nil); err != nil {
			return View{}, err
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.mons[id]
	if r == nil {
		return View{}, sql.ErrNoRows
	}
	cfg, st, reason := r.cfg, r.state, ""
	cfg.Paused = paused
	if paused {
		reason = reasonPaused
		if st.Status.Bad() {
			st = NewState()
		}
	}
	return e.insertLocked(ctx, cfg, r.pushToken, st, reason)
}

// SetArchived archives or restores a monitor. Archiving stops its checks and
// closes an open incident without a notice: the service is gone, nobody needs
// to be told it is down.
func (e *Engine) SetArchived(ctx context.Context, id int64, archived bool) (View, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.mons[id]
	if r == nil {
		return View{}, sql.ErrNoRows
	}
	if r.configKey != "" {
		return View{}, ErrManaged
	}
	cfg, st, reason := r.cfg, r.state, ""
	if archived == (cfg.ArchivedAt != nil) {
		return e.viewLocked(r, nil), nil
	}
	cfg.ArchivedAt = nil
	if archived {
		now := time.Now().UTC().Truncate(time.Second)
		cfg.ArchivedAt = &now
	}
	if archived {
		reason = reasonArchived
		if st.Status.Bad() {
			// Its incident is closed: back from the archive it starts afresh,
			// so a failure is a new outage and a pass needs no recovery notice.
			st = NewState()
		}
	} else if st.Status == StatusRetired {
		// Retired from now until its next check says otherwise, so the
		// pilot's margin starts again instead of archiving it straight back.
		st.Since = time.Now()
	}
	return e.insertLocked(ctx, cfg, r.pushToken, st, reason)
}

// CheckNow runs a check immediately (for the "check now" button).
func (e *Engine) CheckNow(ctx context.Context, id int64) (Heartbeat, error) {
	e.mu.Lock()
	r := e.mons[id]
	if r == nil {
		e.mu.Unlock()
		return Heartbeat{}, sql.ErrNoRows
	}
	cfg := r.cfg
	e.mu.Unlock()
	if cfg.Type == "push" {
		return Heartbeat{}, errors.New("push_cannot_check")
	}
	if cfg.ArchivedAt != nil {
		return Heartbeat{}, errors.New("archived")
	}
	// Whoever asked may leave before the answer: that says nothing of the service.
	ctx = context.WithoutCancel(ctx)
	c, err := e.check(ctx, r, cfg, true)
	if err != nil { // it joined a scheduled check that was canceled
		c, err = e.check(ctx, r, cfg, true)
	}
	if c.next > 0 {
		e.checkAgainIn(r, c.next)
	}
	return c.hb, err
}

var ErrUnknownToken = errors.New("unknown push token")

// Push records a heartbeat sent by the service itself.
func (e *Engine) Push(token, status, msg string, ping *float64) error {
	e.mu.Lock()
	var id int64
	for mid, r := range e.mons {
		if r.pushToken != "" && r.pushToken == token {
			id = mid
			r.state.LastPush = time.Now()
		}
	}
	e.mu.Unlock()
	if id == 0 {
		return ErrUnknownToken
	}
	o := Observation{At: time.Now(), Outcome: OutcomeOK, LatencyMs: ping, Message: "Push notice received"}
	if strings.EqualFold(status, "down") {
		o.Outcome, o.Message = OutcomeFail, "The service reports a failure"
	}
	if msg != "" {
		if len(msg) > 200 {
			msg = msg[:200]
		}
		o.Message = msg
	}
	e.Apply(id, o)
	return nil
}

// --- views ---

func (e *Engine) pushURL(token string) string {
	base := ""
	if e.PublicURL != nil {
		base = strings.TrimRight(e.PublicURL(), "/")
	}
	return base + "/api/v1/push/" + token
}

type uptimes struct {
	d1, d30 *float64
	// good of the checks of the last 24 h passed: d1 before dividing, for Summary.
	good, checks float64
}

func (e *Engine) viewLocked(r *runner, u map[int64]uptimes) View {
	v := View{Config: r.cfg.redacted(), HasAuthSecret: r.cfg.AuthSecret != "", Status: r.state.Visible(r.cfg.Inactive()), LastMessage: r.state.LastMessage, LatencyMs: r.state.LatencyMs, Flapping: r.state.Flapping, CertExpiresAt: r.state.CertExpiresAt, CertIssuedAt: r.state.CertIssuedAt, DomainExpiresAt: r.state.DomainExpires}
	v.ConfigKey = r.configKey
	if r.pushToken != "" {
		v.PushURL = e.pushURL(r.pushToken)
	}
	if !r.state.Since.IsZero() {
		t := r.state.Since
		v.StatusSince = &t
	}
	if !r.state.LastCheck.IsZero() {
		t := r.state.LastCheck
		v.LastCheck = &t
	}
	if r.state.SuppressedBy != 0 {
		s := r.state.SuppressedBy
		v.SuppressedBy = &s
	}
	if u == nil {
		u = e.queryUptimes(r.cfg.ID)
	}
	v.Uptime24h, v.Uptime30d = u[r.cfg.ID].d1, u[r.cfg.ID].d30
	return v
}

// uptimeTTL is how long the uptime of every monitor is reused. Computing it
// scans a day of heartbeats (~0,5 s with 160 monitors), and Views() runs on
// almost every page: without the cache an open browser kept two cores busy. A
// 24 h or 30 d percentage does not move in 30 s.
const uptimeTTL = 30 * time.Second

// allUptimes is the shared reading of every monitor's 24 h and 30 d uptime, at
// most uptimeTTL old and computed by one caller at a time. Its callers only
// read it: a new reading is another map.
func (e *Engine) allUptimes() map[int64]uptimes {
	e.upMu.Lock()
	defer e.upMu.Unlock()
	if e.upAll.Load() == nil || time.Since(e.upAt) > uptimeTTL {
		u := e.queryUptimes(0)
		e.upAll.Store(&u)
		e.upAt = time.Now()
	}
	return *e.upAll.Load()
}

// lastUptimes is the shared reading as it is, however old, or nil when it
// lacks the monitor. It never waits for a new one: Apply asks with e.mu held.
func (e *Engine) lastUptimes(id int64) map[int64]uptimes {
	if u := e.upAll.Load(); u != nil {
		if _, ok := (*u)[id]; ok {
			return *u
		}
	}
	return nil
}

// rollupUptime is the uptime formula over rollups, shared by the 30 d
// uptime and by UptimeBetween so that every page and report agree.
const rollupUptime = `SELECT monitor_id, sum(up_n+degraded_n), sum(up_n+degraded_n+down_n) FROM rollups WHERE `

// MonitorUptime is a monitor's uptime over a period, in percent.
type MonitorUptime struct {
	ID     int64
	Name   string
	Uptime float64
}

// PeriodUptime is what the hourly rollups know about a period.
type PeriodUptime struct {
	Monitors []MonitorUptime
	NoData   int // monitors that existed in the period and have no check in it
	Hours    int // hours in which anything at all was checked
}

// UptimeBetween is the uptime over [from, to) of the monitors the list shows
// (no system or archived ones) that were checked in that period. It reads the
// hourly rollups, which are kept for a year.
func (e *Engine) UptimeBetween(ctx context.Context, from, to time.Time) (PeriodUptime, error) {
	var out PeriodUptime
	names := map[int64]string{}
	e.mu.Lock()
	for id, r := range e.mons {
		if !r.cfg.IsSystem() && r.cfg.ArchivedAt == nil {
			names[id] = r.cfg.Name
			if r.created.Before(to) {
				out.NoData++
			}
		}
	}
	e.mu.Unlock()
	if err := e.DB.QueryRowContext(ctx, `SELECT count(DISTINCT t) FROM rollups WHERE res=3600 AND t>=? AND t<?`, from.UnixMilli(), to.UnixMilli()).Scan(&out.Hours); err != nil {
		return out, err
	}
	rows, err := e.DB.QueryContext(ctx, rollupUptime+`res=3600 AND t>=? AND t<? GROUP BY monitor_id`, from.UnixMilli(), to.UnixMilli())
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var good, total float64
		if err := rows.Scan(&id, &good, &total); err != nil {
			return out, err
		}
		if name, ok := names[id]; ok && total > 0 {
			out.Monitors = append(out.Monitors, MonitorUptime{ID: id, Name: name, Uptime: 100 * good / total})
		}
	}
	out.NoData = max(0, out.NoData-len(out.Monitors))
	return out, rows.Err()
}

// queryUptimes reads the uptimes of one monitor (cheap, by index) or of all (0).
// A monitor too young to have rollups gets its 24 h uptime as the 30 d one.
func (e *Engine) queryUptimes(id int64) map[int64]uptimes {
	out := map[int64]uptimes{}
	now := time.Now()
	filter, extra := "", []any{}
	if id != 0 {
		filter, extra = " AND monitor_id=?", []any{id}
	}
	q := func(sqlq string, since int64, set func(id int64, good, total float64)) {
		rows, err := e.DB.Query(sqlq, append([]any{since}, extra...)...)
		if err != nil {
			return
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var good, total float64
			if rows.Scan(&id, &good, &total) == nil && total > 0 {
				set(id, good, total)
			}
		}
	}
	q(`SELECT monitor_id, sum(status IN ('up','degraded')), sum(status IN ('up','degraded','down')) FROM heartbeats WHERE t>=?`+filter+` GROUP BY monitor_id`,
		now.Add(-24*time.Hour).UnixMilli(), func(id int64, good, total float64) {
			v := 100 * good / total
			out[id] = uptimes{d1: &v, d30: &v, good: good, checks: total}
		})
	q(rollupUptime+`res=900 AND t>=?`+filter+` GROUP BY monitor_id`,
		now.Add(-30*24*time.Hour).UnixMilli(), func(id int64, good, total float64) {
			v := 100 * good / total
			x := out[id]
			x.d30 = &v
			out[id] = x
		})
	return out
}

// ListedIDs are the monitors the list shows: Farranest's own machine and
// threshold monitors only with system, archived ones only with archived.
func (e *Engine) ListedIDs(system, archived bool) map[int64]bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make(map[int64]bool, len(e.mons))
	for id, r := range e.mons {
		if (system || !r.cfg.IsSystem()) && (archived || r.cfg.ArchivedAt == nil) {
			out[id] = true
		}
	}
	return out
}

func (e *Engine) Views() []View {
	u := e.allUptimes()
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]View, 0, len(e.mons))
	for _, r := range e.orderLocked() {
		out = append(out, e.viewLocked(r, u))
	}
	return out
}

func (e *Engine) View(id int64) (View, bool) {
	u := e.queryUptimes(id)
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.mons[id]
	if r == nil {
		return View{}, false
	}
	return e.viewLocked(r, u), true
}

// RealStatus is what the monitor's checks say, also inside a maintenance
// window, where its View only says «maintenance».
func (e *Engine) RealStatus(id int64) (Status, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.mons[id]
	if r == nil {
		return "", false
	}
	st := r.state
	st.InMaintenance = false
	return st.Visible(r.cfg.Inactive()), true
}

type Summary struct {
	Total         int      `json:"total"`
	Up            int      `json:"up"`
	Degraded      int      `json:"degraded"`
	Down          int      `json:"down"`
	Unknown       int      `json:"unknown"`
	Maintenance   int      `json:"maintenance"`
	Paused        int      `json:"paused"`
	Retired       int      `json:"retired"`
	Off           int      `json:"off"`
	Uptime24h     *float64 `json:"uptime24h"`
	IncidentsOpen int      `json:"incidentsOpen"`
}

func (e *Engine) Summary(ctx context.Context) Summary {
	var s Summary
	u := e.allUptimes()
	var good, checks float64
	e.mu.Lock()
	for id, r := range e.mons {
		if r.cfg.ArchivedAt != nil {
			continue
		}
		// The percentage is the whole house's, so it has the checks of the machine
		// and threshold monitors too; the totals are of the monitors the list shows.
		good, checks = good+u[id].good, checks+u[id].checks
		if r.cfg.IsSystem() {
			continue
		}
		s.Total++
		switch r.state.Visible(r.cfg.Paused) {
		case StatusUp:
			s.Up++
		case StatusDegraded:
			s.Degraded++
		case StatusDown:
			s.Down++
		case StatusMaintenance:
			s.Maintenance++
		case StatusPaused:
			s.Paused++
		case StatusRetired:
			s.Retired++
		case StatusOff:
			s.Off++
		default:
			s.Unknown++
		}
	}
	e.mu.Unlock()
	if checks > 0 {
		v := 100 * good / checks
		s.Uptime24h = &v
	}
	e.DB.QueryRowContext(ctx, `SELECT count(*) FROM incidents i JOIN monitors m ON m.id=i.monitor_id WHERE m.deleted_at IS NULL AND json_extract(m.config,'$.archivedAt') IS NULL AND i.ended_at IS NULL`).Scan(&s.IncidentsOpen)
	return s
}

// Latencies returns the last n latencies of each monitor, oldest first
// (sparklines). One query for all of them; a monitor with none is absent.
func (e *Engine) Latencies(ctx context.Context, ids []int64, n int) map[int64][]float64 {
	out := map[int64][]float64{}
	list, _ := json.Marshal(ids)
	rows, err := e.DB.QueryContext(ctx, `SELECT h.monitor_id, coalesce(h.latency,0) FROM json_each(?) j
		JOIN heartbeats h ON h.rowid IN (SELECT rowid FROM heartbeats WHERE monitor_id=j.value ORDER BY t DESC LIMIT ?)
		ORDER BY h.monitor_id, h.t`, string(list), n)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var v float64
		rows.Scan(&id, &v)
		out[id] = append(out[id], v)
	}
	return out
}

// Destinations lists monitor targets for the outbound page.
func (e *Engine) Destinations() []outbound.Destination {
	e.mu.Lock()
	defer e.mu.Unlock()
	byHost := map[string][]string{}
	for _, r := range e.mons {
		if r.cfg.Type == "push" || r.cfg.Type == "docker" || r.cfg.Type == "domain" || r.cfg.CheckFrom != 0 || r.cfg.IsSystem() { // an agent's checks leave from its machine; domain checks ask the registry (RDAP lists those)
			continue
		}
		h := outbound.Host(r.cfg.Target)
		byHost[h] = append(byHost[h], r.cfg.Name)
	}
	var out []outbound.Destination
	for h, names := range byHost {
		sort.Strings(names)
		out = append(out, outbound.Destination{ID: "uptime:" + h, Destination: h, Purpose: "Check " + strings.Join(names, ", "), Module: "uptime", Enabled: true})
	}
	return out
}
