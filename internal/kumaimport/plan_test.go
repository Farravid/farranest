package kumaimport

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/uptime"
)

var now = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

func build(k *Kuma, ex Existing) Plan { return Build(k, ex, time.UTC, now) }

func monitorItem(t *testing.T, p Plan, kumaID int64) (Item, *PlannedMonitor) {
	t.Helper()
	for i, it := range p.Report.Monitors {
		if it.KumaID == kumaID {
			for j := range p.Monitors {
				if p.Monitors[j].Item == i {
					return it, &p.Monitors[j]
				}
			}
			return it, nil
		}
	}
	t.Fatalf("monitor %d not in report", kumaID)
	return Item{}, nil
}

func hasNote(it Item, code, value string) bool {
	for _, n := range it.Notes {
		if n.Code == code && (value == "" || n.Value == value) {
			return true
		}
	}
	return false
}

func TestMonitorTypes(t *testing.T) {
	k := &Kuma{Monitors: []Monitor{
		{ID: 1, Name: "Website", Type: "http", Active: true, URL: "https://www.example.com/", Interval: 60, RetryInterval: 30, MaxRetries: 2, Timeout: 48, AcceptedStatus: `["200-299","301"]`, Method: "GET", NotificationIDs: []int64{1}},
		{ID: 2, Name: "Login", Type: "keyword", Active: true, URL: "https://app.example.com/login", Keyword: "Sign in", Interval: 120},
		{ID: 3, Name: "No error", Type: "keyword", Active: true, URL: "https://app.example.com/", Keyword: "Error", InvertKeyword: true, Interval: 60},
		{ID: 4, Name: "API", Type: "json-query", Active: true, URL: "https://api.example.com/health", JSONPath: "status", JSONOperator: "==", ExpectedValue: "ok", Interval: 60},
		{ID: 6, Name: "Router", Type: "ping", Active: true, Hostname: "192.0.2.1", Interval: 30},
		{ID: 7, Name: "SSH", Type: "port", Active: true, Hostname: "nas.home.arpa", Port: 22, Interval: 60},
		{ID: 8, Name: "DNS", Type: "dns", Active: true, Hostname: "example.com", DNSType: "AAAA", DNSServer: "192.0.2.53", Port: 53, Interval: 60},
		{ID: 9, Name: "Nextcloud", Type: "docker", Active: true, DockerContainer: "nextcloud", DockerHost: "local", Interval: 60},
		{ID: 10, Name: "Backup", Type: "push", Active: true, PushToken: "pushTokenExample0123456789abcdef", Interval: 86400},
	}}
	p := build(k, Existing{})
	want := map[int64]struct{ typ, target string }{
		1:  {"http", "https://www.example.com/"},
		2:  {"http", "https://app.example.com/login"},
		3:  {"http", "https://app.example.com/"},
		4:  {"http", "https://api.example.com/health"},
		6:  {"ping", "192.0.2.1"},
		7:  {"tcp", "nas.home.arpa:22"},
		8:  {"dns", "example.com"},
		9:  {"docker", "nextcloud"},
		10: {"push", ""},
	}
	for id, w := range want {
		it, pm := monitorItem(t, p, id)
		if it.Action != "create" || pm == nil {
			t.Fatalf("%d: %+v", id, it)
		}
		if pm.Config.Type != w.typ || pm.Config.Target != w.target || it.As != w.typ || it.Target != w.target {
			t.Fatalf("%d: got %s %q", id, pm.Config.Type, pm.Config.Target)
		}
		c := pm.Config
		c.ApplyDefaults()
		if err := c.Validate(); err != nil {
			t.Fatalf("%d does not validate: %v", id, err)
		}
	}
	_, web := monitorItem(t, p, 1)
	if c := web.Config; c.Interval != 60 || c.RetryInterval != 30 || c.Retries != 3 || c.Timeout != 48 || c.ExpectedStatus != "200-299,301" || !c.Notify {
		t.Fatalf("website: %+v", c)
	}
	_, login := monitorItem(t, p, 2)
	if login.Config.Keyword != "Sign in" || login.Config.KeywordMode != "present" || login.Config.Retries != 1 {
		t.Fatalf("keyword: %+v", login.Config)
	}
	it, noerr := monitorItem(t, p, 3)
	if noerr.Config.KeywordMode != "absent" || noerr.Config.Notify || !hasNote(it, "notify_off", "") {
		t.Fatalf("inverted keyword: %+v %+v", noerr.Config, it)
	}
	_, api := monitorItem(t, p, 4)
	if api.Config.JSONPath != "status" || api.Config.JSONExpected != "ok" {
		t.Fatalf("json: %+v", api.Config)
	}
	_, dns := monitorItem(t, p, 8)
	if dns.Config.DNSRecordType != "AAAA" || dns.Config.DNSServer != "192.0.2.53" {
		t.Fatalf("dns: %+v", dns.Config)
	}
	it, dock := monitorItem(t, p, 9)
	if !hasNote(it, "docker_host_ignored", "local") || dock.Config.Target != "nextcloud" {
		t.Fatalf("docker: %+v", it)
	}
	it, push := monitorItem(t, p, 10)
	if push.Token != "pushTokenExample0123456789abcdef" || !hasNote(it, "push_url_changed", "") {
		t.Fatalf("push: %+v %+v", push, it)
	}
}

