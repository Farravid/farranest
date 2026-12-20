package proxmox

import (
	"context"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
	"golang.org/x/net/http/httpproxy"
)

const (
	testToken  = "farranest@pve!monitor"
	testSecret = "8d1c5c2e-3f1b-4b8e-9a0e-2f6a1d7c4b90"
)

// fakePVE serves the documented answers of the Proxmox VE API over TLS and
// counts the requests per path.
type fakePVE struct {
	*httptest.Server
	mu        sync.Mutex
	hits      map[string]int
	resources string // file under testdata
	body      string // when set, served instead of the resources file
	perms     string
	down      bool
}

func newFakePVE(t *testing.T) *fakePVE {
	t.Helper()
	f := &fakePVE{hits: map[string]int{}, resources: "cluster_resources.json", perms: "permissions_auditor.json"}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.hits[r.URL.Path]++
		file := map[string]string{"/api2/json/cluster/resources": f.resources, "/api2/json/access/permissions": f.perms, "/api2/json/version": "version.json"}[r.URL.Path]
		down, body := f.down, f.body
		f.mu.Unlock()
		if down {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.Header.Get("Authorization") != "PVEAPIToken="+testToken+"="+testSecret {
			// Proxmox puts the reason in the status line.
			w.WriteHeader(401)
			return
		}
		if file == "" {
			http.NotFound(w, r)
			return
		}
		if body != "" && strings.HasSuffix(r.URL.Path, "/cluster/resources") {
			w.Write([]byte(body))
			return
		}
		b, err := os.ReadFile("testdata/" + file)
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json;charset=UTF-8")
		w.Write(b)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakePVE) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits["/api2/json"+path]
}

func (f *fakePVE) set(fn func(*fakePVE)) { f.mu.Lock(); fn(f); f.mu.Unlock() }

func (f *fakePVE) fingerprint() string { return Fingerprint(f.Certificate()) }

type nopNotifier struct{}

func (nopNotifier) Send(notify.Notification) {}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

type env struct {
	svc *Service
	eng *uptime.Engine
	out *outbound.Registry
	clk *clock
}

// newEnv wires a Service to the fake server through settings, the outbound
// registry and an engine whose own loops never count (checks are by hand).
func newEnv(t *testing.T, pve *fakePVE, edit func(*settings.Proxmox)) env {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var key [32]byte
	key[3] = 9
	box, _ := secrets.New(key)
	set, err := settings.Load(ctx, st, box, "")
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := set.Seal(testSecret)
	conf := settings.Proxmox{Enabled: true, URL: pve.URL, TokenID: testToken, Secret: sealed, Fingerprint: pve.fingerprint()}
	if edit != nil {
		edit(&conf)
	}
	set.Update(ctx, func(a *settings.All) error { a.Proxmox = conf; return nil })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := &uptime.Engine{DB: st.DB, Hub: events.NewHub(), Notifier: nopNotifier{}, Log: log, PublicURL: func() string { return "" },
		Probe: func(context.Context, uptime.Config) uptime.Observation {
			return uptime.Observation{At: time.Now(), Outcome: uptime.OutcomeInconclusive}
		}}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	out := outbound.NewWithProxy(&httpproxy.Config{})
	c := &clock{t: time.Now()}
	svc := &Service{DB: st.DB, Settings: set, Out: out, Engine: eng, Log: log, Now: c.now}
	out.AddSource(svc.Destinations)
	return env{svc, eng, out, c}
}

func (e env) monitors() map[string]uptime.View {
	out := map[string]uptime.View{}
	for _, v := range e.eng.Views() {
		if v.Type == "pve" {
			out[v.Target] = v
		}
	}
	return out
}

