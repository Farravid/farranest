// Package notify delivers alerts through ntfy, a generic webhook and shoutrrr URLs, and sends
// Farranest's own heartbeat to an external push URL.
package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityWarning  Severity = "warning"
	SeverityCritical Severity = "critical"
)

type Notification struct {
	Kind      string    `json:"kind"` // down, degraded, recovered, flapping, stable, dependency, self-network, test
	Title     string    `json:"title"`
	Message   string    `json:"message"`
	Severity  Severity  `json:"severity"`
	Tags      []string  `json:"tags"`
	Click     string    `json:"click,omitempty"`
	MonitorID int64     `json:"monitorId,omitempty"`
	At        time.Time `json:"at"`
	// Event is alert.opened or alert.resolved for notices about incidents;
	// empty for notices such as "Farranest lost its network" or a test.
	Event string `json:"-"`
	// AlertIDs are the incidents this notice is about (several when a parent's
	// recovery releases dependants that are still down).
	AlertIDs []int64 `json:"-"`
	// Actions are ntfy buttons (approve/reject an action, open the web).
	Actions []Action `json:"-"`
	// Priority overrides the ntfy priority derived from Severity (1..5; 0 = derive).
	Priority int `json:"-"`
	// Webhook, when set, is sent as is instead of building a body from the
	// notice (approval.requested, alert.escalated).
	Webhook *WebhookEvent `json:"-"`
	// Monitor and Status name the monitor and its status for message templates.
	Monitor string `json:"-"`
	Status  string `json:"-"`
	// RouteSeverity, when set, decides which channels get the notice instead
	// of Severity: a recovery (info) reaches every channel that got the
	// outage it ends.
	RouteSeverity Severity `json:"-"`
	// bodyTemplated: Message is a person's template, which places the link itself.
	bodyTemplated bool
	// peopleOnly: the quiet-hours summary, which the webhook already got piece by piece.
	peopleOnly bool
}

// forPeople: ntfy and shoutrrr reach a person; the webhook reaches programs,
// which acknowledgements, silences and quiet hours never hold back.
func forPeople(ch Channel) bool { return ch.Name() != "webhook" }

// Rank orders severities; unknown and "" rank as info.
func Rank(s Severity) int {
	switch s {
	case SeverityCritical:
		return 2
	case SeverityWarning:
		return 1
	}
	return 0
}

// Effective is the severity that routes n: the higher of Severity and
// RouteSeverity. Everything that decides who gets a notice uses it.
func (n Notification) Effective() Severity {
	if Rank(n.RouteSeverity) > Rank(n.Severity) {
		return n.RouteSeverity
	}
	return n.Severity
}

// Passes reports whether n reaches a channel whose minimum severity is min.
func (n Notification) Passes(min string) bool {
	return Rank(n.Effective()) >= Rank(Severity(min))
}

// ValidSeverity accepts "" (everything) and the three severities.
func ValidSeverity(s string) bool {
	return s == "" || s == string(SeverityInfo) || s == string(SeverityWarning) || s == string(SeverityCritical)
}

// Action is an ntfy action button: "view" opens a URL, "http" sends a request.
type Action struct {
	Action string `json:"action"` // view | http
	Label  string `json:"label"`
	URL    string `json:"url"`
	Method string `json:"method,omitempty"`
	Clear  bool   `json:"clear,omitempty"`
}

// Payloads turns a notification into the webhook bodies to send, one per event,
// each with its stable event id (resent on retries so receivers can dedupe).
type Payloads func(ctx context.Context, n Notification) []WebhookEvent

type WebhookEvent struct {
	ID   string
	Body []byte
}

// NoticePayload is the body for notices that are not about an incident.
func NoticePayload(n Notification) WebhookEvent {
	b, _ := json.Marshal(map[string]any{
		"version": 1, "event": "notice", "kind": n.Kind, "severity": n.Severity,
		"title": n.Title, "message": n.Message, "at": n.At,
		"untrusted": []string{"message"},
	})
	return WebhookEvent{ID: fmt.Sprintf("notice-%d", n.At.UnixNano()), Body: b}
}