func TestDNSServerKeepsNonStandardPort(t *testing.T) {
	p := build(&Kuma{Monitors: []Monitor{{ID: 1, Name: "d", Type: "dns", Active: true, Hostname: "example.com", DNSType: "A", DNSServer: "192.0.2.53", Port: 5353}}}, Existing{})
	if _, pm := monitorItem(t, p, 1); pm.Config.DNSServer != "192.0.2.53:5353" {
		t.Fatalf("dns server: %q", pm.Config.DNSServer)
	}
}

func TestSkippedMonitors(t *testing.T) {
	k := &Kuma{Monitors: []Monitor{
		{ID: 5, Name: "complex", Type: "json-query", Active: true, URL: "https://api.example.com/x", JSONPath: "$count(items)", JSONOperator: ">", ExpectedValue: "3"},
		{ID: 51, Name: "op", Type: "json-query", Active: true, URL: "https://api.example.com/x", JSONPath: "count", JSONOperator: "!=", ExpectedValue: "3"},
		{ID: 11, Name: "Home lab", Type: "group", Active: true},
		{ID: 14, Name: "Browser", Type: "real-browser", Active: true, URL: "https://www.example.com/"},
		{ID: 15, Name: "MQTT", Type: "mqtt", Active: true, Hostname: "mqtt.home.arpa", Port: 1883},
		{ID: 18, Name: "Upside", Type: "http", Active: true, URL: "https://www.example.com/", UpsideDown: true},
		{ID: 19, Name: "Bad URL", Type: "http", Active: true, URL: "ftp://example.com/"},
	}}
	p := build(k, Existing{})
	for id, reason := range map[int64]string{5: "json_query_unsupported", 51: "json_query_unsupported", 11: "group_as_tag", 14: "unsupported_type", 15: "unsupported_type", 18: "upside_down", 19: "invalid"} {
		it, pm := monitorItem(t, p, id)
		if it.Action != "skip" || it.Reason != reason || pm != nil {
			t.Fatalf("%d: %+v", id, it)
		}
	}
	if it, _ := monitorItem(t, p, 19); !hasNote(it, "invalid", "invalid_url") {
		t.Fatalf("invalid note: %+v", it)
	}
}

