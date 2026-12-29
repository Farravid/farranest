// Package uptime decides whether a service is up. machine.go holds the pure
// state machine: no I/O, no clock, so every rule here is covered by tests.
package uptime

import (
	"time"
)

type Status string

const (
	StatusUp          Status = "up"
	StatusDegraded    Status = "degraded"
	StatusDown        Status = "down"
	StatusUnknown     Status = "unknown"
	StatusMaintenance Status = "maintenance"
	StatusPaused      Status = "paused"
	// StatusRetired: what the monitor watches no longer exists (a container
	// someone removed). Not an outage: no alert, and it isn't counted against
	// the uptime. The pilot archives it if it doesn't come back.
	StatusRetired Status = "retired"
	// StatusOff: it fails because the machine it runs on is switched off on
	// purpose (an intermittent machine). Like retired: no alert, not counted
	// against the uptime, and checked as usual when the machine is back.
	StatusOff Status = "off"
)

func (s Status) Bad() bool { return s == StatusDown || s == StatusDegraded }

type Outcome string

const (
	OutcomeOK           Outcome = "ok"
	OutcomeDegraded     Outcome = "degraded"
	OutcomeFail         Outcome = "fail"
	OutcomeInconclusive Outcome = "inconclusive" // Farranest could not tell (its own network, Docker API…)
	OutcomeGone         Outcome = "gone"         // the thing checked no longer exists: retired, not down
	OutcomeHostOff      Outcome = "host_off"     // it fails because its machine is switched off: off, not down
)

type Observation struct {
	At              time.Time
	Outcome         Outcome
	LatencyMs       *float64
	Message         string
	NetError        bool // connection, DNS or timeout: check Farranest's own network before counting it
	CertExpiresAt   *time.Time
	CertIssuedAt    *time.Time
	DomainExpiresAt *time.Time
	// Stage marks a step inside one bad state that deserves its own notice
	// (a domain 7 days from expiry after the first warning at 30).
	Stage string
	// Retry: for an inconclusive result, when to look again (0: the
	// monitor's retry interval). A domain whose registry has no RDAP would
	// otherwise be asked every 20 s forever.
	Retry time.Duration
	// Kind names the failure for agents (container_stopped, restart_loop, oom,
	// push_missing, cert_expiring); empty falls back to down/degraded.
	Kind string
}

func (o Observation) status() Status {
	switch o.Outcome {
	case OutcomeOK:
		return StatusUp
	case OutcomeDegraded:
		return StatusDegraded
	case OutcomeFail:
		return StatusDown
	case OutcomeGone:
		return StatusRetired
	case OutcomeHostOff:
		return StatusOff
	}
	return StatusUnknown
}

type Policy struct {
	Retries       int // consecutive failed checks needed to confirm a change to down/degraded
	Interval      time.Duration
	RetryInterval time.Duration
	ConfirmFor    time.Duration // the failures must also span this long (0: only Retries counts)
	FlapThreshold int           // state changes inside FlapWindow that mark the monitor as flapping
	FlapWindow    time.Duration
	Notify        bool
}

func (p Policy) norm() Policy {
	if p.Retries < 1 {
		p.Retries = 1
	}
	if p.Interval <= 0 {
		p.Interval = time.Minute
	}
	if p.RetryInterval <= 0 || p.RetryInterval > p.Interval {
		p.RetryInterval = p.Interval
	}
	if p.FlapWindow <= 0 {
		p.FlapWindow = 30 * time.Minute
	}
	return p
}

// Env is what the scheduler knows about the monitor's surroundings.
type Env struct {
	InMaintenance bool
	DownParent    int64 // a parent confirmed down (0: none)
	ParentSuspect bool  // a parent is failing but not yet confirmed: wait before blaming the child
	RetiredParent int64 // a parent that no longer exists (0: none); the engine retires a failing child with it
	HostOff       int64 // a parent machine switched off on purpose (0: none); a failing child is off with it
	ReopenID      int64 // an incident of this monitor that ended a moment ago (0: none); a new failure reopens it without a notice
}

