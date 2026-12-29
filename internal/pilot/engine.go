// Package pilot is Farranest's autopilot (docs/architecture/autopilot.md): it watches
// what happens, proposes reversible actions, applies
// them when the person's policy allows, verifies them, writes its reasoning
// to the audit and undoes what didn't work. It acts only through caller.Doer,
// like any API client, and nothing it does is destructive or leaves home.
package pilot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/schedule"
	"github.com/farravid/farranest/internal/settings"
)

// Actor is the audit actor of the pilot's reasoning entries.
const Actor = "pilot"

// Pilot is the engine. It implements pilotgate.Gate.
type Pilot struct {
	ends commandEnds

	DB       *sql.DB
	Doer     caller.Doer
	Settings func() settings.Pilot
	// Update changes the pilot's settings (people only, from the web) and
	// returns the previous configuration for the audit's undo.
	Update func(ctx context.Context, fn func(*settings.Pilot) error) (prev any, err error)
	Review *review.Store
	Audit  *audit.Log
	Notify func(notify.Notification)
	// Running says whether the flow that owns an applying action is still
	// going (an update run waiting for its PR): recovery leaves it alone.
	Running  func(ctx context.Context, actionID int64) bool
	Publish  func(typ string, data any)
	Log      *slog.Logger
	Now      func() time.Time
	Location func() *time.Location
	// Labels returns a container's labels ("1:sonarr"), for farranest.pilot=off.
	Labels func(containerID string) map[string]string
	// HandsOff is what a person marked for nothing to change without asking.
	HandsOff *handsoff.Marks
	// AI returns the suggester when the pilot may use the AI, and what to say
	// about it in the status.
	AI func() (Suggester, AIInfo)
	// AIDaily is the time of day the inventory agent works at (nil or zero:
	// on every round).
	AIDaily func() schedule.Daily
	// Language is the language set in Settings for what Farranest writes
	// outside the web (the digest). Nil: English.
	Language func() string
	// PublicURL is used for the ntfy "open" button.
	PublicURL func() string
	// ProxyHosts are the hosts the proxy serves now (any proxy kind), to
	// see routes that went away.
	ProxyHosts func() map[string]bool
	// Composes: where the compose files of the containers running now live,
	// by container id "<machineId>:<name>" (from their com.docker.compose.*
	// labels).
	Composes func() map[string]ComposeLoc
	// LocalMachine is the hub's own machine: a container monitor without a
	// machine watches a container there.
	LocalMachine func() int64
	// ComposeKept: whether one of loc's files still has its service; known
	// is false when it can't tell (agent offline, outside compose.roots).
	ComposeKept func(ctx context.Context, loc ComposeLoc) (kept, known bool)
	// Subscribe follows the hub's events, to react when something changes.
	Subscribe func() (<-chan events.Event, func())
	// Changes are the homelab map's changes since a moment, for the digest.
	Changes func(ctx context.Context, since time.Time) []DigestChange
	// Defer says an AI agent has this incident in hand (the vigilante, with
	// the AI on): runbooks.on_alert leaves it to the agent's decision, which
	// comes through the same action. Nil: the rule always decides.
	Defer func(ctx context.Context, incidentID int64) bool
	// Overridden hears a person reject or undo an action; for those an AI
	// agent asked for, it is a correction of that agent.
	Overridden func(ctx context.Context, a *Action, kind, by string)
	// OnBrake hears that an agent's brake engaged (source "agent:<id>"), to
	// write it in the agent's activity.
	OnBrake func(ctx context.Context, source, reason string)
	// Verified and Unfixed hear how the check of an action ended, once each
	// (internal/memory). An action nothing checks reaches neither.
	Verified, Unfixed func(ctx context.Context, id int64)
	// ReadOnly (FARRANEST_READ_ONLY): never update containers or run runbooks;
	// the rest (adding checks, names, thresholds) only changes Farranest itself.
	ReadOnly bool

	mu        sync.Mutex
	restoreMu sync.Mutex // RestoreReturned runs from the detectors and from discovery
	// goneWaiting: detectGone saw something missing for less than GoneAfter.
	goneWaiting atomic.Bool
	handlers    map[string]*Handler
	kick        chan struct{}
	began       time.Time // when this hub started: it saw nothing before
	// blind is when a check last said nothing of its app, by monitor.
	blind sync.Map
}

type AIInfo struct {
	Available bool    `json:"available"`
	Local     bool    `json:"local"`
	Model     *string `json:"model"`
}

// Handler is how one kind of action is applied, verified and undone.
type Handler struct {
	ID, Title, Description string
	Reversible             bool
	// Locked, when set, says why the mode can't be "auto".
	Locked string
	// Once: any earlier record for the same target blocks a new one (a
	// runbook runs once per incident).
	Once bool
	// Apply makes the change and returns what Undo needs and a link for the web.
	Apply func(ctx context.Context, p *Pilot, a *Action) (undo any, link string, err error)
	// AfterDone fills undo and link for actions a flow applied itself (Auto
	// through the gate).
	AfterDone   func(ctx context.Context, p *Pilot, a *Action) (undo any, link string)
	VerifyAfter time.Duration
	// Verify: pending true → look again in 30 s; err → the action failed.
	Verify func(ctx context.Context, p *Pilot, a *Action) (pending bool, result string, err error)
	Undo   func(ctx context.Context, p *Pilot, a *Action) error
}