func TestLimitsAndDroppedFields(t *testing.T) {
	k := &Kuma{Monitors: []Monitor{
		{ID: 16, Name: "Fast", Type: "http", Active: true, URL: "https://fast.example.com/", Interval: 5, RetryInterval: 2, MaxRetries: 40, Timeout: 400},
		{ID: 13, Name: "POST", Type: "http", Active: true, URL: "https://api.example.com/hook", Method: "POST", Body: `{"a":1}`, Headers: `{"Authorization":"Bearer x"}`, AuthMethod: "basic", BasicAuthUser: "u", BasicAuthPass: "p", ProxyID: 2, TLSCert: "-----BEGIN"},
		{ID: 12, Name: "Media", Type: "http", Active: false, URL: "http://media.home.arpa:8096/"},
		{ID: 20, Name: "Plain", Type: "http", Active: true, URL: "https://plain.example.com/", Method: "GET", Headers: "{}", AuthMethod: "null"},
	}}
	p := build(k, Existing{})
	it, pm := monitorItem(t, p, 16)
	c := pm.Config
	if c.Interval != 10 || c.RetryInterval != 5 || c.Retries != 20 || c.Timeout != 120 {
		t.Fatalf("limits: %+v", c)
	}
	for _, n := range []string{"interval_raised", "retry_interval_raised", "retries_clamped", "timeout_clamped"} {
		if !hasNote(it, n, "") {
			t.Fatalf("missing note %s: %+v", n, it.Notes)
		}
	}
	it, _ = monitorItem(t, p, 13)
	for _, n := range []string{"proxy_ignored", "client_cert_ignored"} {
		if !hasNote(it, n, "") {
			t.Fatalf("missing note %s: %+v", n, it.Notes)
		}
	}
	for _, n := range []string{"method_ignored", "body_ignored", "headers_ignored", "auth_ignored"} {
		if hasNote(it, n, "") {
			t.Fatalf("note %s for a field that is carried over: %+v", n, it.Notes)
		}
	}
	it, pm = monitorItem(t, p, 12)
	if !pm.Config.Paused || !hasNote(it, "paused", "") {
		t.Fatalf("paused: %+v", it)
	}
	if it, _ = monitorItem(t, p, 20); len(it.Notes) != 1 || it.Notes[0].Code != "notify_off" {
		t.Fatalf("empty headers and auth are not dropped fields: %+v", it.Notes)
	}
}

func TestTagsAndGroups(t *testing.T) {
	k := &Kuma{Monitors: []Monitor{
		{ID: 11, Name: "Home lab", Type: "group", Active: true},
		{ID: 21, Name: "Media", Type: "group", Active: true, Parent: 11},
		{ID: 12, Name: "Jellyfin", Type: "http", Active: true, URL: "http://media.home.arpa:8096/", Parent: 21,
			Tags: []Tag{{Name: "prod"}, {Name: "team", Value: "web"}}},
	}}
	p := build(k, Existing{})
	it, pm := monitorItem(t, p, 12)
	if got := strings.Join(pm.Config.Tags, ","); got != "prod,team:web,Media,Home lab" {
		t.Fatalf("tags: %q", got)
	}
	if !hasNote(it, "group_tag", "Media") || !hasNote(it, "group_tag", "Home lab") {
		t.Fatalf("group notes: %+v", it.Notes)
	}
}

// A parent loop in a crafted file must not hang the import.
func TestGroupLoop(t *testing.T) {
	k := &Kuma{Monitors: []Monitor{
		{ID: 1, Name: "A", Type: "group", Active: true, Parent: 2},
		{ID: 2, Name: "B", Type: "group", Active: true, Parent: 1},
		{ID: 3, Name: "x", Type: "ping", Active: true, Hostname: "192.0.2.1", Parent: 1},
	}}
	_, pm := monitorItem(t, build(k, Existing{}), 3)
	if len(pm.Config.Tags) != 2 {
		t.Fatalf("tags: %v", pm.Config.Tags)
	}
}

func TestDuplicates(t *testing.T) {
	k := &Kuma{
		Monitors: []Monitor{
			{ID: 1, Name: "Website", Type: "http", Active: true, URL: "https://www.example.com/"},
			{ID: 2, Name: "Other name", Type: "http", Active: true, URL: "https://www.example.com/"},
			{ID: 3, Name: "Backup", Type: "push", Active: true, PushToken: "tok"},
		},
		Notifications: []Notification{{ID: 1, Name: "Telegram", Active: true, Config: map[string]any{"type": "telegram", "telegramBotToken": "123456:abcdef", "telegramChatID": "5"}}},
	}
	ex := Existing{
		Monitors:   []uptime.Config{{Name: "Website", Type: "http", Target: "https://www.example.com/"}},
		PushTokens: map[string]bool{"tok": true},
		Channels:   []string{"telegram"},
	}
	p := build(k, ex)
	for id, action := range map[int64]string{1: "skip", 2: "create", 3: "skip"} {
		if it, _ := monitorItem(t, p, id); it.Action != action {
			t.Fatalf("%d: %+v", id, it)
		}
	}
	if it := p.Report.Notifications[0]; it.Action != "skip" || it.Reason != "duplicate" {
		t.Fatalf("channel: %+v", it)
	}
}