type State struct {
	Status        Status      `json:"status"`
	Since         time.Time   `json:"since"`
	FailCount     int         `json:"failCount"`
	FailSince     time.Time   `json:"failSince,omitzero"` // first of the current FailCount failures
	Suspect       Status      `json:"suspect,omitempty"`
	Transitions   []time.Time `json:"transitions,omitempty"`
	Flapping      bool        `json:"flapping"`
	FlapNotified  bool        `json:"flapNotified"`
	Notified      Status      `json:"notified"` // last status the person was told about
	IncidentStart time.Time   `json:"incidentStart"`
	SuppressedBy  int64       `json:"suppressedBy"`
	// ReleasedAt: when the parent in SuppressedBy came back, while this monitor
	// has yet to show whether it did too (see Release). StillBad: a check since
	// then failed; not saved, so a restart checks again before telling anyone.
	ReleasedAt    time.Time  `json:"releasedAt,omitzero"`
	StillBad      bool       `json:"-"`
	InMaintenance bool       `json:"inMaintenance"`
	LastCheck     time.Time  `json:"lastCheck"`
	LastMessage   string     `json:"lastMessage"`
	LatencyMs     *float64   `json:"latencyMs"`
	CertExpiresAt *time.Time `json:"certExpiresAt,omitempty"`
	CertIssuedAt  *time.Time `json:"certIssuedAt,omitempty"`
	DomainExpires *time.Time `json:"domainExpiresAt,omitempty"`
	Stage         string     `json:"stage,omitempty"` // Observation.Stage of the last counted check
	// Push monitors: the last signal, and when the monitor was created or
	// resumed. The next signal is due from the later of the two.
	LastPush time.Time `json:"lastPush,omitzero"`
	PushFrom time.Time `json:"pushFrom,omitzero"`
}

func NewState() State { return State{Status: StatusUnknown} }

// Visible is the status shown to the person.
func (s State) Visible(paused bool) Status {
	switch {
	case paused:
		return StatusPaused
	case s.InMaintenance:
		return StatusMaintenance
	case s.Status == "":
		return StatusUnknown
	}
	return s.Status
}

type EffectKind string

const (
	EffectNotify        EffectKind = "notify"
	EffectOpenIncident  EffectKind = "open_incident"
	EffectCloseIncident EffectKind = "close_incident"
)

type NotifyKind string

const (
	NotifyDown      NotifyKind = "down"
	NotifyDegraded  NotifyKind = "degraded"
	NotifyRecovered NotifyKind = "recovered"
	NotifyFlapping  NotifyKind = "flapping"
	NotifyStable    NotifyKind = "stable"
)

type Effect struct {
	Kind         EffectKind
	Notify       NotifyKind
	Status       Status
	Duration     time.Duration // recovered / close: how long it was bad
	Message      string
	Cause        string // check | dependency | flapping
	IncidentKind string // for agents: down, degraded, container_stopped, restart_loop, oom, push_missing, cert_expiring, flapping
	SuppressedBy int64
	Notified     bool  // open incident: whether the person was told
	ReopenID     int64 // open incident: reopen this one instead of inserting
}

// incidentKind names a confirmed failure for agents.
func incidentKind(o Observation) string {
	if o.Kind != "" {
		return o.Kind
	}
	if o.Outcome == OutcomeDegraded {
		return "degraded"
	}
	return "down"
}

func notifyFor(s Status) NotifyKind {
	if s == StatusDegraded {
		return NotifyDegraded
	}
	return NotifyDown
}