// undoes: a left something that Undo can put back. A change of configuration
// that became a pull request did not.
func (h *Handler) undoes(a *Action) bool {
	if h == nil || h.Undo == nil || len(a.undo) == 0 {
		return false
	}
	var in editMemo
	return a.Action != pilotgate.ConfigEdit || a.memo(&in) && in.AuditID != 0
}

func (p *Pilot) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *Pilot) loc() *time.Location {
	if p.Location != nil {
		if l := p.Location(); l != nil {
			return l
		}
	}
	return time.Local
}

func (p *Pilot) lang() string {
	if p.Language != nil {
		return p.Language()
	}
	return "en"
}

func (p *Pilot) log() *slog.Logger {
	if p.Log != nil {
		return p.Log
	}
	return slog.Default()
}

func (p *Pilot) publish(data any) {
	if p.Publish != nil {
		p.Publish("pilot", data)
	}
}

func (p *Pilot) notify(n notify.Notification) {
	if p.Notify == nil {
		return
	}
	if n.At.IsZero() {
		n.At = p.now()
	}
	if n.Severity == "" {
		n.Severity = notify.SeverityInfo
	}
	if p.PublicURL != nil {
		if u := strings.TrimRight(p.PublicURL(), "/"); u != "" && n.Click == "" {
			n.Click = u + "/#/agents"
		}
	}
	p.Notify(n)
}

// Register adds an action kind. Init registers the built-in ones.
func (p *Pilot) Register(h *Handler) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.handlers == nil {
		p.handlers = map[string]*Handler{}
	}
	p.handlers[h.ID] = h
}

func (p *Pilot) handler(id string) *Handler {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.handlers[id]
}

