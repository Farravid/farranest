package network

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

type recorder struct {
	mu sync.Mutex
	ns []notify.Notification
}

func (r *recorder) Send(n notify.Notification) { r.mu.Lock(); r.ns = append(r.ns, n); r.mu.Unlock() }
func (r *recorder) all() []notify.Notification {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]notify.Notification(nil), r.ns...)
}

type env struct {
	svc *Service
	rec *recorder
	now time.Time
	ctx context.Context
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var key [32]byte
	key[2] = 5
	box, _ := secrets.New(secrets.Keys{Seal: key})
	set, err := settings.Load(ctx, st, box, "tcp://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	hub := events.NewHub()
	e := &env{rec: &recorder{}, now: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC), ctx: ctx}
	e.svc = &Service{DB: st.DB, Hub: hub, Notify: e.rec, Review: review.New(st.DB, hub), Audit: audit.New(st.DB, hub), Settings: set,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), PublicURL: func() string { return "https://farranest.home.arpa" }, Now: func() time.Time { return e.now }}
	if err := e.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return e
}

func dev(mac, ip string, random bool) agentproto.ScanDevice {
	d := agentproto.ScanDevice{MAC: mac, IP: ip, Vendor: "Espressif Inc.", Random: random, Via: []string{"arp"}}
	return d
}

func (e *env) scan(t *testing.T, ds ...agentproto.ScanDevice) {
	t.Helper()
	if err := e.svc.Ingest(e.ctx, agentproto.ScanResult{StartedAt: e.now.UnixMilli(), EndedAt: e.now.UnixMilli(), Devices: ds}); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(5 * time.Minute)
}

func (e *env) get(t *testing.T, mac string) Device {
	t.Helper()
	d, ok := e.svc.Device(e.ctx, mac)
	if !ok {
		t.Fatalf("%s not found", mac)
	}
	return d
}

func TestBaselineThenUnknownAlertsOnce(t *testing.T) {
	e := newEnv(t)
	a, b := dev("aa:00:00:00:00:01", "192.168.1.10", false), dev("aa:00:00:00:00:02", "192.168.1.11", false)
	e.scan(t, a, b)
	if !e.get(t, a.MAC).Known || !e.get(t, b.MAC).Known {
		t.Fatal("first scan is the baseline: everything known")
	}
	if n := len(e.rec.all()); n != 0 {
		t.Fatalf("baseline must not alert, got %d", n)
	}
	items, _ := e.svc.Review.List(e.ctx, false)
	if len(items) != 1 || items[0].Kind != "added" {
		t.Fatalf("one review summary for the baseline, got %+v", items)
	}

	c := dev("AA-00-00-00-00-03", "192.168.1.50", false) // other spelling: normalised
	e.scan(t, a, b, c)
	e.scan(t, a, b, c)
	got := e.rec.all()
	if len(got) != 1 || got[0].Kind != "unknown_device" || got[0].Priority != 0 || got[0].Webhook == nil {
		t.Fatalf("one alert for the newcomer, got %+v", got)
	}
	var body map[string]any
	json.Unmarshal(got[0].Webhook.Body, &body)
	if body["event"] != "device.unknown" || body["untrusted"] == nil || body["links"] == nil {
		t.Fatalf("webhook body: %s", got[0].Webhook.Body)
	}
	d := e.get(t, "aa:00:00:00:00:03")
	if d.Known || !d.New {
		t.Fatalf("newcomer must be unknown and new: %+v", d)
	}
	// "Is this yours?" → approve marks it known.
	items, _ = e.svc.Review.List(e.ctx, false)
	var appr int64
	for _, it := range items {
		if it.Kind == "approval" && it.Resource == "device" {
			appr = it.ID
		}
	}
	if appr == 0 {
		t.Fatal("no approval item for the unknown device")
	}
	if _, err := e.svc.Review.Decide(e.ctx, appr, "approve", "sam"); err != nil {
		t.Fatal(err)
	}
	if !e.get(t, "aa:00:00:00:00:03").Known {
		t.Fatal("approving must mark it known")
	}
}