// Step folds one observation into the state. It returns the new state, the
// side effects the scheduler must perform and the delay before the next check.
func Step(s State, o Observation, p Policy, env Env) (State, []Effect, time.Duration) {
	p = p.norm()
	now := o.At
	if s.Status == "" {
		s.Status = StatusUnknown
	}
	var eff []Effect
	s.LastCheck = now
	s.LastMessage = o.Message
	s.LatencyMs = o.LatencyMs
	if o.CertExpiresAt != nil {
		s.CertExpiresAt, s.CertIssuedAt = o.CertExpiresAt, o.CertIssuedAt
	}
	if o.DomainExpiresAt != nil {
		s.DomainExpires = o.DomainExpiresAt
	}
	if o.Outcome == OutcomeGone || o.Outcome == OutcomeHostOff {
		return retire(s, env, now, o.status()), retireEffects(s, now), p.Interval
	}

	// A maintenance window just closed: whatever is still wrong is news now. If
	// this check could not tell, the window stays open for a failing monitor
	// until one can.
	stillBad := o.Outcome == OutcomeFail || o.Outcome == OutcomeDegraded
	closing := s.InMaintenance && !env.InMaintenance
	if closing && stillBad && s.Status.Bad() && s.Notified != s.Status && s.SuppressedBy == 0 && !s.Flapping && p.Notify {
		eff = append(eff, Effect{Kind: EffectNotify, Notify: notifyFor(s.Status), Status: s.Status, Message: o.Message})
		s.Notified = s.Status
		s = stageTold(s, o)
	}
	s.InMaintenance = env.InMaintenance || closing && o.Outcome == OutcomeInconclusive && s.Status.Bad() && s.Notified != s.Status

	switch {
	case s.SuppressedBy == 0:
	case env.DownParent != 0:
		s = Release(s, now, env)
	case !s.ReleasedAt.IsZero():
		// The engine tells of it, together with its siblings.
		if env.InMaintenance {
			s.StillBad = false
		} else if stillBad {
			s.StillBad = true
		}
	case o.Outcome == OutcomeInconclusive && s.Status.Bad():
		// Wait for a check that can tell.
	default:
		// Silenced by a parent that is no longer down but did not recover: it
		// was paused, deleted or is only degraded.
		s.SuppressedBy = 0
		if stillBad && s.Status.Bad() && s.Notified != s.Status && !s.Flapping && !env.InMaintenance && p.Notify {
			eff = append(eff, Effect{Kind: EffectNotify, Notify: notifyFor(s.Status), Status: s.Status, Message: o.Message})
			s.Notified = s.Status
			s = stageTold(s, o)
		}
	}

	s, eff = settleFlapping(s, p, env, now, eff)

	if o.Outcome == OutcomeInconclusive {
		if o.Retry > 0 {
			return s, eff, o.Retry
		}
		return s, eff, p.RetryInterval
	}
	observed := o.status()
	if observed == s.Status {
		// A reopened incident the person never heard of that outlasts the window
		// it was silenced for is news now (and its recovery is owed again).
		if s.Status.Bad() && s.Notified != s.Status && p.ConfirmFor > 0 && p.Notify && !env.InMaintenance && s.SuppressedBy == 0 && !s.Flapping && now.Sub(s.IncidentStart) >= loadReopenIn {
			eff = append(eff, Effect{Kind: EffectNotify, Notify: notifyFor(s.Status), Status: s.Status, Message: o.Message})
			s.Notified = s.Status
		}
		// The same bad state reached a later stage (a domain now 7 days from
		// expiry): one more notice, to whoever heard the first one. While
		// notices are held back (maintenance, a parent down, flapping) the
		// stage is not recorded, so the notice goes out once they end.
		switch {
		case !s.Status.Bad() || o.Stage == "":
			s.Stage = o.Stage
		case o.Stage != s.Stage && p.Notify && !env.InMaintenance && s.SuppressedBy == 0 && !s.Flapping:
			if s.Notified == s.Status {
				eff = append(eff, Effect{Kind: EffectNotify, Notify: notifyFor(s.Status), Status: s.Status, Message: o.Message, IncidentKind: incidentKind(o)})
			}
			s.Stage = o.Stage
		}
		s.FailCount, s.Suspect = 0, ""
		return s, eff, p.Interval
	}
	if observed == StatusUp {
		s, eff = transition(s, StatusUp, p, env, now, o.Message, "", eff)
		s.Stage = o.Stage
		return s, eff, p.Interval
	}
	s.FailCount++
	if s.FailCount == 1 || s.FailSince.IsZero() { // zero: a state saved before FailSince existed
		s.FailSince = now
	}
	s.Suspect = observed
	if s.FailCount < p.Retries || now.Sub(s.FailSince) < p.ConfirmFor || env.ParentSuspect && now.Sub(s.FailSince) < parentSuspectWait {
		return s, eff, backoff(p, s.FailCount)
	}
	s.FailCount, s.Suspect = 0, ""
	s, eff = transition(s, observed, p, env, now, o.Message, incidentKind(o), eff)
	s.Stage = o.Stage
	return s, eff, p.Interval
}

