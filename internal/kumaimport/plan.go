// Package kumaimport reads an Uptime Kuma 2.x database (kuma.db) and plans
// the monitors, notification channels and maintenance windows Farranest can
// create from it. Whatever has no equivalent is reported with the reason,
// never dropped in silence.
package kumaimport

import (
	"encoding/json"
	"fmt"
	"math"
	"net"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/uptime"
)

// Kuma is what the importer takes from a kuma.db.
type Kuma struct {
	Monitors      []Monitor
	Notifications []Notification
	Maintenance   []Maintenance
}

type Tag struct{ Name, Value string }

// Monitor is a row of Kuma's monitor table, with its tags and notifications.
type Monitor struct {
	ID         int64
	Name, Type string
	Active     bool
	Parent     int64

	Interval, RetryInterval, MaxRetries int
	Timeout                             float64 // seconds
	UpsideDown                          bool

	URL, Method, Body, Headers string
	BodyEncoding               string // json | xml | form
	AuthMethod, BasicAuthUser  string
	BasicAuthPass, BearerToken string // plain: the engine seals them when the monitor is created
	TLSCert                    string
	ProxyID                    int64
	AcceptedStatus             string // JSON array, e.g. ["200-299"]
	IgnoreTLS                  bool

	Keyword       string
	InvertKeyword bool
	JSONPath      string
	JSONOperator  string
	ExpectedValue string

	Hostname  string
	Port      int
	DNSType   string
	DNSServer string

	DockerContainer, DockerHost string
	PushToken                   string

	Tags            []Tag
	NotificationIDs []int64
}

// Notification is a row of Kuma's notification table; Config is its JSON.
type Notification struct {
	ID     int64
	Name   string
	Active bool
	Config map[string]any
}

// Existing is what Farranest already has, to skip what was imported before.
type Existing struct {
	Monitors   []uptime.Config
	PushTokens map[string]bool
	Channels   []string // names
}

// Note is something that changed or was dropped on the way in.
type Note struct {
	Code  string `json:"code"`
	Value string `json:"value,omitempty"`
}