func TestInventoryFromOneRequest(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		e.svc.Poll(ctx)
		e.clk.add(30 * time.Second)
	}
	inv := e.svc.Inventory()
	if inv.State != "ok" || inv.Error != "" {
		t.Fatalf("state %s: %s", inv.State, inv.Error)
	}
	if len(inv.Nodes) != 2 || len(inv.Guests) != 3 || len(inv.Storage) != 2 {
		t.Fatalf("nodes %d, guests %d (the template is left out), storage %d", len(inv.Nodes), len(inv.Guests), len(inv.Storage))
	}
	web := inv.Guests[0]
	if web.Ref != "qemu/100" || web.Name != "web" || web.Node != "pve1" || web.Cores != 4 || *web.CPUPct != 25 || web.MaxMem != 4<<30 || web.Uptime != 3600 {
		t.Fatalf("web: %+v", web)
	}
	if strings.Join(web.Tags, ",") != "prod,web" {
		t.Fatalf("tags %v", web.Tags)
	}
	if g := inv.Guests[1]; g.Status != "stopped" || g.CPUPct != nil {
		t.Fatalf("a stopped guest has no CPU reading: %+v", g)
	}
	if s := inv.Storage[0]; s.Name != "backup" || s.Type != "pbs" || !s.Shared {
		t.Fatalf("storage %+v", s)
	}
	if inv.Version != "9.1.2" {
		t.Fatalf("version %q", inv.Version)
	}
	// No N+1: one request per read for everything; privileges once per 10 min.
	if n := pve.count("/cluster/resources"); n != 3 {
		t.Fatalf("/cluster/resources asked %d times in 3 reads", n)
	}
	if n := pve.count("/access/permissions"); n != 1 {
		t.Fatalf("/access/permissions asked %d times", n)
	}
	if len(pve.hits) != 3 {
		t.Fatalf("paths asked: %v", pve.hits)
	}
	e.clk.add(permsEvery)
	e.svc.Poll(ctx)
	if n := pve.count("/access/permissions"); n != 2 {
		t.Fatalf("privileges not read again after 10 min: %d", n)
	}
	// It shows in Outbound connections with its last contact; at home it is not optional.
	var found bool
	for _, d := range e.out.List() {
		if d.ID == DestinationID {
			found = true
			if d.LastContact == nil || d.Optional || !d.Enabled {
				t.Fatalf("destination %+v", d)
			}
		}
	}
	if !found {
		t.Fatal("Proxmox missing from Outbound connections")
	}
}

func TestRefusesTokenThatCanChangeThings(t *testing.T) {
	pve := newFakePVE(t)
	pve.perms = "permissions_admin.json"
	e := newEnv(t, pve, nil)
	e.svc.Poll(context.Background())
	inv := e.svc.Inventory()
	if inv.State != "refused" || !strings.Contains(inv.Error, "PVEAuditor") {
		t.Fatalf("state %s: %s", inv.State, inv.Error)
	}
	if strings.Join(inv.Excess, ",") != "Datastore.Allocate,VM.Config.Disk,VM.PowerMgmt" {
		t.Fatalf("excess %v", inv.Excess)
	}
	if pve.count("/cluster/resources") != 0 {
		t.Fatal("read the cluster with a token it refuses")
	}
	api := e.monitors()[refAPI]
	if o := e.svc.Observe(api.Config); o.Outcome != uptime.OutcomeFail || o.Kind != "proxmox_token" {
		t.Fatalf("API monitor: %+v", o)
	}
	if r := e.svc.Test(context.Background(), e.svc.Settings.Get().Proxmox, testSecret); r.OK || len(r.Excess) != 3 {
		t.Fatalf("test: %+v", r)
	}
}

func TestCertificateChecks(t *testing.T) {
	pve := newFakePVE(t)
	ctx := context.Background()
	cases := []struct {
		name string
		edit func(*settings.Proxmox)
		want string // "" = it reads
	}{
		{"pinned fingerprint", nil, ""},
		{"fingerprint without colons, lower case", func(c *settings.Proxmox) {
			c.Fingerprint = strings.ToLower(strings.ReplaceAll(c.Fingerprint, ":", ""))
		}, ""},
		{"own CA", func(c *settings.Proxmox) {
			c.Fingerprint = ""
			c.CA = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pve.Certificate().Raw}))
		}, ""},
		{"wrong fingerprint", func(c *settings.Proxmox) { c.Fingerprint = strings.Repeat("AB:", 31) + "AB" }, "does not match the saved fingerprint (it has " + pve.fingerprint()},
		{"self-signed, nothing pinned", func(c *settings.Proxmox) { c.Fingerprint = "" }, "not trusted: paste its fingerprint or its CA (the server has " + pve.fingerprint()},
		{"wrong secret", func(c *settings.Proxmox) { c.TokenID = "other@pve!x" }, "refused the token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, pve, tc.edit)
			e.svc.Poll(ctx)
			inv := e.svc.Inventory()
			if tc.want == "" {
				if inv.State != "ok" {
					t.Fatalf("%s: %s", inv.State, inv.Error)
				}
				return
			}
			if inv.State != "error" || !strings.Contains(inv.Error, tc.want) {
				t.Fatalf("%s: %q, want %q", inv.State, inv.Error, tc.want)
			}
		})
	}
}

func TestNewClientRefusesPlainHTTP(t *testing.T) {
	out := outbound.NewWithProxy(&httpproxy.Config{})
	if _, err := NewClient(settings.Proxmox{URL: "http://pve.home.arpa:8006", TokenID: testToken}, testSecret, out); err == nil {
		t.Fatal("the token must not travel over http")
	}
	if _, err := tlsConfig("12:34", ""); err == nil {
		t.Fatal("a short fingerprint is not a SHA-256")
	}
	if tc, _ := tlsConfig("", ""); tc.InsecureSkipVerify || tc.VerifyConnection != nil {
		t.Fatal("without a fingerprint, Go's own certificate check stays on")
	}
}