func TestRandomMACLowPriorityAndSwitches(t *testing.T) {
	e := newEnv(t)
	e.scan(t, dev("aa:00:00:00:00:01", "192.168.1.10", false))
	e.scan(t, dev("aa:00:00:00:00:01", "192.168.1.10", false), dev("2a:11:22:33:44:55", "192.168.1.70", true))
	got := e.rec.all()
	if len(got) != 1 || got[0].Priority != 2 {
		t.Fatalf("random MAC alerts with low priority, got %+v", got)
	}
	// alertRandom off: no alert for another random MAC (it still gets its review question).
	e.svc.Settings.Update(e.ctx, func(a *settings.All) error { a.Network.AlertRandom = false; return nil })
	e.scan(t, dev("da:11:22:33:44:56", "192.168.1.71", true))
	if len(e.rec.all()) != 1 {
		t.Fatal("alertRandom=false must silence random MACs")
	}
	// alertUnknown off: nothing.
	e.svc.Settings.Update(e.ctx, func(a *settings.All) error { a.Network.AlertUnknown = false; return nil })
	e.scan(t, dev("aa:00:00:00:00:09", "192.168.1.72", false))
	if len(e.rec.all()) != 1 {
		t.Fatal("alertUnknown=false must silence every device")
	}
}

func TestMutedDeviceNeverAlertsAgainAfterForgetUndo(t *testing.T) {
	e := newEnv(t)
	e.scan(t, dev("aa:00:00:00:00:01", "192.168.1.10", false))
	e.scan(t, dev("aa:00:00:00:00:01", "192.168.1.10", false), dev("aa:00:00:00:00:07", "192.168.1.77", false))
	muted := true
	if _, err := e.svc.Patch(e.ctx, "aa:00:00:00:00:07", Patch{Muted: &muted}, "sam"); err != nil {
		t.Fatal(err)
	}
	if !e.get(t, "aa:00:00:00:00:07").Muted {
		t.Fatal("patch must mute")
	}
	n := len(e.rec.all())
	e.scan(t, dev("aa:00:00:00:00:07", "192.168.1.78", false))
	if len(e.rec.all()) != n {
		t.Fatal("a known MAC never alerts twice")
	}
}

func TestIPHistoryOnlineAndNewWindows(t *testing.T) {
	e := newEnv(t)
	a := dev("aa:00:00:00:00:01", "192.168.1.10", false)
	b := dev("aa:00:00:00:00:02", "192.168.1.11", false)
	e.scan(t, a, b)
	a.IP = "192.168.1.20"
	e.scan(t, a) // b missed once: still online (seen in the last 2 scans)
	if !e.get(t, b.MAC).Online {
		t.Fatal("missing one scan keeps it online")
	}
	e.scan(t, a)
	if e.get(t, b.MAC).Online {
		t.Fatal("missing two scans makes it offline")
	}
	d := e.get(t, a.MAC)
	if d.IP != "192.168.1.20" || len(d.IPs) != 2 {
		t.Fatalf("IP history: %+v", d.IPs)
	}
	e.now = e.now.Add(8 * 24 * time.Hour)
	if e.get(t, a.MAC).New {
		t.Fatal("after 7 days it is no longer new")
	}
	on, _ := e.svc.Devices(e.ctx, "online", "")
	if len(on) != 0 {
		t.Fatalf("no scans in 8 days: nothing online, got %d", len(on))
	}
}

func TestHostnamePrefersMDNS(t *testing.T) {
	e := newEnv(t)
	d := dev("aa:00:00:00:00:01", "192.168.1.10", false)
	d.Names.DNS, d.Names.NetBIOS, d.Names.MDNS = "x.home.arpa", "NAS", "nas.local"
	e.scan(t, d)
	if h := e.get(t, d.MAC).Hostname; h != "nas.local" {
		t.Fatalf("hostname %q", h)
	}
}

func TestValidateSettings(t *testing.T) {
	ok := settings.Network{Subnets: []string{"192.168.1.7/24", "10.0.0.0/24"}, Interval: 300}
	if err := ValidateSettings(&ok); err != nil || ok.Subnets[0] != "192.168.1.0/24" {
		t.Fatalf("valid: %v %v", err, ok.Subnets)
	}
	for _, bad := range []settings.Network{
		{Subnets: []string{"8.8.8.0/24"}, Interval: 300},                 // public
		{Subnets: []string{"10.0.0.0/8"}, Interval: 300},                 // too big
		{Subnets: []string{"10.0.0.0/20", "10.1.0.0/20"}, Interval: 300}, // > 4096 addresses
		{Subnets: []string{"nope"}, Interval: 300},
		{Interval: 10},
		{Interval: 300, DNSServer: "dns.home.arpa"},
	} {
		b := bad
		if ValidateSettings(&b) == nil {
			t.Errorf("should be invalid: %+v", bad)
		}
	}
}