// Init registers the built-in actions and the review and audit handlers.
// Call it once, before Start.
func (p *Pilot) Init() {
	for _, h := range builtins() {
		p.Register(h)
	}
	if p.Review != nil {
		p.Review.HandleApprove("pilot.approve", func(ctx context.Context, data json.RawMessage) error {
			var d struct {
				ID int64 `json:"id"`
			}
			json.Unmarshal(data, &d)
			return p.approve(ctx, d.ID, review.DecidedBy(ctx))
		})
		p.Review.HandleReject("pilot.approve", func(ctx context.Context, data json.RawMessage) error {
			var d struct {
				ID int64 `json:"id"`
			}
			json.Unmarshal(data, &d)
			by := orSomeone(review.DecidedBy(ctx))
			// Only a proposal still waiting: a «no» must not rewrite an
			// action that ran, or may have run, as rejected.
			res, err := p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state='rejected', note=? WHERE id=? AND state='awaiting'`, "Rejected by "+by, d.ID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return nil
			}
			p.publish(map[string]any{"id": d.ID})
			if a, ok := p.get(ctx, d.ID); ok && p.Overridden != nil {
				p.Overridden(ctx, a, "rejected", by)
			}
			return nil
		})
	}
	if p.Audit != nil {
		// "Undo" on the audit page reverses the pilot's action.
		p.Audit.Handle("pilot.undo", func(ctx context.Context, data json.RawMessage) error {
			var d struct {
				ID int64 `json:"id"`
			}
			json.Unmarshal(data, &d)
			who := audit.UndoneBy(ctx)
			if who == "" {
				who = "a person from the audit page"
			}
			return p.undo(ctx, d.ID, who, false)
		})
	}
}

// interrupted is the result of an action the hub stopped in the middle of.
const interrupted = "Farranest restarted while applying it: check whether it took effect"

// recoverInterrupted runs at start, before review.Reopen (which would clear
// who decided). An action still «applying» is one the hub stopped in the
// middle of, approved by a person or automatic: whether it took effect is
// unknown. It ends failed for a person to check; left applying, openLocked
// would answer «already in progress» for its target forever. A flow that
// resumes on its own (an update run) still reports through Done, which
// replaces this result. Then every open review item of the pilot whose action
// no longer waits is closed: left open, approving would fail and rejecting
// would hide an action that may have run.
func (p *Pilot) recoverInterrupted(ctx context.Context) {
	rows, err := p.DB.QueryContext(ctx, `SELECT id FROM pilot_actions WHERE state='applying'`)
	if err != nil {
		return
	}
	var stuck []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			stuck = append(stuck, id)
		}
	}
	rows.Close()
	for _, id := range stuck {
		if p.Running != nil && p.Running(ctx, id) {
			continue
		}
		res, err := p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state='failed', verified_at=?, result=? WHERE id=? AND state='applying'`, p.now().UnixMilli(), interrupted, id)
		if err != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n != 1 {
			continue
		}
		if a, ok := p.get(ctx, id); ok {
			p.auditReason(ctx, a, "failed: "+interrupted, false)
			p.notify(notify.Notification{Kind: "pilot.failed", Title: "The pilot did not finish it",
				Message: fmt.Sprintf("%s. %s", a.Title, interrupted), Severity: notify.SeverityWarning, Tags: []string{"warning"}})
		}
		p.publish(map[string]any{"id": id})
	}
	p.settle(ctx)
	// A rejected action closes its item as rejected and one that ended without
	// being applied as seen; any other state means it was approved.
	if _, err := p.DB.ExecContext(ctx, `UPDATE review_items SET
		state=CASE (SELECT a.state FROM pilot_actions a WHERE a.review_id=review_items.id) WHEN 'rejected' THEN 'rejected' WHEN 'skipped' THEN 'acked' ELSE 'approved' END,
		decided_at=coalesce(decided_at,?), decided_by=coalesce(decided_by,'system')
		WHERE kind='approval' AND resource='pilot' AND state='open'
		AND EXISTS (SELECT 1 FROM pilot_actions a WHERE a.review_id=review_items.id AND a.state<>'awaiting')`, p.now().UnixMilli()); err != nil {
		p.log().Warn("pilot: could not close decided review items", "err", err)
	}
}

func orSomeone(s string) string {
	if s == "" {
		return "a person"
	}
	return s
}

// sys is the pilot's caller for one action. Its scopes are what the action's
// API calls need; never more.
func sys(scopes ...string) caller.Caller { return caller.System(scopes...) }

// --- the gate ---

// weighLocked is what may be done with r now, before it is written down: an ID
// in the answer is the action that already stands for it. self is r's own
// action when it already has one (0: none).
func (p *Pilot) weighLocked(ctx context.Context, r pilotgate.Request, self int64) pilotgate.Decision {
	h := p.handlers[r.Action]
	if h == nil {
		return pilotgate.Decision{Mode: pilotgate.Never, Note: "action unknown to the pilot"}
	}
	if p.ReadOnly && (r.Action == pilotgate.UpdatesPatch || pilotgate.OnIncident(r.Action)) {
		return pilotgate.Decision{Mode: pilotgate.Never, Note: "Farranest is in read-only mode"}
	}
	set := p.settings()
	mode := pilotgate.Mode(set.Mode(r.Action))
	if h.Locked != "" && mode == pilotgate.Auto {
		mode = pilotgate.Ask
	}
	if mode == pilotgate.Never {
		return pilotgate.Decision{Mode: pilotgate.Never, Note: "this action's policy is 'never'"}
	}
	escalated := ""
	if blocked, byPerson, note := p.blockedLocked(ctx, h, r, self); blocked {
		if byPerson || !r.Escalate {
			return pilotgate.Decision{Mode: pilotgate.Never, Note: note}
		}
		escalated = note + ": a person decides"
	}
	if id, state := p.openLocked(ctx, r.Action, r.Target, self); id != 0 {
		if state == "awaiting" {
			return pilotgate.Decision{Mode: pilotgate.Ask, ID: id, Note: "already awaiting approval"}
		}
		return pilotgate.Decision{Mode: pilotgate.Never, ID: id, Note: "already in progress"}
	}
	if id, state := p.sharedLocked(ctx, r, self); id != 0 {
		if state == "awaiting" {
			return pilotgate.Decision{Mode: pilotgate.Ask, ID: id, Note: "another incident already asks for it: awaiting approval"}
		}
		return pilotgate.Decision{Mode: pilotgate.Never, ID: id, Note: "already in progress for another incident"}
	}
	if p.labelledOff(r) {
		return pilotgate.Decision{Mode: pilotgate.Never, Note: "the container has farranest.pilot=off"}
	}
	note := ""
	if mode == pilotgate.Ask && h.Locked != "" {
		note = h.Locked
	}
	if escalated != "" {
		mode, note = pilotgate.Ask, escalated
	}
	if mode == pilotgate.Auto && p.brakedLocked(ctx, r.Source) != nil {
		mode, note = pilotgate.Ask, brakeNote
	}
	if mode == pilotgate.Auto && set.Paused {
		mode, note = pilotgate.Ask, pausedNote
	}
	if mode == pilotgate.Auto {
		if m := p.HandsOff.Touched(ctx, handsoff.Action(r.Target, r.Params)); m != nil {
			mode, note = pilotgate.Ask, m.Note()
		}
	}
	if mode == pilotgate.Auto {
		max := set.MaxPerHour
		if max <= 0 {
			max = 10
		}
		// At the limit the pilot stops and says so once; the detectors and
		// the flows ask again later, so nothing is lost and nothing piles up
		// as approvals. An agent doesn't ask again: its action waits for a
		// person instead.
		if p.usedLocked(ctx) >= max {
			p.capReachedLocked(ctx, max)
			if !r.Escalate {
				return pilotgate.Decision{Mode: pilotgate.Never, Note: fmt.Sprintf("limit of %d actions per hour: I'll do it later", max)}
			}
			mode, note = pilotgate.Ask, fmt.Sprintf("limit of %d actions per hour: waiting for a person", max)
		}
	}
	return pilotgate.Decision{Mode: mode, Note: note}
}

// Decide applies the policy, the pause switch, the hourly limit and the
// farranest.pilot=off label to an action a flow wants to take.
func (p *Pilot) Decide(ctx context.Context, r pilotgate.Request) pilotgate.Decision {
	if pilotgate.OnIncident(r.Action) {
		p.settle(ctx)
		var in runbookParams
		if json.Unmarshal(r.Params, &in) == nil && (p.over(ctx, in.IncidentID) || in.FindingID != 0 && p.gone(ctx, in.FindingID)) {
			return pilotgate.Decision{Mode: pilotgate.Never, Note: in.closed().Error()}
		}
	}
	// Read before the lock: it goes through the API.
	was, unread := p.look(ctx, r)
	p.mu.Lock()
	defer p.mu.Unlock()
	d := p.weighLocked(ctx, r, 0)
	if d.Mode == pilotgate.Never || d.ID != 0 {
		return d
	}
	mode, note := d.Mode, d.Note
	state := "applying"
	if mode == pilotgate.Ask {
		state = "awaiting"
	}
	if r.Source == "" {
		r.Source = "rule"
	}
	why := r.Reason
	if r.Detail != "" {
		r.Reason = strings.TrimSpace(why + "\n" + r.Detail)
	}
	id := p.insertLocked(ctx, r, string(mode), state, note)
	if id == 0 {
		return pilotgate.Decision{Mode: pilotgate.Never, Note: "could not record the action"}
	}
	if mode == pilotgate.Ask {
		p.remember(ctx, id, was, unread)
		asked := r
		asked.Reason = why
		p.ask(ctx, id, asked, note)
	}
	p.publish(map[string]any{"id": id})
	return pilotgate.Decision{Mode: mode, ID: id, Note: note}
}

// askNotify tells the person an agent's action waits for them. The notice
// leads to that approval in the web and approves nothing by itself: whoever
// opens it needs their session, as for anything else.
func (p *Pilot) askNotify(ctx context.Context, reviewID int64, r pilotgate.Request, summary string) {
	agent, ok := strings.CutPrefix(r.Source, "agent:")
	if !ok {
		return
	}
	// The action, written by Farranest, goes first; the agent's reason may
	// have been steered by a hostile log, so it is labelled as the AI's.
	msg := fmt.Sprintf("Action: %s.", r.Title)
	if summary != "" {
		msg = fmt.Sprintf("Action: %s. According to the AI, check it before approving: %s", r.Title, summary)
	}
	if r.Action == pilotgate.CommandRun {
		// Not even the agent's reason, which may quote the command: a notice
		// goes through other servers and stays on a locked screen.
		msg = fmt.Sprintf("Action: %s. Read the whole command in Farranest before you decide.", r.Title)
	}
	if len(r.Detail) > maxNotice {
		msg = fmt.Sprintf("Action: %s. What it changes does not fit in a notice: read all of it in Farranest before you decide.", r.Title)
	}
	n := notify.Notification{Kind: "pilot.ask", Title: fmt.Sprintf("Agent '%s' proposes: %s", agent, r.Title), Message: msg,
		Severity: notify.SeverityWarning, Tags: []string{"raised_hand"}}
	if p.PublicURL != nil {
		if base := strings.TrimRight(p.PublicURL(), "/"); base != "" {
			n.Click = fmt.Sprintf("%s/#/?review=%d", base, reviewID)
			n.Actions = []notify.Action{{Action: "view", Label: "Review it", URL: n.Click}}
		}
	}
	p.notify(n)
}

// maxNotice is what of an action's detail fits in a notice on a phone.
const maxNotice = 1200

// Done records how an Auto action a flow applied itself ended. It also hears
// about actions the pilot applied itself through a flow that reports back
// (an approved update): those it leaves to their own verification.
func (p *Pilot) Done(ctx context.Context, id int64, err error) {
	a, ok := p.get(ctx, id)
	if !ok {
		return
	}
	switch {
	case a.State == "failed" && a.Result != nil && *a.Result == interrupted:
		// Marked at start while its flow was still going: the real outcome wins.
	case a.State == "done", a.State == "failed", a.State == "undone", a.State == "rejected", a.State == "skipped":
		return
	}
	h := p.handler(a.Action)
	now := p.now()
	if errors.Is(err, pilotgate.ErrSkipped) {
		p.skipped(ctx, a, err)
		return
	}
	if err != nil {
		res := err.Error()
		p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state='failed', applied_at=coalesce(applied_at,?), verified_at=?, result=? WHERE id=?`, now.UnixMilli(), now.UnixMilli(), res, id)
		a.State = "failed"
		p.auditReason(ctx, a, "failed: "+res, false)
		p.publish(map[string]any{"id": id})
		return
	}
	if a.State == "verifying" {
		p.wake()
		return
	}
	var undo any
	link := ""
	if h != nil && h.AfterDone != nil {
		undo, link = h.AfterDone(ctx, p, a)
	}
	state := "done"
	if h != nil && h.Verify != nil {
		state = "verifying"
	}
	p.markApplied(ctx, a, undo, link, state, "")
	if state == "verifying" {
		p.wake()
	}
}

// --- running actions ---

// Submit is the path for the pilot's own detectors: decide, then apply when Auto.
func (p *Pilot) Submit(ctx context.Context, r pilotgate.Request) pilotgate.Decision {
	d := p.Decide(ctx, r)
	if d.Mode == pilotgate.Auto && d.ID != 0 {
		p.run(ctx, d.ID)
		if a, ok := p.get(ctx, d.ID); ok && a.State == "awaiting" {
			d.Mode, d.Note = pilotgate.Ask, ""
			if a.Note != nil {
				d.Note = *a.Note
			}
		} else if ok && a.State == "skipped" && a.Result != nil {
			return pilotgate.Decision{Mode: pilotgate.Never, Note: *a.Result}
		}
	}
	return d
}

func (p *Pilot) approve(ctx context.Context, id int64, by string) error {
	a, ok := p.get(ctx, id)
	if !ok {
		return sql.ErrNoRows
	}
	if a.Action == pilotgate.CommandRun && a.State == "awaiting" && !sawCard(ctx, a) {
		return NotNow{Msg: "A command is approved from its card, with the whole command in view. Reload the page and read it there"}
	}
	// Claim it first: two approvals at once must not apply it twice.
	res, err := p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state='applying', note=? WHERE id=? AND state='awaiting'`, "Approved by "+orSomeone(by), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		if cur, ok := p.get(ctx, id); ok {
			a = cur
		}
		return decidedElsewhere(a)
	}
	same, err := p.unchanged(ctx, a)
	changed := ErrChanged
	if a.Action == pilotgate.CommandRun {
		p.checkAgain(ctx, a)
		var in runbookParams
		if a.param(&in) == nil && !p.overFor(ctx, a, &in) { // run says that it is over
			if _, changed, err = p.commandCard(ctx, a); changed != nil {
				same = false
			}
		}
	}
	if err != nil {
		// Nothing was tried: it goes on waiting, and whoever approved hears why.
		p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state='awaiting', note=? WHERE id=?`, a.Note, id)
		return err
	}
	if !same {
		p.skipped(ctx, a, changed)
		return decidedElsewhere(a)
	}
	// Claimed and attempted: a failure is already in the action and the
	// audit log. Returned, it would reopen the review item, which then could
	// only be rejected, on an action that was tried.
	if err := p.run(ctx, id); errors.As(err, new(NotNow)) {
		p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state='awaiting', note=? WHERE id=?`, a.Note, id)
		return err
	} else if err != nil {
		// Whoever approved got «approved»: the failure reaches them here.
		p.notify(notify.Notification{Kind: "pilot.failed", Title: "The pilot could not apply it",
			Message: fmt.Sprintf("%s. Approved by %s, but it failed: %s", a.Title, orSomeone(by), err), Severity: notify.SeverityWarning, Tags: []string{"warning"}})
	}
	if cur, ok := p.get(ctx, id); ok && cur.State == "skipped" {
		return decidedElsewhere(cur)
	}
	return nil
}