func TestAirgapCutsOnlyAProxmoxOutsideHome(t *testing.T) {
	if Optional("https://pve.home.arpa:8006") || Optional("https://pve.lan:8006") {
		t.Fatal("a Proxmox at home is not optional")
	}
	if !Optional("https://pve.example.com:8006") {
		t.Fatal("a Proxmox on the internet is optional")
	}
	out := outbound.NewWithProxy(&httpproxy.Config{})
	out.SetAirgap(true)
	c, err := NewClient(settings.Proxmox{URL: "https://pve.example.com:8006", TokenID: testToken}, testSecret, out)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Resources(context.Background())
	if !errors.Is(err, outbound.ErrAirgap) || !strings.Contains(Explain(err), "Airgap") {
		t.Fatalf("err %v", err)
	}
}

func TestMonitorsFollowTheCluster(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	ctx := context.Background()
	e.svc.Poll(ctx)
	mons := e.monitors()
	if len(mons) != 6 {
		t.Fatalf("monitors: %v", mons)
	}
	api, node1, web, games, dns := mons[refAPI], mons["node/pve1"], mons["qemu/100"], mons["qemu/101"], mons["lxc/200"]
	if node1.Name != "Proxmox node pve1" || web.Name != "web (VM 100)" || dns.Name != "dns (CT 200)" {
		t.Fatalf("names %q %q %q", node1.Name, web.Name, dns.Name)
	}
	if len(node1.ParentIDs) != 1 || node1.ParentIDs[0] != api.ID || len(web.ParentIDs) != 1 || web.ParentIDs[0] != node1.ID || dns.ParentIDs[0] != mons["node/pve2"].ID {
		t.Fatal("a guest hangs from its node and a node from the API, so a dead host is one notice")
	}
	if !web.System || !web.Notify {
		t.Fatal("system monitors that notify")
	}
	obs := func(v uptime.View) uptime.Observation { return e.svc.Observe(v.Config) }
	if o := obs(web); o.Outcome != uptime.OutcomeOK {
		t.Fatalf("running: %+v", o)
	}
	// Stopped the first time Farranest saw it: stopped on purpose.
	if o := obs(games); o.Outcome != uptime.OutcomeHostOff {
		t.Fatalf("stopped at first sight: %+v", o)
	}
	if _, err := e.svc.SetPower(ctx, "qemu/101", "always"); err != nil {
		t.Fatal(err)
	}
	if o := obs(games); o.Outcome != uptime.OutcomeFail || o.Kind != "guest_stopped" {
		t.Fatalf("must always run and stopped: %+v", o)
	}
	if _, err := e.svc.SetPower(ctx, "node/pve1", "intermittent"); err == nil {
		t.Fatal("a node has no power setting")
	}

	// web stops, pve2 goes offline, lxc/200's state is then unknown.
	changed := changedResources(t)
	pve.set(func(f *fakePVE) { f.body = changed })
	e.clk.add(30 * time.Second)
	e.svc.Poll(ctx)
	if o := obs(web); o.Outcome != uptime.OutcomeFail {
		t.Fatalf("a guest that always runs, now stopped: %+v", o)
	}
	if o := obs(mons["node/pve2"]); o.Outcome != uptime.OutcomeFail || o.Kind != "node_offline" {
		t.Fatalf("offline node: %+v", o)
	}
	if o := obs(dns); o.Outcome != uptime.OutcomeInconclusive {
		t.Fatalf("a guest on an offline node is the node's problem: %+v", o)
	}
	// A stop-mode backup holds the VM: not an outage.
	if o := obs(mons["qemu/101"]); o.Outcome != uptime.OutcomeInconclusive || !strings.Contains(o.Message, "backup") {
		t.Fatalf("locked: %+v", o)
	}

	// A guest that left the cluster retires; one a person deleted is not created again.
	pve.set(func(f *fakePVE) { f.body = "" })
	if err := e.eng.Delete(ctx, dns.ID); err != nil {
		t.Fatal(err)
	}
	e.clk.add(30 * time.Second)
	e.svc.Poll(ctx)
	e.svc.Poll(ctx)
	if _, ok := e.monitors()["lxc/200"]; ok {
		t.Fatal("a deleted monitor came back")
	}
	gone := uptime.Config{Type: "pve", Target: "qemu/555"}
	if o := e.svc.Observe(gone); o.Outcome != uptime.OutcomeGone {
		t.Fatalf("gone: %+v", o)
	}

	// The API stops answering: its monitor fails, the rest can't tell.
	pve.set(func(f *fakePVE) { f.down = true })
	e.clk.add(30 * time.Second)
	e.svc.Poll(ctx)
	if o := obs(api); o.Outcome != uptime.OutcomeFail {
		t.Fatalf("API down: %+v", o)
	}
	if o := obs(web); o.Outcome != uptime.OutcomeInconclusive {
		t.Fatalf("no fresh reading: %+v", o)
	}
	if inv := e.svc.Inventory(); len(inv.Guests) == 0 {
		t.Fatal("the last lists stay while the API does not answer")
	}

	// Turned off: the monitors are archived, and come back when it is on again.
	e.svc.Settings.Update(ctx, func(a *settings.All) error { a.Proxmox.Enabled = false; return nil })
	e.svc.Poll(ctx)
	for _, v := range e.monitors() {
		if v.ArchivedAt == nil {
			t.Fatalf("%s still active with the connection off", v.Name)
		}
	}
	e.svc.Settings.Update(ctx, func(a *settings.All) error { a.Proxmox.Enabled = true; return nil })
	pve.set(func(f *fakePVE) { f.down = false })
	e.svc.Poll(ctx)
	for _, v := range e.monitors() {
		if v.ArchivedAt != nil {
			t.Fatalf("%s still archived", v.Name)
		}
	}
}