// stageTold records the stage of a notice that just went out, so the stage
// check does not repeat it.
func stageTold(s State, o Observation) State {
	if o.status() == s.Status {
		s.Stage = o.Stage
	}
	return s
}

// retire: what the monitor watches is gone (retired) or its machine is
// switched off (off). Whatever was pending or flapping no longer matters, and
// the person heard nothing they need to hear again. Coming back is a plain
// transition to up (no recovery notice: none was owed) or, if it comes back
// broken, a normal confirmed failure.
func retire(s State, env Env, now time.Time, to Status) State {
	s.InMaintenance = env.InMaintenance
	s.FailCount, s.Suspect = 0, ""
	s = free(s)
	s.Flapping, s.FlapNotified, s.Transitions = false, false, nil
	if s.Status != to {
		s.Status, s.Since = to, now
	}
	s.Notified = to
	return s
}

// retireEffects closes an open incident without a notice.
func retireEffects(s State, now time.Time) []Effect {
	if !s.Status.Bad() {
		return nil
	}
	return []Effect{{Kind: EffectCloseIncident, Status: s.Status, Duration: now.Sub(s.IncidentStart)}}
}

// parentSuspectWait bounds how long a failing child waits for a parent that
// failed once to confirm: a parent whose checks turn inconclusive (Docker
// unreachable) keeps its failure pending forever and would silence the child.
// A parent confirms in a few minutes even with 5 retries.
const parentSuspectWait = 10 * time.Minute

func backoff(p Policy, n int) time.Duration {
	d := p.RetryInterval
	for i := 1; i < n && d < p.Interval; i++ {
		d *= 2
	}
	if d > p.Interval {
		d = p.Interval
	}
	return d
}

func prune(ts []time.Time, from time.Time) []time.Time {
	out := ts[:0]
	for _, t := range ts {
		if !t.Before(from) {
			out = append(out, t)
		}
	}
	return out
}

func transition(s State, to Status, p Policy, env Env, now time.Time, msg, kind string, eff []Effect) (State, []Effect) {
	from := s.Status
	badFor := now.Sub(s.IncidentStart)
	s.Status, s.Since = to, now
	if from != StatusUnknown {
		s.Transitions = append(prune(s.Transitions, now.Add(-p.FlapWindow)), now)
	}
	if from.Bad() {
		eff = append(eff, Effect{Kind: EffectCloseIncident, Status: from, Duration: badFor})
	}
	if to.Bad() {
		s.IncidentStart = now
	}

	if p.FlapThreshold > 0 && len(s.Transitions) >= p.FlapThreshold {
		s.Flapping = true
		if !s.ReleasedAt.IsZero() {
			s = free(s)
		}
		notify := !s.FlapNotified && p.Notify && !env.InMaintenance
		// Open the incident first so the notice can refer to it.
		if to.Bad() {
			eff = append(eff, Effect{Kind: EffectOpenIncident, Status: to, Cause: "flapping", Message: msg, Notified: notify, IncidentKind: "flapping"})
		}
		if notify {
			eff = append(eff, Effect{Kind: EffectNotify, Notify: NotifyFlapping, Status: to, Message: msg})
			s.FlapNotified = true
		}
		return s, eff
	}

	if to.Bad() {
		if env.DownParent != 0 || !s.ReleasedAt.IsZero() {
			if env.DownParent != 0 {
				s.SuppressedBy = env.DownParent
			}
			eff = append(eff, Effect{Kind: EffectOpenIncident, Status: to, Cause: "dependency", Message: msg, SuppressedBy: s.SuppressedBy, IncidentKind: kind})
			return s, eff
		}
		if env.ReopenID != 0 { // the person was told already: no second notice, and no recovery notice for this one
			eff = append(eff, Effect{Kind: EffectOpenIncident, Status: to, Cause: "check", Message: msg, IncidentKind: kind, ReopenID: env.ReopenID})
			return s, eff
		}
		notify := p.Notify && !env.InMaintenance
		eff = append(eff, Effect{Kind: EffectOpenIncident, Status: to, Cause: "check", Message: msg, Notified: notify, IncidentKind: kind})
		if notify {
			eff = append(eff, Effect{Kind: EffectNotify, Notify: notifyFor(to), Status: to, Message: msg, IncidentKind: kind})
			s.Notified = to
		}
		return s, eff
	}

	// Back up. Only announce a recovery the person heard the outage of.
	s = free(s)
	if s.Notified.Bad() && p.Notify {
		eff = append(eff, Effect{Kind: EffectNotify, Notify: NotifyRecovered, Status: to, Duration: badFor, Message: msg})
	}
	s.Notified = to
	return s, eff
}