// run applies a recorded action through its handler.
func (p *Pilot) run(ctx context.Context, id int64) error {
	a, ok := p.get(ctx, id)
	if !ok {
		return sql.ErrNoRows
	}
	h := p.handler(a.Action)
	if h == nil || h.Apply == nil {
		p.setState(ctx, id, "skipped", "The pilot does not apply this action", nil)
		return errors.New("no handler applies it")
	}
	if !p.ready(ctx, a) {
		return nil
	}
	undo, link, err := h.Apply(ctx, p, a)
	if errors.As(err, new(NotNow)) {
		return err // nothing was tried: approve leaves it waiting
	}
	if errors.Is(err, pilotgate.ErrSkipped) {
		p.skipped(ctx, a, err)
		return nil
	}
	if err != nil {
		res := err.Error()
		now := p.now()
		// What Apply returns with an error is a change that stayed.
		var left any
		if undo != nil {
			b, _ := json.Marshal(undo)
			left = string(b)
		}
		p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state='failed', applied_at=?, verified_at=?, result=?, undo=? WHERE id=?`, now.UnixMilli(), now.UnixMilli(), res, left, id)
		p.auditReason(ctx, a, "could not apply: "+res, false)
		p.log().Info("pilot: action failed", "action", a.Action, "target", a.Target, "err", err)
		p.publish(map[string]any{"id": id})
		p.checkBrake(ctx, a)
		return err
	}
	state := "done"
	if h.Verify != nil {
		state = "verifying"
	}
	p.markApplied(ctx, a, undo, link, state, "")
	if state == "verifying" {
		p.wake()
	}
	return nil
}

func (p *Pilot) markApplied(ctx context.Context, a *Action, undo any, link, state, result string) {
	now := p.now()
	var u any
	if undo != nil {
		b, _ := json.Marshal(undo)
		if string(b) != "null" {
			u = string(b)
			a.undo = b
		}
	}
	var l any
	if link != "" {
		l = link
	}
	var verifyAt any
	h := p.handler(a.Action)
	if state == "verifying" && h != nil {
		verifyAt = now.Add(h.VerifyAfter).UnixMilli()
	}
	var res any
	if result != "" {
		res = result
	}
	var verified any
	if state == "done" {
		verified = now.UnixMilli()
	}
	p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state=?, applied_at=?, undo=coalesce(?,undo), link=coalesce(?,link), verify_at=?, verified_at=?, result=coalesce(?,result) WHERE id=?`,
		state, now.UnixMilli(), u, l, verifyAt, verified, res, a.ID)
	a.State = state
	p.auditReason(ctx, a, "", h.undoes(a))
	p.publish(map[string]any{"id": a.ID})
}