// Item is one Kuma element in the report. Name comes from the file: untrusted.
type Item struct {
	KumaID int64  `json:"kumaId"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	As     string `json:"as,omitempty"`
	Target string `json:"target,omitempty"`
	Action string `json:"action"` // create | skip
	Reason string `json:"reason,omitempty"`
	Notes  []Note `json:"notes"`
	ID     any    `json:"id,omitempty"`
}

type Report struct {
	Applied       bool   `json:"applied"`
	Monitors      []Item `json:"monitors"`
	Notifications []Item `json:"notifications"`
	Maintenance   []Item `json:"maintenance"`
}

// PlannedMonitor is a monitor to create; Item indexes Report.Monitors.
type PlannedMonitor struct {
	Item   int
	KumaID int64
	Config uptime.Config
	Token  string // push token kept from Kuma
}

// PlannedChannel is a shoutrrr channel to add; URL is plain until sealed.
type PlannedChannel struct {
	Item    int
	Name    string
	URL     string
	Enabled bool
}

// PlannedWindow is a maintenance window; KumaMonitors are mapped to the new
// monitor ids when they are created.
type PlannedWindow struct {
	Item         int
	Window       uptime.Window
	KumaMonitors []int64
}

type Plan struct {
	Report   Report
	Monitors []PlannedMonitor
	Channels []PlannedChannel
	Windows  []PlannedWindow
}

// Build maps k to Farranest. loc is Farranest's time zone (for Kuma's "same as
// server"); now decides which one-off maintenance windows already ended.
func Build(k *Kuma, ex Existing, loc *time.Location, now time.Time) Plan {
	p := Plan{Report: Report{Monitors: []Item{}, Notifications: []Item{}, Maintenance: []Item{}}}
	byID := map[int64]*Monitor{}
	for i := range k.Monitors {
		byID[k.Monitors[i].ID] = &k.Monitors[i]
	}
	created := map[int64]bool{}
	for i := range k.Monitors {
		m := &k.Monitors[i]
		it, cfg, token := planMonitor(m, byID, ex)
		p.Report.Monitors = append(p.Report.Monitors, it)
		if it.Action == "create" {
			created[m.ID] = true
			p.Monitors = append(p.Monitors, PlannedMonitor{Item: len(p.Report.Monitors) - 1, KumaID: m.ID, Config: cfg, Token: token})
		}
	}
	names := map[string]bool{}
	for _, n := range ex.Channels {
		names[strings.ToLower(strings.TrimSpace(n))] = true
	}
	for _, n := range k.Notifications {
		it, ch := planChannel(n, names)
		p.Report.Notifications = append(p.Report.Notifications, it)
		if it.Action == "create" {
			ch.Item = len(p.Report.Notifications) - 1
			p.Channels = append(p.Channels, ch)
			names[strings.ToLower(ch.Name)] = true
		}
	}
	for _, mt := range k.Maintenance {
		items, ws := planMaintenance(mt, created, loc, now)
		for i := range items {
			p.Report.Maintenance = append(p.Report.Maintenance, items[i])
			if items[i].Action == "create" {
				ws[i].Item = len(p.Report.Maintenance) - 1
				p.Windows = append(p.Windows, ws[i])
			}
		}
	}
	return p
}

func skip(it Item, reason string, notes ...Note) Item {
	it.Action, it.Reason = "skip", reason
	it.Notes = append(it.Notes, notes...)
	return it
}

// A plain path ("data.items[0].status", "$.status") reads the same in JSONata
// and in Farranest's lookup; anything else is an expression Farranest can't run.
var plainPath = regexp.MustCompile(`^(\$\.?)?[A-Za-z_][A-Za-z0-9_]*(\[\d+\])*(\.[A-Za-z_][A-Za-z0-9_]*(\[\d+\])*)*$`)

func planMonitor(m *Monitor, byID map[int64]*Monitor, ex Existing) (Item, uptime.Config, string) {
	it := Item{KumaID: m.ID, Name: m.Name, Kind: m.Type, Notes: []Note{}}
	cfg := uptime.Config{Name: m.Name}
	note := func(code, value string) { it.Notes = append(it.Notes, Note{code, value}) }
	switch m.Type {
	case "http", "keyword", "json-query":
		cfg.Type, cfg.Target = "http", m.URL
		cfg.IgnoreTLS = m.IgnoreTLS
		if codes := acceptedStatus(m.AcceptedStatus); codes != "" {
			cfg.ExpectedStatus = codes
		}
		if m.Type == "keyword" {
			cfg.Keyword, cfg.KeywordMode = m.Keyword, "present"
			if m.InvertKeyword {
				cfg.KeywordMode = "absent"
			}
		}
		if m.Type == "json-query" {
			if op := m.JSONOperator; (op != "" && op != "==") || !plainPath.MatchString(m.JSONPath) {
				return skip(it, "json_query_unsupported"), cfg, ""
			}
			cfg.JSONPath, cfg.JSONExpected = m.JSONPath, m.ExpectedValue
		}
		planRequest(m, &cfg, note)
		if m.ProxyID != 0 {
			note("proxy_ignored", "")
		}
		if strings.TrimSpace(m.TLSCert) != "" {
			note("client_cert_ignored", "")
		}
	case "port":
		cfg.Type, cfg.Target = "tcp", net.JoinHostPort(m.Hostname, strconv.Itoa(m.Port))
	case "ping":
		cfg.Type, cfg.Target = "ping", m.Hostname
	case "dns":
		cfg.Type, cfg.Target = "dns", m.Hostname
		cfg.DNSRecordType = strings.ToUpper(m.DNSType)
		cfg.DNSServer = m.DNSServer
		if m.DNSServer != "" && m.Port != 0 && m.Port != 53 {
			cfg.DNSServer = net.JoinHostPort(m.DNSServer, strconv.Itoa(m.Port))
		}
	case "docker":
		cfg.Type, cfg.Target = "docker", m.DockerContainer
		if m.DockerHost != "" {
			note("docker_host_ignored", m.DockerHost)
		}
	case "push":
		cfg.Type = "push"
		note("push_url_changed", "")
	case "group":
		return skip(it, "group_as_tag"), cfg, ""
	default:
		return skip(it, "unsupported_type"), cfg, ""
	}
	if m.UpsideDown {
		return skip(it, "upside_down"), cfg, ""
	}
	it.As, it.Target = cfg.Type, cfg.Target

	cfg.Interval = clamp(m.Interval, 10, 86400, "interval_raised", note)
	if m.RetryInterval > 0 {
		cfg.RetryInterval = clamp(m.RetryInterval, 5, 86400, "retry_interval_raised", note)
	}
	if m.Timeout > 0 {
		cfg.Timeout = clamp(int(math.Round(m.Timeout)), 1, 120, "timeout_clamped", note)
	}
	// Kuma's maxretries counts retries after the first failure; Farranest
	// counts the failures that open an incident.
	cfg.Retries = clamp(m.MaxRetries+1, 1, 20, "retries_clamped", note)

	if !m.Active {
		cfg.Paused = true
		note("paused", "")
	}
	cfg.Notify = len(m.NotificationIDs) > 0
	if !cfg.Notify {
		note("notify_off", "")
	}
	for _, t := range m.Tags {
		tag := strings.TrimSpace(t.Name)
		if v := strings.TrimSpace(t.Value); v != "" {
			tag += ":" + v
		}
		if tag != "" {
			cfg.Tags = append(cfg.Tags, tag)
		}
	}
	seen := map[int64]bool{}
	for p := m.Parent; p != 0 && !seen[p]; {
		seen[p] = true
		g := byID[p]
		if g == nil {
			break
		}
		cfg.Tags = append(cfg.Tags, g.Name)
		note("group_tag", g.Name)
		p = g.Parent
	}

	check := cfg
	check.ApplyDefaults()
	if err := check.Validate(); err != nil {
		return skip(it, "invalid", Note{"invalid", err.Error()}), cfg, ""
	}
	if cfg.Type == "push" && ex.PushTokens[m.PushToken] {
		return skip(it, "duplicate"), cfg, ""
	}
	for _, e := range ex.Monitors {
		if e.Type == cfg.Type && e.Target == check.Target && strings.EqualFold(e.Name, check.Name) && cfg.Type != "push" {
			return skip(it, "duplicate"), cfg, ""
		}
	}
	it.Action = "create"
	return it, cfg, m.PushToken
}

// secretHeader: a header whose value is a credential, imported as secret
// (stored sealed, never shown again).
var secretHeader = regexp.MustCompile(`(?i)auth|cookie|token|secret|key|pass|session|signature`)

var bodyTypes = map[string]string{"json": "application/json", "xml": "application/xml", "form": "application/x-www-form-urlencoded"}

// planRequest carries the method, headers, body and authentication of a Kuma
// HTTP monitor. Passwords, tokens and credential headers stay plain in the
// plan; the engine seals them before storing the monitor.
func planRequest(m *Monitor, cfg *uptime.Config, note func(code, value string)) {
	switch meth := strings.ToUpper(strings.TrimSpace(m.Method)); meth {
	case "", "GET":
	case "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS":
		cfg.Method = meth
	default:
		note("method_ignored", meth)
	}
	if strings.TrimSpace(m.Body) != "" {
		if len(m.Body) > 64<<10 {
			note("body_ignored", "")
		} else {
			cfg.Body = m.Body
		}
	}
	if h := strings.TrimSpace(m.Headers); h != "" && h != "{}" && h != "null" {
		var hs map[string]any
		if json.Unmarshal([]byte(h), &hs) != nil {
			note("headers_ignored", "")
		}
		names := make([]string, 0, len(hs))
		for n := range hs {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			v, ok := hs[n].(string)
			if !ok {
				v = fmt.Sprint(hs[n])
			}
			hd := uptime.HTTPHeader{Name: strings.TrimSpace(n), Value: v, Secret: secretHeader.MatchString(n)}
			// Farranest takes each name once: of a repeat in another case,
			// the last one stays.
			cfg.Headers = slices.DeleteFunc(cfg.Headers, func(p uptime.HTTPHeader) bool { return strings.EqualFold(p.Name, hd.Name) })
			cfg.Headers = append(cfg.Headers, hd)
		}
		var secret []string
		for _, hd := range cfg.Headers {
			if hd.Secret {
				secret = append(secret, hd.Name)
			}
		}
		if len(secret) > 0 {
			note("headers_secret", strings.Join(secret, ", "))
		}
	}
	if ct := bodyTypes[strings.ToLower(m.BodyEncoding)]; cfg.Body != "" && ct != "" {
		has := false
		for _, h := range cfg.Headers {
			has = has || strings.EqualFold(h.Name, "Content-Type")
		}
		if !has {
			cfg.Headers = append(cfg.Headers, uptime.HTTPHeader{Name: "Content-Type", Value: ct})
		}
	}
	switch strings.ToLower(m.AuthMethod) {
	case "", "null":
	case "basic":
		cfg.Auth, cfg.AuthUser, cfg.AuthSecret = "basic", m.BasicAuthUser, m.BasicAuthPass
		note("auth_sealed", "basic")
	case "bearer":
		cfg.Auth, cfg.AuthSecret = "bearer", m.BearerToken
		note("auth_sealed", "bearer")
	default:
		note("auth_ignored", m.AuthMethod)
	}
}

// clamp keeps v in [lo, hi]; a zero v stays zero so Farranest's default applies.
func clamp(v, lo, hi int, code string, note func(string, string)) int {
	if v == 0 {
		return 0
	}
	out := min(max(v, lo), hi)
	if out != v {
		note(code, strconv.Itoa(out))
	}
	return out
}

// acceptedStatus turns ["200-299","301"] into "200-299,301".
func acceptedStatus(raw string) string {
	var codes []string
	if json.Unmarshal([]byte(raw), &codes) != nil {
		return ""
	}
	return strings.Join(codes, ",")
}

func str(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}