// settleFlapping ends a flapping episode once the state has held still for a
// whole window, and tells the person the state it settled on.
func settleFlapping(s State, p Policy, env Env, now time.Time, eff []Effect) (State, []Effect) {
	if !s.Flapping || len(s.Transitions) == 0 {
		return s, eff
	}
	last := s.Transitions[len(s.Transitions)-1]
	if now.Sub(last) < p.FlapWindow {
		return s, eff
	}
	told := s.FlapNotified || s.Notified.Bad()
	s.Flapping, s.FlapNotified, s.Transitions = false, false, nil
	s.Notified = s.Status
	if p.Notify && !env.InMaintenance && s.SuppressedBy == 0 {
		eff = append(eff, Effect{Kind: EffectNotify, Notify: NotifyStable, Status: s.Status})
	} else if s.Status.Bad() {
		// Still owed: it goes out when the window closes or the parent is back.
		// After a notice of the outage, so is its recovery: the other bad status.
		s.Notified = StatusUnknown
		if told {
			s.Notified = StatusDegraded
			if s.Status == StatusDegraded {
				s.Notified = StatusDown
			}
		}
	}
	return s, eff
}

// Release is a silenced monitor's state once a parent recovers. With another
// parent down it stays silent for that one. Otherwise its failure is from
// before the parent came back: it may only need a moment to start, so the
// notice waits releaseWait for a new check.
func Release(s State, at time.Time, env Env) State {
	by := s.SuppressedBy
	s = free(s)
	switch {
	case env.DownParent != 0:
		s.SuppressedBy = env.DownParent
	case s.Status.Bad() && !s.Flapping:
		s.SuppressedBy, s.ReleasedAt = by, at
	}
	return s
}

func free(s State) State {
	s.SuppressedBy, s.ReleasedAt, s.StillBad = 0, time.Time{}, false
	return s
}

const (
	releaseWait  = 90 * time.Second
	releaseRetry = 30 * time.Second // between checks during that wait
)

// PushObservation decides whether a push monitor has missed its deadline.
// due is false while the deadline has not passed (nothing to record yet).
func PushObservation(lastPush, from time.Time, interval, grace time.Duration, now time.Time) (Observation, bool) {
	if now.Before(pushDeadline(lastPush, from, interval, grace)) {
		return Observation{}, false
	}
	msg := "No push notice has arrived"
	if !lastPush.IsZero() {
		msg = "The last push notice arrived " + HumanDuration(now.Sub(lastPush)) + " ago"
	}
	return Observation{At: now, Outcome: OutcomeFail, Message: msg, Kind: "push_missing"}, true
}

func pushDeadline(lastPush, from time.Time, interval, grace time.Duration) time.Time {
	if from.After(lastPush) {
		lastPush = from
	}
	return lastPush.Add(interval + grace)
}

// HumanDuration writes a duration the way a person says it, in English.
func HumanDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return itoa(int(d.Seconds())) + " s"
	case d < time.Hour:
		return itoa(int(d.Minutes())) + " min"
	case d < 48*time.Hour:
		h := int(d.Hours())
		m := int(d.Minutes()) - h*60
		if m == 0 {
			return itoa(h) + " h"
		}
		return itoa(h) + " h " + itoa(m) + " min"
	}
	days := int(d.Hours() / 24)
	return itoa(days) + " days"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