// auditReason writes the pilot's own audit entry: what it did and why. The
// API call it made is in the audit too, as "system".
func (p *Pilot) auditReason(ctx context.Context, a *Action, outcome string, undoable bool) {
	if p.Audit == nil {
		return
	}
	// Each step wraps the previous text in one catalog format, so l10n
	// translates the whole summary piece by piece.
	summary := a.Title
	if a.Reason != "" {
		summary = fmt.Sprintf("%s. Reason: %s", summary, a.Reason)
	}
	if a.Source == "ai" {
		summary += " (suggested by the AI)"
	} else if ag, ok := strings.CutPrefix(a.Source, "agent:"); ok {
		summary = fmt.Sprintf("%s (asked by agent '%s')", summary, ag)
	}
	if outcome != "" {
		summary = fmt.Sprintf("%s. Result: %s", summary, outcome)
	}
	var undo *audit.Undo
	if undoable {
		undo = audit.NewUndo("pilot.undo", map[string]int64{"id": a.ID})
	}
	aid := p.Audit.Record(ctx, Actor, "pilot."+a.Action, a.Target, summary, undo)
	if undoable && aid != 0 {
		p.DB.ExecContext(ctx, `UPDATE pilot_actions SET audit_id=? WHERE id=?`, aid, a.ID)
	}
}