type Channel interface {
	Name() string
	Send(ctx context.Context, n Notification) error
}

func priority(m Notification) int {
	if m.Priority >= 1 && m.Priority <= 5 {
		return m.Priority
	}
	return ntfyPriority(m.Severity)
}

// ntfy priorities: 5 urgent, 4 high, 3 default.
func ntfyPriority(s Severity) int {
	switch s {
	case SeverityCritical:
		return 5
	case SeverityWarning:
		return 4
	}
	return 3
}

type Ntfy struct {
	Server, Topic, Token string
	Out                  *outbound.Registry
}

func (n *Ntfy) Name() string { return "ntfy" }

func (n *Ntfy) Send(ctx context.Context, m Notification) error {
	msg := map[string]any{
		"topic":    n.Topic,
		"title":    m.Title,
		"message":  m.Message,
		"priority": priority(m),
		"tags":     m.Tags,
		"click":    m.Click,
	}
	if len(m.Actions) > 0 {
		msg["actions"] = m.Actions
	}
	body, _ := json.Marshal(msg)
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(n.Server, "/"), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if n.Token != "" {
		req.Header.Set("Authorization", "Bearer "+n.Token)
	}
	return check(n.Out.Do(ctx, "ntfy", false, req))
}

type Webhook struct {
	URL, Secret string
	Out         *outbound.Registry
	Build       Payloads // nil: a notice body
}

func (w *Webhook) Name() string { return "webhook" }

func (w *Webhook) Send(ctx context.Context, m Notification) error {
	var evs []WebhookEvent
	if m.Webhook != nil {
		evs = []WebhookEvent{*m.Webhook}
	} else if w.Build != nil {
		evs = w.Build(ctx, m)
	}
	if len(evs) == 0 {
		evs = []WebhookEvent{NoticePayload(m)}
	}
	for _, ev := range evs {
		if err := w.post(ctx, ev); err != nil {
			return err
		}
	}
	return nil
}