// The scanner socket only takes Role "scanner", sends the config on connect
// and again when the settings change.
func TestScannerLinkRoleAndConfigPush(t *testing.T) {
	e := newEnv(t)
	_, hubKey, _ := ed25519.GenerateKey(nil)
	connect := func(role string) (*agentproto.Session, func()) {
		a, b := net.Pipe()
		done := make(chan struct{})
		go func() { e.svc.Serve(e.ctx, &agentproto.StreamTransport{RW: b}, hubKey); close(done) }()
		_, k, _ := ed25519.GenerateKey(nil)
		sess, err := agentproto.Dial(&agentproto.StreamTransport{RW: a}, k, nil, "", agentproto.Inventory{Hostname: "atlas", Role: role, AgentVersion: "0.4.0"})
		if err != nil {
			t.Fatal(err)
		}
		return sess, func() { a.Close(); <-done }
	}
	status := func(s *agentproto.Session) agentproto.Status {
		m, err := s.RecvMsg()
		if err != nil || m.Type != "status" {
			t.Fatalf("status: %v %+v", err, m)
		}
		var st agentproto.Status
		json.Unmarshal(m.Data, &st)
		return st
	}

	agent, closeAgent := connect("")
	if st := status(agent); st.State != "rejected" {
		t.Fatalf("an agent on the scanner socket: %q", st.State)
	}
	closeAgent()

	sc, closeScanner := connect("scanner")
	defer closeScanner()
	if st := status(sc); st.State != "accepted" {
		t.Fatalf("scanner: %q", st.State)
	}
	cfg := func() agentproto.ScanConfig {
		m, err := sc.RecvMsg()
		if err != nil || m.Type != "config" {
			t.Fatalf("config: %v %+v", err, m)
		}
		var c agentproto.ScanConfig
		json.Unmarshal(m.Data, &c)
		return c
	}
	if c := cfg(); c.Interval != 300 || c.Subnets == nil {
		t.Fatalf("first config: %+v", c)
	}
	if !e.svc.Status()["connected"].(bool) {
		t.Fatal("status must say connected")
	}
	e.svc.Settings.OnChange(func(settings.All) { e.svc.PushConfig() })
	go e.svc.Settings.Update(e.ctx, func(a *settings.All) error { a.Network.Interval = 120; return nil })
	if c := cfg(); c.Interval != 120 {
		t.Fatalf("pushed config: %+v", c)
	}
	go e.svc.ScanNow()
	m, err := sc.RecvMsg()
	if err != nil || m.Type != "cmd" || m.Name != "scan.now" {
		t.Fatalf("scan.now: %v %+v", err, m)
	}
	// A scan sent over the link is ingested.
	sc.SendMsg(agentproto.Msg("scan", agentproto.ScanResult{StartedAt: 1, EndedAt: 2, Devices: []agentproto.ScanDevice{dev("aa:00:00:00:00:01", "192.168.1.10", false)}}))
	for i := 0; i < 100; i++ {
		if _, ok := e.svc.Device(e.ctx, "aa:00:00:00:00:01"); ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("scan over the link was not ingested")
}

func TestScannerSubnetsSurviveRestart(t *testing.T) {
	e := newEnv(t)
	if err := e.svc.Ingest(e.ctx, agentproto.ScanResult{Subnets: []string{"192.0.2.0/24"}}); err != nil {
		t.Fatal(err)
	}
	s := &Service{DB: e.svc.DB, Review: e.svc.Review, Audit: e.svc.Audit, Settings: e.svc.Settings}
	if err := s.Start(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := s.Status()["subnets"]; !reflect.DeepEqual(got, []string{"192.0.2.0/24"}) {
		t.Fatalf("subnets %v", got)
	}
}

// With one connection, a second one asked for while the devices are being read
// never comes.
func TestDevicesNeedOneConnection(t *testing.T) {
	e := newEnv(t)
	e.scan(t, dev("aa:00:00:00:00:01", "192.0.2.10", false))
	ctx, cancel := context.WithTimeout(e.ctx, 2*time.Second)
	defer cancel()
	all, err := e.svc.Devices(ctx, "all", "")
	if err != nil || len(all) != 1 || len(all[0].IPs) != 1 {
		t.Fatalf("list: %+v %v", all, err)
	}
	d, ok := e.svc.Device(ctx, "aa:00:00:00:00:01")
	if !ok || len(d.IPs) != 1 || !d.Online {
		t.Fatalf("one: %+v %v", d, ok)
	}
	if ctx.Err() != nil {
		t.Fatal("it waited for a second connection")
	}
}