// changedResources is the second answer: web stopped, games locked by a
// backup, pve2 offline (Proxmox then reports its guests as unknown).
func changedResources(t *testing.T) string {
	t.Helper()
	b, _ := os.ReadFile("testdata/cluster_resources.json")
	s := string(b)
	s = strings.Replace(s, `"name":"web","status":"running"`, `"name":"web","status":"stopped"`, 1)
	s = strings.Replace(s, `"name":"games","status":"stopped"`, `"name":"games","status":"stopped","lock":"backup"`, 1)
	s = strings.Replace(s, `"node":"pve2","status":"online"`, `"node":"pve2","status":"offline"`, 1)
	s = strings.Replace(s, `"name":"dns","status":"running"`, `"name":"dns","status":"unknown"`, 1)
	return s
}

func TestGuestWithAgentIsLinkedNotDuplicated(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	ctx := context.Background()
	mach, err := e.eng.Create(ctx, uptime.Config{Name: "web", Type: "machine", Target: "7", MachineID: 7, Interval: 30, Retries: 3, RetryInterval: 20, Notify: true, System: true})
	if err != nil {
		t.Fatal(err)
	}
	e.svc.Machines = func() []MachineRef {
		return []MachineRef{{ID: 7, Name: "web", Hostname: "web.home.arpa", MonitorID: mach.ID}, {ID: 8, Name: "nas", Hostname: "nas", MonitorID: 0}}
	}
	e.svc.Poll(ctx)
	web := e.monitors()["qemu/100"]
	v, _ := e.eng.View(mach.ID)
	if len(v.ParentIDs) != 1 || v.ParentIDs[0] != web.ID {
		t.Fatalf("the machine's monitor hangs from its VM: %v", v.ParentIDs)
	}
	inv := e.svc.View(ctx)
	if g := inv.Guests[0]; g.MachineID != 7 || g.MachineName != "web" {
		t.Fatalf("link %+v", g)
	}
	if g := inv.Guests[2]; g.MachineID != 0 {
		t.Fatalf("dns has no agent: %+v", g)
	}

	// The VM is stopped on purpose: the machine inside is off, not down.
	e.svc.SetPower(ctx, "qemu/100", "intermittent")
	e.eng.Apply(web.ID, uptime.Observation{Outcome: uptime.OutcomeHostOff, Message: "Stopped: normal for this guest"})
	e.eng.Apply(mach.ID, uptime.Observation{Outcome: uptime.OutcomeFail, Kind: "machine_offline", Message: "No news from the agent"})
	if v, _ := e.eng.View(mach.ID); v.Status != uptime.StatusOff {
		t.Fatalf("machine inside a VM stopped on purpose: %s", v.Status)
	}

	// The name no longer matches: the link goes away.
	e.svc.Machines = func() []MachineRef { return []MachineRef{{ID: 7, Name: "renamed", MonitorID: mach.ID}} }
	e.svc.Poll(ctx)
	if v, _ := e.eng.View(mach.ID); len(v.ParentIDs) != 0 {
		t.Fatalf("stale link kept: %v", v.ParentIDs)
	}
}

func TestExcessIgnoresAuditPrivileges(t *testing.T) {
	got := Excess(map[string]map[string]Flag{"/": {"Sys.Audit": true, "VM.Audit": true, "VM.GuestAgent.Audit": true}, "/vms": {"VM.Console": true}})
	if strings.Join(got, ",") != "VM.Console" {
		t.Fatalf("excess %v", got)
	}
}

func TestTokenID(t *testing.T) {
	for _, ok := range []string{"farranest@pve!monitor", "root@pam!ro-1"} {
		if !ValidTokenID(ok) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{"farranest@pve", "monitor", "a b@pve!x", "farranest@pve!"} {
		if ValidTokenID(bad) {
			t.Errorf("%s accepted", bad)
		}
	}
}