func (w *Webhook) post(ctx context.Context, ev WebhookEvent) error {
	req, err := http.NewRequest(http.MethodPost, w.URL, bytes.NewReader(ev.Body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Farranest/1")
	req.Header.Set("X-Farranest-Event-Id", ev.ID)
	if w.Secret != "" {
		req.Header.Set("X-Farranest-Signature", Sign(w.Secret, ev.Body))
	}
	return check(w.Out.Do(ctx, "webhook", false, req))
}

// Sign is the X-Farranest-Signature value: "sha256=" + hex HMAC-SHA256 of the body.
func Sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func check(resp *http.Response, err error) error {
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("response %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// Dispatcher queues notifications and delivers them with retries.
type Dispatcher struct {
	Settings *settings.Service
	Out      *outbound.Registry
	Demo     bool
	Log      *slog.Logger
	Payloads Payloads // builds agent-facing webhook bodies (set by the API server)
	// Decorate may add context to a notice before it is queued (who tried to
	// fix an incident, set by the API server).
	Decorate func(n *Notification)
	// Muted reports whether people asked to hear no more about all these
	// incidents (acknowledged or silenced); set by the API server.
	Muted func(ids []int64) bool
	// Store keeps the notices held during quiet hours across restarts (nil: memory only).
	Store *store.Store
	queue chan Notification
	now   func() time.Time
	tick  time.Duration // how often Run looks for the end of quiet hours
}

func NewDispatcher(s *settings.Service, out *outbound.Registry, demo bool, log *slog.Logger) *Dispatcher {
	d := &Dispatcher{Settings: s, Out: out, Demo: demo, Log: log, queue: make(chan Notification, 256), now: time.Now, tick: 30 * time.Second}
	out.AddSource(d.destinations)
	return d
}

func (d *Dispatcher) destinations() []outbound.Destination {
	n := d.Settings.Get().Notifications
	var out []outbound.Destination
	if n.Ntfy.Server != "" && n.Ntfy.Topic != "" {
		out = append(out, outbound.Destination{ID: "ntfy", Destination: outbound.Host(n.Ntfy.Server), Purpose: "Send notices through ntfy", Module: "uptime", Enabled: n.Ntfy.Enabled, URL: n.Ntfy.Server})
	}
	if n.Webhook.URL != "" {
		out = append(out, outbound.Destination{ID: "webhook", Destination: outbound.Host(n.Webhook.URL), Purpose: "Send notices to the webhook", Module: "uptime", Enabled: n.Webhook.Enabled, URL: n.Webhook.URL})
	}
	if n.Heartbeat.URL != "" {
		out = append(out, outbound.Destination{ID: "heartbeat", Destination: outbound.Host(n.Heartbeat.URL), Purpose: "Farranest heartbeat, to know if it stops working", Module: "uptime", Optional: true, Enabled: n.Heartbeat.Enabled, URL: n.Heartbeat.URL})
	}
	for _, sh := range n.Shoutrrr {
		out = append(out, outbound.Destination{ID: "shoutrrr:" + sh.ID, Destination: shoutrrrHost(ShoutrrrScheme(d.Settings.Reveal(settings.FieldShoutrrrURL, sh.URL))), Purpose: "Send notices through " + sh.Name, Module: "uptime", Enabled: sh.Enabled})
	}
	return out
}

// shoutrrrHost names the host a service talks to when it is fixed; a service
// whose host is the user's own (generic, gotify, ...) keeps its scheme.
func shoutrrrHost(scheme string) string {
	if scheme == "telegram" {
		return "api.telegram.org"
	}
	return scheme
}

// routed is a channel with what it receives and how its messages read.
type routed struct {
	Channel
	route settings.Route
}

func (d *Dispatcher) channels(only string) []routed {
	cfg := d.Settings.Get().Notifications
	var out []routed
	if (only == "" && cfg.Ntfy.Enabled || only == "ntfy") && cfg.Ntfy.Topic != "" {
		out = append(out, routed{&Ntfy{Server: cfg.Ntfy.Server, Topic: cfg.Ntfy.Topic, Token: d.Settings.Reveal(settings.FieldNtfyToken, cfg.Ntfy.Token), Out: d.Out}, cfg.Ntfy.Route})
	}
	if (only == "" && cfg.Webhook.Enabled || only == "webhook") && cfg.Webhook.URL != "" {
		out = append(out, routed{&Webhook{URL: cfg.Webhook.URL, Secret: d.Settings.Reveal(settings.FieldWebhookSecret, cfg.Webhook.Secret), Out: d.Out, Build: d.Payloads}, settings.Route{MinSeverity: cfg.Webhook.MinSeverity}})
	}
	for _, sh := range cfg.Shoutrrr {
		if only == "" && sh.Enabled || only == "shoutrrr:"+sh.ID {
			out = append(out, routed{&Shoutrrr{ID: sh.ID, URL: d.Settings.Reveal(settings.FieldShoutrrrURL, sh.URL), Out: d.Out}, sh.Route})
		}
	}
	return out
}

// prepare applies the channel's templates to n.
func (d *Dispatcher) prepare(ch routed, n Notification) Notification {
	out, err := Templates{Title: ch.route.TitleTemplate, Body: ch.route.BodyTemplate}.apply(n)
	if err != nil {
		d.Log.Warn("notification template failed, default text sent", "channel", ch.Name(), "err", err)
	}
	return out
}

// ClickURL links a notification to the monitor page.
func (d *Dispatcher) ClickURL(monitorID int64) string {
	if monitorID == 0 {
		return ""
	}
	return d.PageURL(fmt.Sprintf("/uptime/%d", monitorID))
}

// PageURL links a notification to a page of the web; "" without a base URL.
func (d *Dispatcher) PageURL(page string) string {
	s := d.Settings.Get()
	base := s.Notifications.Ntfy.ClickBaseURL
	if base == "" {
		base = s.General.PublicURL
	}
	if base == "" {
		return ""
	}
	return strings.TrimRight(base, "/") + "/#" + page
}

// Reaches reports whether any channel that is on would get n.
func (d *Dispatcher) Reaches(n Notification) bool {
	for _, ch := range d.channels("") {
		if n.Passes(ch.route.MinSeverity) {
			return true
		}
	}
	return false
}

// Send queues n without blocking the caller.
func (d *Dispatcher) Send(n Notification) {
	if n.At.IsZero() {
		n.At = time.Now()
	}
	if n.Click == "" {
		n.Click = d.ClickURL(n.MonitorID)
	}
	if !d.Settings.Get().Notifications.MaintenanceNotices && strings.HasPrefix(n.Kind, "maintenance.") {
		return
	}
	if d.Decorate != nil {
		d.Decorate(&n)
	}
	lang := d.Settings.Get().General.Lang()
	n.Title, n.Message = l10n.Translate(lang, n.Title), l10n.Translate(lang, n.Message)
	n.Actions = slices.Clone(n.Actions)
	for i := range n.Actions {
		n.Actions[i].Label = l10n.Translate(lang, n.Actions[i].Label)
	}
	select {
	case d.queue <- n:
	default:
		d.Log.Warn("notification queue full, dropping", "title", n.Title)
	}
}

// Run delivers queued notices. Each channel has its own queue and worker: a
// channel that is down retries for ~40 s per notice, and that must not hold
// back the others (ntfy runs on a machine that can be the one that failed).
func (d *Dispatcher) Run(ctx context.Context) {
	type job struct {
		ch routed
		n  Notification
	}
	lanes := map[string]chan job{}
	held := d.loadHeld(ctx)
	tick := time.NewTicker(d.tick)
	defer tick.Stop()
	for {
		var n Notification
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if held.Count == 0 || d.quiet(d.now()) {
				continue
			}
			n = d.summary(held)
			held = heldNotices{}
			d.saveHeld(ctx, held)
		case n = <-d.queue:
		}
		if d.Demo {
			d.Log.Info("demo: notification not sent", "title", n.Title, "message", n.Message)
			continue
		}
		// Notices about an incident that resolves always go out: they close it.
		muted := n.Event != "alert.resolved" && len(n.AlertIDs) > 0 && d.Muted != nil && d.Muted(n.AlertIDs)
		hold := !muted && !n.peopleOnly && n.Effective() != SeverityCritical && d.quiet(n.At)
		if hold {
			held.add(n)
			d.saveHeld(ctx, held)
		}
		for _, ch := range d.channels("") {
			if !n.Passes(ch.route.MinSeverity) || forPeople(ch) && (muted || hold) || n.peopleOnly && !forPeople(ch) {
				continue
			}
			lane := lanes[ch.Name()]
			if lane == nil {
				lane = make(chan job, cap(d.queue))
				lanes[ch.Name()] = lane
				go func() {
					for {
						select {
						case <-ctx.Done():
							return
						case j := <-lane:
							d.deliver(ctx, j.ch, j.n)
						}
					}
				}()
			}
			select {
			case lane <- job{ch, n}:
			default:
				d.Log.Warn("notification queue full, dropping", "channel", ch.Name(), "title", n.Title)
			}
		}
	}
}

func (d *Dispatcher) quiet(t time.Time) bool {
	s := d.Settings.Get()
	return s.Notifications.Quiet.Active(t, s.General.Timezone)
}

const heldKey = "notify.quiet.held"

// heldShown is how many held notices the summary lists by name.
const heldShown = 20

// heldNotices is what quiet hours keep for the summary: the first notices,
// how many there were and the highest severity among them, so a long night
// of notices does not grow without bound.
type heldNotices struct {
	First []heldNotice `json:"first"`
	Count int          `json:"count"`
	Max   Severity     `json:"max,omitempty"`
}

type heldNotice struct {
	Title string    `json:"title"`
	At    time.Time `json:"at"`
}

func (h *heldNotices) add(n Notification) {
	h.Count++
	if Rank(n.Effective()) > Rank(h.Max) {
		h.Max = n.Effective()
	}
	if len(h.First) < heldShown {
		h.First = append(h.First, heldNotice{n.Title, n.At})
	}
}

func (d *Dispatcher) loadHeld(ctx context.Context) heldNotices {
	var h heldNotices
	if d.Store != nil {
		d.Store.GetJSON(ctx, heldKey, &h)
	}
	return h
}

func (d *Dispatcher) saveHeld(ctx context.Context, h heldNotices) {
	if d.Store == nil {
		return
	}
	if err := d.Store.PutJSON(ctx, heldKey, h); err != nil {
		d.Log.Warn("could not keep the notices held by quiet hours", "err", err)
	}
}

// summary is the one notice people get when quiet hours end: what was held,
// oldest first, at the highest severity among them so it reaches every
// channel one of them would have.
func (d *Dispatcher) summary(h heldNotices) Notification {
	s := d.Settings.Get()
	lang := s.General.Lang()
	loc, err := time.LoadLocation(s.General.Timezone)
	if err != nil {
		loc = time.UTC
	}
	out := Notification{Kind: "quiet.summary", Severity: SeverityInfo, RouteSeverity: h.Max, Tags: []string{"zzz"}, At: d.now(), peopleOnly: true}
	title := fmt.Sprintf("Quiet hours are over: %d notices", h.Count)
	if h.Count == 1 {
		title = "Quiet hours are over: 1 notice"
	}
	out.Title = l10n.Translate(lang, title)
	var lines []string
	for _, n := range h.First {
		lines = append(lines, n.At.In(loc).Format("15:04")+" "+n.Title)
	}
	if more := h.Count - len(h.First); more > 0 {
		lines = append(lines, l10n.Translate(lang, fmt.Sprintf("And %d more.", more)))
	}
	out.Message = strings.Join(lines, "\n")
	return out
}

func (d *Dispatcher) deliver(ctx context.Context, ch routed, n Notification) {
	n = d.prepare(ch, n)
	delays := []time.Duration{0, 2 * time.Second, 10 * time.Second, 30 * time.Second}
	var err error
	for _, wait := range delays {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		c, cancel := context.WithTimeout(ctx, 15*time.Second)
		err = ch.Send(c, n)
		cancel()
		if err == nil || errors.Is(err, outbound.ErrAirgap) {
			return
		}
	}
	d.Log.Warn("notification failed", "channel", ch.Name(), "title", n.Title, "err", err)
}

// Test sends a test notification synchronously through one channel.
func (d *Dispatcher) Test(ctx context.Context, channel string) error {
	chs := d.channels(channel)
	if len(chs) == 0 {
		return errors.New("not_configured")
	}
	if d.Demo {
		return nil
	}
	// A test ignores the minimum severity but uses the templates, so it shows them.
	lang := d.Settings.Get().General.Lang()
	n := Notification{Kind: "test", Title: l10n.Translate(lang, "Farranest test"), Message: l10n.Translate(lang, "If you read this, notices work."), Severity: SeverityInfo, Tags: []string{"white_check_mark"}, At: time.Now()}
	return chs[0].Send(ctx, d.prepare(chs[0], n))
}

// RunHeartbeat pings the external push URL so the person learns if Farranest dies.
func (d *Dispatcher) RunHeartbeat(ctx context.Context) {
	t := time.NewTimer(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		hb := d.Settings.Get().Notifications.Heartbeat
		interval := time.Duration(hb.Interval) * time.Second
		if interval < 30*time.Second {
			interval = 60 * time.Second
		}
		t.Reset(interval)
		if !hb.Enabled || hb.URL == "" || d.Demo {
			continue
		}
		req, err := http.NewRequest(http.MethodGet, hb.URL, nil)
		if err != nil {
			continue
		}
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		if err := check(d.Out.Do(c, "heartbeat", true, req)); err != nil && !errors.Is(err, outbound.ErrAirgap) {
			d.Log.Warn("heartbeat failed", "err", err)
		}
		cancel()
	}
}