// --- verification ---

func (p *Pilot) wake() {
	if p.kick == nil {
		return
	}
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

// verifyDue checks every action whose verification is due. Pending
// verifications live in the table, so a restart picks them up.
func (p *Pilot) verifyDue(ctx context.Context) {
	rows, err := p.DB.QueryContext(ctx, `SELECT id FROM pilot_actions WHERE state='verifying' AND verify_at<=? ORDER BY verify_at`, p.now().UnixMilli())
	if err != nil {
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		p.verifyOne(ctx, id)
	}
}

// fromVerifying changes an action only if it still waits for its verification:
// a person may undo it while it is being checked.
func (p *Pilot) fromVerifying(ctx context.Context, id int64, set string, args ...any) bool {
	res, err := p.DB.ExecContext(ctx, `UPDATE pilot_actions SET `+set+` WHERE id=? AND state='verifying'`, append(args, id)...)
	if err != nil {
		p.log().Error("pilot: could not record a verification", "action", id, "err", err)
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

func (p *Pilot) verifyOne(ctx context.Context, id int64) {
	a, ok := p.get(ctx, id)
	if !ok || a.State != "verifying" {
		return
	}
	h := p.handler(a.Action)
	if h == nil || h.Verify == nil {
		p.setState(ctx, id, "done", "", nil)
		return
	}
	pending, result, err := h.Verify(ctx, p, a)
	now := p.now()
	switch {
	case pending:
		p.fromVerifying(ctx, id, `verify_at=?`, now.Add(30*time.Second).UnixMilli())
		return
	case err == nil:
		if !p.fromVerifying(ctx, id, `state='done', verified_at=?, result=?`, now.UnixMilli(), nullable(result)) {
			return
		}
		p.publish(map[string]any{"id": id})
		if p.Verified != nil {
			p.Verified(ctx, id)
		}
		return
	case errors.Is(err, pilotgate.ErrSkipped):
		if p.fromVerifying(ctx, id, `state='skipped'`) {
			p.skipped(ctx, a, err)
		}
		return
	}
	res := err.Error()
	if !p.fromVerifying(ctx, id, `verified_at=?, result=?`, now.UnixMilli(), res) {
		return
	}
	a.Result = &res
	if p.Unfixed != nil {
		p.Unfixed(ctx, id)
	}
	if h.undoes(a) {
		uerr := p.undo(ctx, id, autoUndo, true)
		if cur, ok := p.get(ctx, id); ok && cur.State == "undone" && (cur.Note == nil || *cur.Note != pilotgate.UndoneByPilot) {
			return // a person had put it back already, or did meanwhile
		}
		left := (*audit.Undone)(nil)
		if uerr == nil || errors.As(uerr, &left) {
			msg := fmt.Sprintf("%s. The verification failed: %s. I undid it.", a.Title, res)
			if left != nil {
				msg = fmt.Sprintf("%s. The verification failed: %s. I undid it. %s", a.Title, res, left)
			}
			p.notify(notify.Notification{Kind: "pilot.undone", Title: "The pilot undid a change",
				Message: msg, Severity: notify.SeverityWarning, Tags: []string{"leftwards_arrow_with_hook"}})
			p.checkBrake(ctx, a)
			return
		}
		res = fmt.Sprintf("%s. It could not be undone, so the change is still there: %v", res, uerr)
	}
	p.setState(ctx, id, "failed", "", &res)
	p.auditReason(ctx, a, "the verification failed: "+res, false)
	p.notify(notify.Notification{Kind: "pilot.failed", Title: "The pilot did not fix it",
		Message: fmt.Sprintf("%s. Result: %s", a.Title, res), Severity: notify.SeverityWarning, Tags: []string{"warning"}})
	p.checkBrake(ctx, a)
}

// UndoAction is the web's "Undo": through the audit entry when there is
// one, so the audit shows it as undone too.
func (p *Pilot) UndoAction(ctx context.Context, id int64, actor string) error {
	a, ok := p.get(ctx, id)
	if !ok {
		return sql.ErrNoRows
	}
	if !a.Undoable {
		return ErrNotUndoable
	}
	if a.auditID != 0 && p.Audit != nil {
		if err := p.Audit.Undo(ctx, a.auditID, actor); err == nil || errors.As(err, new(*audit.Undone)) {
			p.DB.ExecContext(ctx, `UPDATE pilot_actions SET note=? WHERE id=?`, "Undone by "+actor, id)
			return err
		} else if !errors.Is(err, audit.ErrNotUndoable) {
			return err
		}
	}
	return p.undo(ctx, id, actor, false)
}

// autoUndo is who undoes an action that did not work.
const autoUndo = "the pilot, because the verification failed"

var ErrNotUndoable = errors.New("not_undoable")

// errBack is what an Undo returns when what it undoes is already as it was: the
// change never got made, or a person put it back.
var errBack = errors.New("already as it was")

func (p *Pilot) undo(ctx context.Context, id int64, who string, automatic bool) error {
	a, ok := p.get(ctx, id)
	if !ok {
		return sql.ErrNoRows
	}
	// A skipped action changed nothing, so there is nothing to undo. A failed
	// one still can be: its automatic undo may have failed and a person retries.
	h := p.handler(a.Action)
	if !h.undoes(a) || !slices.Contains([]string{"done", "verifying", "failed"}, a.State) {
		return ErrNotUndoable
	}
	var left *audit.Undone // undone, with something still wrong
	err := h.Undo(ctx, p, a)
	if errors.Is(err, errBack) {
		if automatic {
			automatic, who = false, orSomeone("")
		}
	} else if err != nil && !errors.As(err, &left) {
		return err
	}
	note := "Undone by " + who
	p.setState(ctx, id, "undone", note, nil)
	if automatic {
		p.auditReason(ctx, a, "the verification failed and I undid it", false)
	} else if p.Overridden != nil {
		p.Overridden(ctx, a, "undone", who)
	}
	if left != nil {
		return left
	}
	return nil
}

// --- storage helpers ---

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (p *Pilot) settings() settings.Pilot {
	if p.Settings == nil {
		return settings.DefaultPilot()
	}
	return p.Settings()
}

// skipped records an action that ended without changing anything and without
// anything being wrong (pilotgate.ErrSkipped): no notice, outside the limit.
func (p *Pilot) skipped(ctx context.Context, a *Action, err error) {
	res := err.Error()
	p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state='skipped', verified_at=?, result=? WHERE id=?`, p.now().UnixMilli(), res, a.ID)
	a.State = "skipped"
	p.auditReason(ctx, a, res, false)
	p.publish(map[string]any{"id": a.ID})
}

func (p *Pilot) setState(ctx context.Context, id int64, state, note string, result *string) {
	var n, r any
	if note != "" {
		n = note
	}
	if result != nil {
		r = *result
	}
	p.DB.ExecContext(ctx, `UPDATE pilot_actions SET state=?, note=coalesce(?,note), result=coalesce(?,result) WHERE id=?`, state, n, r, id)
	p.publish(map[string]any{"id": id})
}

func (p *Pilot) insertLocked(ctx context.Context, r pilotgate.Request, mode, state, note string) int64 {
	var params any
	if len(r.Params) > 0 {
		params = string(r.Params)
	}
	// A correction's params are what undoes it: kept before the change, it can
	// be undone even if Farranest stops right after making it.
	var undo any
	if r.Action == pilotgate.MonitorsFix {
		undo = params
	}
	res, err := p.DB.ExecContext(ctx, `INSERT INTO pilot_actions(action,target,title,reason,source,mode,state,note,params,undo,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		r.Action, r.Target, r.Title, r.Reason, r.Source, mode, state, nullable(note), params, undo, p.now().UnixMilli())
	if err != nil {
		p.log().Warn("pilot: could not record the action", "err", err)
		return 0
	}
	id, _ := res.LastInsertId()
	return id
}

// openLocked finds an action on the same target still waiting or running.
func (p *Pilot) openLocked(ctx context.Context, action, target string, self int64) (int64, string) {
	var id int64
	var state string
	p.DB.QueryRowContext(ctx, `SELECT id, state FROM pilot_actions WHERE action=? AND target=? AND id<>? AND state IN ('awaiting','applying','verifying') ORDER BY id DESC LIMIT 1`, action, target, self).Scan(&id, &state)
	return id, state
}

// blockedLocked: a person rejected or undid this before, or the same change did
// not work in that app (byPerson: not even to be asked), or it already ran once
// and the action only runs once per target.
func (p *Pilot) blockedLocked(ctx context.Context, h *Handler, r pilotgate.Request, self int64) (blocked, byPerson bool, note string) {
	var state string
	err := p.DB.QueryRowContext(ctx, `SELECT state FROM pilot_actions WHERE action=? AND target=? AND state IN ('rejected','undone') ORDER BY id DESC LIMIT 1`, r.Action, r.Target).Scan(&state)
	if err == nil {
		if state == "rejected" {
			return true, true, "rejected before: I won't propose it again"
		}
		return true, true, "undone before: I won't do it again"
	}
	if pilotgate.Refused(ctx, p.DB, r) {
		return true, true, "a person already said no to this same change"
	}
	if pilotgate.Undid(ctx, p.DB, r, p.now()) {
		return true, true, "this same change was already tried in this app and did not work"
	}
	if h.Once {
		var n int
		p.DB.QueryRowContext(ctx, `SELECT count(*) FROM pilot_actions WHERE action=? AND target=? AND id<>? AND state<>'skipped'`, r.Action, r.Target, self).Scan(&n)
		if n > 0 {
			return true, false, "already tried once"
		}
	}
	return false, false, ""
}

// usedLocked counts the automatic actions of the last hour, by when they were
// applied: one may have waited for longer than that. Purges of old
// archives (archive rows without params) have their own budget, purgePerHour.
func (p *Pilot) usedLocked(ctx context.Context) int {
	var n int
	p.DB.QueryRowContext(ctx, `SELECT count(*) FROM pilot_actions WHERE mode='auto' AND (state='applying' OR coalesce(applied_at,created_at)>?) AND state NOT IN ('skipped','awaiting','rejected')
		AND NOT (action=? AND params IS NULL)`, p.now().Add(-time.Hour).UnixMilli(), pilotgate.MonitorsArchive).Scan(&n)
	return n
}

// UsedThisHour is for the status.
func (p *Pilot) UsedThisHour(ctx context.Context) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.usedLocked(ctx)
}

// --- the agents' brake ---

// BrakeAfter is how many automatic actions of one agent in a row, on any
// target, may fail their verification before it only proposes.
const BrakeAfter = 3

const brakeNote = "its last automatic actions fixed nothing: it proposes until a person releases its brake"

// brakedLocked says since when source (an agent) is braked; nil: it isn't.
func (p *Pilot) brakedLocked(ctx context.Context, source string) *time.Time {
	if !strings.HasPrefix(source, "agent:") {
		return nil
	}
	return p.stateTime(ctx, "brake:"+source)
}

// Braked is brakedLocked for the API.
func (p *Pilot) Braked(ctx context.Context, source string) *time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.brakedLocked(ctx, source)
}

// Release lets a braked agent act on its own again, in what its policies allow.
func (p *Pilot) Release(ctx context.Context, source, by string) {
	p.mu.Lock()
	res, err := p.DB.ExecContext(ctx, `DELETE FROM pilot_state WHERE key=?`, "brake:"+source)
	p.mu.Unlock()
	if err != nil {
		p.log().Error("pilot: could not release a brake", "source", source, "err", err)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 && p.Audit != nil {
		p.Audit.Record(ctx, by, "pilot.brake.release", source, "Acts on its own again: "+source, nil)
	}
}

// checkBrake runs after an automatic action of an agent failed: with its
// last BrakeAfter automatic actions failed, the agent only proposes from now
// on, and the person hears it once.
func (p *Pilot) checkBrake(ctx context.Context, a *Action) {
	if !strings.HasPrefix(a.Source, "agent:") || a.Mode != string(pilotgate.Auto) {
		return
	}
	p.mu.Lock()
	rows, err := p.DB.QueryContext(ctx, `SELECT CASE WHEN state='undone' AND note=? THEN 'failed' ELSE state END FROM pilot_actions WHERE source=? AND mode='auto' AND state IN ('done','failed','undone') ORDER BY id DESC LIMIT ?`, pilotgate.UndoneByPilot, a.Source, BrakeAfter)
	failed := 0
	if err == nil {
		for rows.Next() {
			var st string
			rows.Scan(&st)
			if st == "failed" {
				failed++
			}
		}
		rows.Close()
	}
	trip := failed >= BrakeAfter && p.brakedLocked(ctx, a.Source) == nil
	if trip {
		p.putState(ctx, "brake:"+a.Source, p.now().Format(time.RFC3339))
	}
	p.mu.Unlock()
	if !trip {
		return
	}
	agent := strings.TrimPrefix(a.Source, "agent:")
	reason := fmt.Sprintf("Its last %d automatic actions fixed nothing (the last one: %s). From now on it proposes and a person decides; to let it act on its own again, release its brake in Agents.", BrakeAfter, a.Title)
	if p.Audit != nil {
		p.Audit.Record(ctx, Actor, "pilot.brake", a.Source, fmt.Sprintf("Agent '%s' now only proposes. %s", agent, reason), nil)
	}
	if p.OnBrake != nil {
		p.OnBrake(ctx, a.Source, reason)
	}
	p.notify(notify.Notification{Kind: "pilot.brake", Title: fmt.Sprintf("Agent '%s' now only proposes", agent),
		Message: reason, Severity: notify.SeverityWarning, Tags: []string{"stop_sign"}})
}

// capReachedLocked tells the person once per hour that the limit was reached.
func (p *Pilot) capReachedLocked(ctx context.Context, max int) {
	last := p.stateTime(ctx, "cap_notified")
	if last != nil && p.now().Sub(*last) < time.Hour {
		return
	}
	p.putState(ctx, "cap_notified", p.now().Format(time.RFC3339))
	msg := fmt.Sprintf("It has done %d things in the last hour. It stops and carries on with the rest when the hour is over (or raise the cap in Automation › Pilot).", max)
	if max == 1 {
		msg = "It has done 1 thing in the last hour. It stops and carries on with the rest when the hour is over (or raise the cap in Automation › Pilot)."
	}
	p.notify(notify.Notification{Kind: "pilot.limit", Title: "The pilot reached its limit",
		Message:  msg,
		Severity: notify.SeverityWarning, Tags: []string{"stop_sign"}})
}

func (p *Pilot) stateText(ctx context.Context, key string) string {
	var v string
	p.DB.QueryRowContext(ctx, `SELECT value FROM pilot_state WHERE key=?`, key).Scan(&v)
	return v
}

func (p *Pilot) stateTime(ctx context.Context, key string) *time.Time {
	t, err := time.Parse(time.RFC3339, p.stateText(ctx, key))
	if err != nil {
		return nil
	}
	return &t
}

func (p *Pilot) putState(ctx context.Context, key, value string) {
	p.DB.ExecContext(ctx, `INSERT INTO pilot_state(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
}

// labelledOff: the container a request is about has farranest.pilot=off.
func (p *Pilot) labelledOff(r pilotgate.Request) bool {
	c := containerOf(r)
	return c != "" && p.Labels != nil && strings.EqualFold(p.Labels(c)["farranest.pilot"], "off")
}

// containerOf finds the container a request is about, for farranest.pilot=off.
func containerOf(r pilotgate.Request) string {
	var p struct {
		ContainerID string `json:"containerId"`
	}
	if len(r.Params) > 0 {
		json.Unmarshal(r.Params, &p)
	}
	if p.ContainerID != "" {
		return p.ContainerID
	}
	for _, pre := range []string{"update:", "container:", "ctr:"} {
		if strings.HasPrefix(r.Target, pre) {
			return strings.TrimPrefix(r.Target, pre)
		}
	}
	return ""
}