// The importer creates ordinary monitors: a target that points at one of the
// Docker API proxies is refused when the check connects, as any monitor is.
func TestImportedMonitorStillHitsDockerGuard(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	addr := ln.Addr().String()
	k := &Kuma{Monitors: []Monitor{
		{ID: 1, Name: "proxy http", Type: "http", Active: true, URL: "http://" + addr + "/containers/json"},
		{ID: 2, Name: "proxy tcp", Type: "port", Active: true, Hostname: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port},
	}}
	p := build(k, Existing{})
	c := uptime.NewChecker(nil)
	c.Forbidden = func() []string { return []string{"tcp://" + addr} }
	for _, pm := range p.Monitors {
		cfg := pm.Config
		cfg.ApplyDefaults()
		o := c.Probe(context.Background(), cfg)
		if o.Outcome == uptime.OutcomeOK {
			t.Fatalf("%s reached the Docker proxy: %+v", cfg.Name, o)
		}
	}
}

func channelItem(t *testing.T, p Plan, kumaID int64) (Item, *PlannedChannel) {
	t.Helper()
	for i, it := range p.Report.Notifications {
		if it.KumaID == kumaID {
			for j := range p.Channels {
				if p.Channels[j].Item == i {
					return it, &p.Channels[j]
				}
			}
			return it, nil
		}
	}
	t.Fatalf("notification %d not in report", kumaID)
	return Item{}, nil
}

func TestNotificationsValidateInShoutrrr(t *testing.T) {
	p := build(&Kuma{Notifications: sampleNotifications()}, Existing{})
	for _, it := range p.Report.Notifications {
		if it.Action != "create" {
			continue
		}
		_, pc := channelItem(t, p, it.KumaID)
		if err := notify.ValidateShoutrrrURL(pc.URL); err != nil {
			t.Errorf("%s: %s does not parse: %v", it.Name, notify.ShoutrrrScheme(pc.URL), errors.Unwrap(err))
		}
		if notify.ShoutrrrScheme(pc.URL) != it.As {
			t.Errorf("%s: as %q, url scheme %q", it.Name, it.As, notify.ShoutrrrScheme(pc.URL))
		}
	}
}

func TestMaintenanceEdgeCases(t *testing.T) {
	k := &Kuma{
		Monitors: []Monitor{{ID: 1, Name: "x", Type: "ping", Active: true, Hostname: "192.0.2.1"}},
		Maintenance: []Maintenance{
			{ID: 1, Title: "every 3 days", Strategy: "recurring-interval", Active: true, IntervalDay: 3, StartDate: "2026-01-01 00:00:00", StartTime: "01:00", EndTime: "02:00", Timezone: "UTC", MonitorIDs: []int64{1}},
			{ID: 2, Title: "weekend", Strategy: "recurring-weekday", Active: true, Weekdays: []int{6, 0}, StartDate: "2026-12-01 00:00:00", EndDate: "2027-06-01 00:00:00", StartTime: "23:00", EndTime: "01:00", Timezone: "UTC", MonitorIDs: []int64{1}},
			{ID: 3, Title: "over", Strategy: "single", Active: true, StartDate: "2026-01-01 00:00:00", EndDate: "2026-01-02 00:00:00", Timezone: "UTC", MonitorIDs: []int64{1}},
			{ID: 4, Title: "unknown monitor", Strategy: "single", Active: true, StartDate: "2027-01-01 00:00:00", EndDate: "2027-01-02 00:00:00", Timezone: "UTC", MonitorIDs: []int64{99}},
		},
	}
	p := build(k, Existing{})
	r := p.Report.Maintenance
	if len(r) != 5 {
		t.Fatalf("items: %+v", r)
	}
	if r[0].Reason != "strategy_unsupported" || !hasNote(r[0], "every_days", "3") {
		t.Fatalf("every 3 days: %+v", r[0])
	}
	if r[1].Action != "create" || r[2].Action != "create" || !hasNote(r[1], "weekday_split", "2") || !hasNote(r[1], "until_ignored", "2027-06-01") {
		t.Fatalf("weekend: %+v %+v", r[1], r[2])
	}
	sat, sun := p.Windows[0].Window, p.Windows[1].Window
	if sat.StartsAt.Weekday() != time.Saturday || sun.StartsAt.Weekday() != time.Sunday || sat.EndsAt.Sub(sat.StartsAt) != 2*time.Hour || sat.Recurrence != "weekly" {
		t.Fatalf("weekend windows: %+v %+v", sat, sun)
	}
	if r[3].Reason != "maintenance_past" || r[4].Reason != "maintenance_no_monitors" {
		t.Fatalf("past/no monitors: %+v %+v", r[3], r[4])
	}
}

