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
	"strings"
	"time"

	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/settings"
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
	queue    chan Notification
}

func NewDispatcher(s *settings.Service, out *outbound.Registry, demo bool, log *slog.Logger) *Dispatcher {
	d := &Dispatcher{Settings: s, Out: out, Demo: demo, Log: log, queue: make(chan Notification, 256)}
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
		out = append(out, outbound.Destination{ID: "shoutrrr:" + sh.ID, Destination: shoutrrrHost(ShoutrrrScheme(d.Settings.Reveal(sh.URL))), Purpose: "Send notices through " + sh.Name, Module: "uptime", Enabled: sh.Enabled})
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

func (d *Dispatcher) channels(only string) []Channel {
	cfg := d.Settings.Get().Notifications
	var out []Channel
	if (only == "" && cfg.Ntfy.Enabled || only == "ntfy") && cfg.Ntfy.Topic != "" {
		out = append(out, &Ntfy{Server: cfg.Ntfy.Server, Topic: cfg.Ntfy.Topic, Token: d.Settings.Reveal(cfg.Ntfy.Token), Out: d.Out})
	}
	if (only == "" && cfg.Webhook.Enabled || only == "webhook") && cfg.Webhook.URL != "" {
		out = append(out, &Webhook{URL: cfg.Webhook.URL, Secret: d.Settings.Reveal(cfg.Webhook.Secret), Out: d.Out, Build: d.Payloads})
	}
	for _, sh := range cfg.Shoutrrr {
		if only == "" && sh.Enabled || only == "shoutrrr:"+sh.ID {
			out = append(out, &Shoutrrr{ID: sh.ID, URL: d.Settings.Reveal(sh.URL), Out: d.Out})
		}
	}
	return out
}

// ClickURL links a notification to the monitor page.
func (d *Dispatcher) ClickURL(monitorID int64) string {
	s := d.Settings.Get()
	base := s.Notifications.Ntfy.ClickBaseURL
	if base == "" {
		base = s.General.PublicURL
	}
	if base == "" || monitorID == 0 {
		return ""
	}
	return strings.TrimRight(base, "/") + fmt.Sprintf("/#/uptime/%d", monitorID)
}

// Send queues n without blocking the caller.
func (d *Dispatcher) Send(n Notification) {
	if n.At.IsZero() {
		n.At = time.Now()
	}
	if n.Click == "" {
		n.Click = d.ClickURL(n.MonitorID)
	}
	if d.Decorate != nil {
		d.Decorate(&n)
	}
	lang := d.Settings.Get().General.Lang()
	n.Title, n.Message = l10n.Translate(lang, n.Title), l10n.Translate(lang, n.Message)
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
		ch Channel
		n  Notification
	}
	lanes := map[string]chan job{}
	for {
		select {
		case <-ctx.Done():
			return
		case n := <-d.queue:
			if d.Demo {
				d.Log.Info("demo: notification not sent", "title", n.Title, "message", n.Message)
				continue
			}
			for _, ch := range d.channels("") {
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
}

func (d *Dispatcher) deliver(ctx context.Context, ch Channel, n Notification) {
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
	return chs[0].Send(ctx, Notification{Kind: "test", Title: "Farranest test", Message: "If you read this, notices work.", Severity: SeverityInfo, Tags: []string{"white_check_mark"}, At: time.Now()})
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