func TestHTTPRequestCarriedOver(t *testing.T) {
	k := &Kuma{Monitors: []Monitor{
		{ID: 13, Name: "POST", Type: "http", Active: true, URL: "https://api.example.com/hook", Method: "post", Body: `<a/>`, BodyEncoding: "xml",
			Headers: `{"X-Api-Key":"k1","Accept-Language":"en","Authorization":"Bearer x"}`, AuthMethod: "basic", BasicAuthUser: "u", BasicAuthPass: "p"},
		{ID: 21, Name: "Bearer", Type: "keyword", Keyword: "ok", Active: true, URL: "https://api.example.com/", AuthMethod: "bearer", BearerToken: "tok"},
		{ID: 22, Name: "NTLM", Type: "http", Active: true, URL: "https://intranet.example.com/", Method: "CONNECT", AuthMethod: "ntlm", Headers: "not json"},
	}}
	p := build(k, Existing{})
	it, pm := monitorItem(t, p, 13)
	c := pm.Config
	if it.Action != "create" || c.Method != "POST" || c.Body != "<a/>" || c.Auth != "basic" || c.AuthUser != "u" || c.AuthSecret != "p" {
		t.Fatalf("request: %+v %+v", it, c)
	}
	want := []string{"Accept-Language=en", "Authorization=Bearer x secret", "X-Api-Key=k1 secret", "Content-Type=application/xml"}
	var got []string
	for _, h := range c.Headers {
		s := h.Name + "=" + h.Value
		if h.Secret {
			s += " secret"
		}
		got = append(got, s)
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("headers %q", got)
	}
	if !hasNote(it, "headers_secret", "Authorization, X-Api-Key") || !hasNote(it, "auth_sealed", "basic") {
		t.Fatalf("notes %+v", it.Notes)
	}
	it, pm = monitorItem(t, p, 21)
	if pm.Config.Auth != "bearer" || pm.Config.AuthSecret != "tok" || !hasNote(it, "auth_sealed", "bearer") {
		t.Fatalf("bearer: %+v %+v", it, pm.Config)
	}
	it, pm = monitorItem(t, p, 22)
	if pm.Config.Method != "" || pm.Config.Auth != "" || len(pm.Config.Headers) != 0 ||
		!hasNote(it, "method_ignored", "CONNECT") || !hasNote(it, "auth_ignored", "ntlm") || !hasNote(it, "headers_ignored", "") {
		t.Fatalf("unsupported parts: %+v %+v", it, pm.Config)
	}
}

// Kuma keeps headers as a JSON object, so a name can repeat in another case.
// Farranest takes each name once: the monitor comes in with the last one.
func TestRepeatedHeaderKeepsTheLast(t *testing.T) {
	k := &Kuma{Monitors: []Monitor{{ID: 30, Name: "Dup", Type: "http", Active: true, URL: "https://dup.example.com/", Headers: `{"X-Key":"a","x-key":"b"}`}}}
	it, pm := monitorItem(t, build(k, Existing{}), 30)
	if it.Action != "create" || pm == nil || len(pm.Config.Headers) != 1 || pm.Config.Headers[0].Value != "b" || !hasNote(it, "headers_secret", "x-key") {
		t.Fatalf("%+v %+v", it, pm)
	}
}
