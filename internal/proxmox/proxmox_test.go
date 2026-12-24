package proxmox

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/audit"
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
	noAccess  string // a path the token has no privileges on, asked by itself
	permFails string // a path whose privileges Proxmox fails to answer
	down      bool
	// configs: guests' network cards by "node/qemu/100", as the data of
	// their configuration; a guest without one gets a 403.
	configs map[string]string
	// configStatus: when set, what it answers for every configuration.
	configStatus int
	started      []string // the paths it was asked to start
}

func newFakePVE(t *testing.T) *fakePVE {
	t.Helper()
	f := &fakePVE{hits: map[string]int{}, resources: "cluster_resources.json", perms: "permissions_auditor.json"}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.hits[r.URL.Path]++
		file := map[string]string{"/api2/json/cluster/resources": f.resources, "/api2/json/access/permissions": f.perms, "/api2/json/version": "version.json"}[r.URL.Path]
		down, body, noAccess, permFails := f.down, f.body, f.noAccess, f.permFails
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
		if guest, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/api2/json/nodes/"), "/config"); ok {
			f.mu.Lock()
			conf, status := f.configs[guest], f.configStatus
			f.mu.Unlock()
			if status != 0 {
				w.WriteHeader(status)
				return
			}
			if conf != "" && r.URL.Query().Get("current") != "1" {
				conf = `{"net0":"virtio=BC:24:11:00:00:98"}` // a change that waits for a restart
			}
			if conf == "" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			fmt.Fprintf(w, `{"data":%s}`, conf)
			return
		}
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/status/start") {
			f.set(func(f *fakePVE) { f.started = append(f.started, r.URL.Path) })
			w.Write([]byte(`{"data":"UPID:pve1:0:0:0:qmstart:100:x:"}`))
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
		if path := r.URL.Query().Get("path"); path != "" {
			if path == permFails {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			privs := `{"VM.Audit":1}`
			if path == noAccess {
				privs = `{}`
			}
			fmt.Fprintf(w, `{"data":{%q:%s}}`, path, privs)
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
	rec *recorder
}

func testBox() *secrets.Box {
	var key [32]byte
	key[3] = 9
	box, _ := secrets.New(secrets.Keys{Seal: key})
	return box
}

// sealTest seals with the key the test settings use.
func sealTest(t *testing.T, plain string) string {
	t.Helper()
	v, err := testBox().Seal(settings.FieldProxmoxSecret, plain)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// recorder keeps the notices people would get.
type recorder struct {
	mu sync.Mutex
	ns []notify.Notification
}

func (r *recorder) Send(n notify.Notification) { r.mu.Lock(); r.ns = append(r.ns, n); r.mu.Unlock() }

func (r *recorder) titles() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, n := range r.ns {
		out = append(out, n.Title)
	}
	return out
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
	set, err := settings.Load(ctx, st, testBox(), "")
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := set.Seal(settings.FieldProxmoxSecret, testSecret)
	conf := settings.Proxmox{Enabled: true, URL: pve.URL, TokenID: testToken, Secret: sealed, Fingerprint: pve.fingerprint()}
	if edit != nil {
		edit(&conf)
	}
	set.Update(ctx, func(a *settings.All) error { a.Proxmox = conf; return nil })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rec := &recorder{}
	eng := &uptime.Engine{DB: st.DB, Hub: events.NewHub(), Notifier: rec, Log: log, PublicURL: func() string { return "" },
		Probe: func(context.Context, uptime.Config) uptime.Observation {
			return uptime.Observation{At: time.Now(), Outcome: uptime.OutcomeInconclusive}
		}}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	out := outbound.NewWithProxy(&httpproxy.Config{})
	c := &clock{t: time.Now()}
	svc := &Service{DB: st.DB, Settings: set, Out: out, Engine: eng, Audit: audit.New(st.DB, events.NewHub()), Log: log, Now: c.now}
	out.AddSource(svc.Destinations)
	return env{svc, eng, out, c, rec}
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
	if strings.Join(inv.Excess, ",") != "Datastore.Allocate,VM.Config.Disk" {
		t.Fatalf("excess %v", inv.Excess)
	}
	if pve.count("/cluster/resources") != 0 {
		t.Fatal("read the cluster with a token it refuses")
	}
	api := e.monitors()[refAPI]
	if o := e.svc.Observe(api.Config); o.Outcome != uptime.OutcomeFail || o.Kind != "proxmox_token" {
		t.Fatalf("API monitor: %+v", o)
	}
	if r := e.svc.Test(context.Background(), e.svc.Settings.Get().Proxmox, testSecret); r.OK || len(r.Excess) != 2 || !strings.Contains(r.Error, "PVEAuditor") {
		t.Fatalf("test: %+v", r)
	}
	if pve.count("/cluster/resources") != 0 {
		t.Fatal("«Test» read the cluster with a token that can change things")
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
		{"wrong secret", func(c *settings.Proxmox) { c.Secret = sealTest(t, "00000000-0000-4000-8000-000000000000") }, "refused the token"},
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

	// A monitor a person deleted is not created again.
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
	// Not in the read: unknown until it has been missing long enough to forget.
	gone := uptime.Config{Type: "pve", Target: "qemu/555"}
	if o := e.svc.Observe(gone); o.Outcome != uptime.OutcomeInconclusive {
		t.Fatalf("missing: %+v", o)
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
	node, api := e.monitors()["node/pve1"], e.monitors()[refAPI]
	if !slices.Equal(v.ParentIDs, []int64{web.ID, node.ID, api.ID}) {
		t.Fatalf("the machine's monitor hangs from its VM, the VM's node and the API: %v", v.ParentIDs)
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

// resourcesWith is the documented answer with some edits.
func resourcesWith(t *testing.T, edits ...[2]string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/cluster_resources.json")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, e := range edits {
		if !strings.Contains(s, e[0]) {
			t.Fatalf("fixture has no %q", e[0])
		}
		s = strings.Replace(s, e[0], e[1], 1)
	}
	return s
}

// A dead host with a VM that runs an agent: the API stops answering, the
// node and the VM can't be told, the agent goes quiet. One notice, about
// the API, not a second one about the machine.
func TestDeadHostWithAgentInsideIsOneNotice(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	ctx := context.Background()
	mach, err := e.eng.Create(ctx, uptime.Config{Name: "web", Type: "machine", Target: "7", MachineID: 7, Interval: 30, Retries: 3, RetryInterval: 20, Notify: true, System: true})
	if err != nil {
		t.Fatal(err)
	}
	e.svc.Machines = func() []MachineRef { return []MachineRef{{ID: 7, Name: "web", MonitorID: mach.ID}} }
	e.svc.Poll(ctx)
	mons := e.monitors()
	round := func(machine uptime.Outcome) {
		for _, ref := range []string{refAPI, "node/pve1", "qemu/100"} {
			v := mons[ref]
			e.eng.Apply(v.ID, e.svc.Observe(v.Config))
		}
		e.eng.Apply(mach.ID, uptime.Observation{Outcome: machine, Kind: "machine_offline", Message: "No news from the agent"})
	}
	round(uptime.OutcomeOK)
	pve.set(func(f *fakePVE) { f.down = true })
	e.clk.add(30 * time.Second)
	e.svc.Poll(ctx)
	for i := 0; i < 6; i++ {
		round(uptime.OutcomeFail)
	}
	got := e.rec.titles()
	if len(got) != 1 || !strings.Contains(got[0], "Proxmox VE API") {
		t.Fatalf("notices %q, want one about the API", got)
	}
	if v, _ := e.eng.View(mach.ID); v.Status != uptime.StatusDown || v.SuppressedBy == nil {
		t.Fatalf("the machine is down, explained by the API: %s %v", v.Status, v.SuppressedBy)
	}
}

// poller serves a body and reads it, the clock moved on by step.
func (e env) poller(t *testing.T, pve *fakePVE, step time.Duration) func(body string) map[string]uptime.View {
	return func(body string) map[string]uptime.View {
		t.Helper()
		pve.set(func(f *fakePVE) { f.body = body })
		e.clk.add(step)
		e.svc.Poll(context.Background())
		return e.monitors()
	}
}

func (e env) row(ref string) (o object, ok bool) {
	objs, err := e.svc.objects(context.Background())
	if err != nil {
		panic(err)
	}
	o, ok = objs[ref]
	return o, ok
}

// power is the guest's own, not one its machine lends it.
func (e env) power(ref string) string { o, _ := e.row(ref); return o.power }

// Proxmox reuses VMIDs: a new registration under a VMID starts clean at
// once; so does one with another name after the API's URL changed, or after
// the old guest was forgotten.
func TestReusedVMIDStartsClean(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	ctx := context.Background()
	poll := e.poller(t, pve, 5*time.Minute)
	first := poll(resourcesWith(t, [2]string{`"vmid":100,`, `"vmid":100,"rtime":1700000000000,`}))
	if _, err := e.svc.SetPower(ctx, "qemu/100", "intermittent"); err != nil {
		t.Fatal(err)
	}
	// Same VMID, another registration: a new guest.
	again := poll(resourcesWith(t, [2]string{`"vmid":100,"name":"web"`, `"vmid":100,"rtime":1800000000000,"name":"mail"`}))
	if again["qemu/100"].ID == first["qemu/100"].ID || again["qemu/100"].Name != "mail (VM 100)" {
		t.Fatalf("the new guest kept the old monitor: %+v", again["qemu/100"])
	}
	if p := e.power("qemu/100"); p != "always" {
		t.Fatalf("the new guest inherited power %q", p)
	}
	if _, ok := e.eng.View(first["qemu/100"].ID); ok {
		t.Fatal("the old guest's monitor is still there")
	}

	// games (stopped, so intermittent) is gone long enough to be forgotten;
	// a running VM with another name takes its VMID (no rtime: older Proxmox).
	withoutGames := resourcesWith(t, [2]string{`"vmid":101,`, `"vmid":999,`}, [2]string{`"id":"qemu/101"`, `"id":"qemu/999"`})
	for i := 0; i < forgetReads; i++ {
		poll(withoutGames)
	}
	if o, _ := e.row("qemu/101"); !o.forgotten(e.clk.now().UnixMilli()) {
		t.Fatalf("games not forgotten: %+v", o)
	}
	reborn := poll(resourcesWith(t, [2]string{`"vmid":101,"name":"games","status":"stopped"`, `"vmid":101,"name":"games2","status":"running"`}))
	if p := e.power("qemu/101"); p != "always" || reborn["qemu/101"].ID == first["qemu/101"].ID {
		t.Fatalf("a new guest with a reused VMID: power %q, monitor %d (old %d)", p, reborn["qemu/101"].ID, first["qemu/101"].ID)
	}

	// The API's URL changed (maybe another cluster, maybe another node of
	// the same one): a guest under a known VMID with another name is
	// another guest; a node with the same name is kept.
	e.svc.DB.Exec(`UPDATE proxmox_objects SET name='https://old.home.arpa:8006' WHERE ref='api'`)
	other := poll(resourcesWith(t, [2]string{`"vmid":200,"name":"dns"`, `"vmid":200,"name":"proxy"`}))
	if other["lxc/200"].ID == reborn["lxc/200"].ID || other["node/pve1"].ID != first["node/pve1"].ID || other[refAPI].ID != first[refAPI].ID {
		t.Fatalf("after the URL changed: lxc/200 %d (was %d), node %d (was %d)", other["lxc/200"].ID, reborn["lxc/200"].ID, other["node/pve1"].ID, first["node/pve1"].ID)
	}
}

// A read with no nodes or no guests, where there were some, forgets
// nothing: monitors, history and incidents stay, however long it lasts.
func TestEmptyReadForgetsNothing(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	poll := e.poller(t, pve, 5*time.Minute)
	before := poll("")
	for _, body := range []string{`{"data":[]}`, resourcesWith(t, [2]string{`"type":"node","node":"pve1"`, `"type":"pool","node":"pve1"`}, [2]string{`"type":"node","node":"pve2"`, `"type":"pool","node":"pve2"`})} {
		for i := 0; i < 2*forgetReads; i++ {
			poll(body)
		}
		after := poll("")
		for ref, v := range before {
			if after[ref].ID != v.ID {
				t.Fatalf("%s: monitor %d became %d after %q", ref, v.ID, after[ref].ID, body[:min(len(body), 40)])
			}
		}
	}
	if n := e.rec.titles(); len(n) != 0 {
		t.Fatalf("notices %q", n)
	}
}

// One read that misses a guest changes nothing; it is forgotten only after
// forgetReads reads and forgetAfter. A guest that comes back after that
// keeps its settings: stopped now and then stays so, a monitor a person
// deleted stays deleted.
func TestMissingGuestIsForgottenSlowly(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	ctx := context.Background()
	fast := e.poller(t, pve, 30*time.Second)
	first := fast("")
	if err := e.eng.Delete(ctx, first["lxc/200"].ID); err != nil {
		t.Fatal(err)
	}
	fast("")
	without := resourcesWith(t, [2]string{`{"id":"qemu/100"`, `{"id":"pool/x"`}, [2]string{`"id":"qemu/101"`, `"id":"pool/y"`}, [2]string{`"id":"lxc/200"`, `"id":"pool/z"`})
	without = strings.NewReplacer(`"type":"qemu"`, `"type":"pool"`, `"type":"lxc"`, `"type":"pool"`).Replace(without)
	// Missing from some reads, but with one guest still seen.
	without = strings.Replace(without, `{"id":"pool/x"`, `{"id":"qemu/300","type":"qemu","node":"pve1","vmid":300,"name":"new","status":"running","maxcpu":1},{"id":"pool/x"`, 1)
	fast(without)
	if back := fast(""); back["qemu/100"].ID != first["qemu/100"].ID {
		t.Fatal("one read without it replaced web's monitor")
	}
	// Many reads, but quick ones: not yet.
	for i := 0; i < 2*forgetReads; i++ {
		fast(without)
	}
	if m := e.monitors(); m["qemu/100"].ID != first["qemu/100"].ID {
		t.Fatal("forgotten before forgetAfter")
	}
	slow := e.poller(t, pve, forgetAfter)
	gone := slow(without)
	if _, ok := gone["qemu/100"]; ok {
		t.Fatal("still watched after forgetReads reads and forgetAfter")
	}
	if _, ok := gone["qemu/101"]; ok {
		t.Fatal("games still watched")
	}
	// games comes back running: a new row would take it as one that always runs.
	back := fast(resourcesWith(t, [2]string{`"name":"games","status":"stopped"`, `"name":"games","status":"running"`}))
	if v, ok := back["qemu/101"]; !ok || v.ID == first["qemu/101"].ID {
		t.Fatalf("games came back without a monitor: %+v", v)
	}
	if p := e.power("qemu/101"); p != "intermittent" {
		t.Fatalf("games came back as %q, it was stopped now and then", p)
	}
	if _, ok := back["lxc/200"]; ok {
		t.Fatal("a monitor a person deleted came back with its guest")
	}
}

// A token without Sys.Audit, and a read without nodes: the connection says
// so, what it sees is checked, and nothing is forgotten.
func TestTokenThatSeesPartOfTheCluster(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	ctx := context.Background()
	poll := e.poller(t, pve, 5*time.Minute)
	before := poll("")
	pve.set(func(f *fakePVE) { f.perms = "permissions_vms_only.json" })
	e.svc.Settings.Update(ctx, func(a *settings.All) error { a.Proxmox.Secret = sealTest(t, testSecret); return nil })
	guestsOnly := strings.NewReplacer(`"type":"node"`, `"type":"pool"`).Replace(resourcesWith(t))
	var after map[string]uptime.View
	for i := 0; i < 2*forgetReads; i++ {
		after = poll(guestsOnly)
	}
	inv := e.svc.Inventory()
	if inv.State != "insufficient" || fmt.Sprint(inv.Missing) != "[Sys.Audit]" || !strings.Contains(inv.Error, "PVEAuditor") {
		t.Fatalf("state %q missing %v error %q", inv.State, inv.Missing, inv.Error)
	}
	for ref, v := range before {
		if after[ref].ID != v.ID {
			t.Fatalf("%s forgotten with a token that cannot see it", ref)
		}
	}
	if o := e.svc.Observe(after[refAPI].Config); o.Outcome != uptime.OutcomeDegraded {
		t.Fatalf("API with a partial token: %+v", o)
	}
	if o := e.svc.Observe(after["node/pve1"].Config); o.Outcome != uptime.OutcomeInconclusive {
		t.Fatalf("a node missing from the read: %+v", o)
	}
	sealed := sealTest(t, testSecret)
	c := e.svc.Settings.Get().Proxmox
	c.Secret = sealed
	if r := e.svc.Test(ctx, c, testSecret); r.OK || fmt.Sprint(r.Missing) != "[Sys.Audit]" {
		t.Fatalf("test: %+v", r)
	}
}

// New credentials have their privileges read before anything else, even
// inside the 10 minutes; the same ones are not asked again.
func TestPrivilegesFollowTheCredentials(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	ctx := context.Background()
	e.svc.Poll(ctx)
	e.clk.add(30 * time.Second)
	e.svc.Poll(ctx)
	if n := pve.count("/access/permissions"); n != 1 {
		t.Fatalf("same token, privileges asked %d times", n)
	}
	pve.set(func(f *fakePVE) { f.perms = "permissions_admin.json" })
	e.svc.Settings.Update(ctx, func(a *settings.All) error { a.Proxmox.Secret = sealTest(t, testSecret); return nil })
	e.clk.add(30 * time.Second)
	e.svc.Poll(ctx)
	if inv := e.svc.Inventory(); inv.State != "refused" || pve.count("/access/permissions") != 2 {
		t.Fatalf("new secret: %s, privileges asked %d times", inv.State, pve.count("/access/permissions"))
	}
}

func TestHTTPClientReusedBetweenReads(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	opened := 0
	e.svc.NewSource = func(c settings.Proxmox, secret string) (Source, error) {
		opened++
		return NewClient(c, secret, e.out)
	}
	for i := 0; i < 3; i++ {
		e.svc.Poll(context.Background())
	}
	if opened != 1 {
		t.Fatalf("client built %d times in 3 reads", opened)
	}
	e.svc.Settings.Update(context.Background(), func(a *settings.All) error {
		a.Proxmox.Fingerprint = strings.ToLower(a.Proxmox.Fingerprint)
		return nil
	})
	e.svc.Poll(context.Background())
	if opened != 2 {
		t.Fatal("a changed connection must build a new client")
	}
}

// A machine whose name fits one guest and whose host name fits another is
// linked to neither.
func TestAmbiguousMachineIsNotLinked(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	ctx := context.Background()
	mach, _ := e.eng.Create(ctx, uptime.Config{Name: "web", Type: "machine", Target: "7", MachineID: 7, Interval: 30, Retries: 3, RetryInterval: 20, Notify: true, System: true})
	e.svc.Machines = func() []MachineRef {
		return []MachineRef{{ID: 7, Name: "web", Hostname: "dns.home.arpa", MonitorID: mach.ID}}
	}
	e.svc.Poll(ctx)
	inv := e.svc.View(ctx)
	for _, g := range inv.Guests {
		if g.MachineID != 0 {
			t.Fatalf("%s linked", g.Ref)
		}
	}
	if len(inv.Ambiguous) != 1 || fmt.Sprint(inv.Ambiguous[0].Guests) != "[{qemu/100 web} {lxc/200 dns}]" {
		t.Fatalf("ambiguous %+v", inv.Ambiguous)
	}
	if v, _ := e.eng.View(mach.ID); len(v.ParentIDs) != 0 {
		t.Fatalf("parents %v", v.ParentIDs)
	}
}

// A parent a person gave the machine's monitor stays, even a Proxmox one;
// only what the link added goes away with it.
func TestHandChosenParentsStay(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	ctx := context.Background()
	e.svc.Poll(ctx)
	pve2 := e.monitors()["node/pve2"]
	mach, err := e.eng.Create(ctx, uptime.Config{Name: "web", Type: "machine", Target: "7", MachineID: 7, Interval: 30, Retries: 3, RetryInterval: 20, Notify: true, System: true, ParentIDs: []int64{pve2.ID}})
	if err != nil {
		t.Fatal(err)
	}
	name := "web"
	e.svc.Machines = func() []MachineRef { return []MachineRef{{ID: 7, Name: name, MonitorID: mach.ID}} }
	e.svc.Poll(ctx)
	e.svc.Poll(ctx)
	m := e.monitors()
	if v, _ := e.eng.View(mach.ID); !slices.Equal(v.ParentIDs, []int64{pve2.ID, m["qemu/100"].ID, m["node/pve1"].ID, m[refAPI].ID}) {
		t.Fatalf("linked: %v", v.ParentIDs)
	}
	name = "renamed"
	e.svc.Poll(ctx)
	if v, _ := e.eng.View(mach.ID); !slices.Equal(v.ParentIDs, []int64{pve2.ID}) {
		t.Fatalf("after the link went away: %v, want only the hand-chosen %d", v.ParentIDs, pve2.ID)
	}
}

// The usual ambiguity: a clone with the machine's name. Not linked, and said.
func TestCloneWithTheMachinesNameIsAmbiguous(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	ctx := context.Background()
	mach, _ := e.eng.Create(ctx, uptime.Config{Name: "web", Type: "machine", Target: "7", MachineID: 7, Interval: 30, Retries: 3, RetryInterval: 20, Notify: true, System: true})
	e.svc.Machines = func() []MachineRef { return []MachineRef{{ID: 7, Name: "web", MonitorID: mach.ID}} }
	e.poller(t, pve, 30*time.Second)(resourcesWith(t, [2]string{`"name":"games"`, `"name":"web"`}))
	inv := e.svc.View(ctx)
	if len(inv.Ambiguous) != 1 || fmt.Sprint(inv.Ambiguous[0].Guests) != "[{qemu/100 web} {qemu/101 web}]" || inv.Ambiguous[0].MachineName != "web" {
		t.Fatalf("ambiguous %+v", inv.Ambiguous)
	}
	for _, g := range inv.Guests {
		if g.MachineID != 0 {
			t.Fatalf("%s linked", g.Ref)
		}
	}
}

// Parents a person gives a node or guest monitor stay through the reads.
func TestHandChosenParentsOfProxmoxMonitorsStay(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	ctx := context.Background()
	e.svc.Poll(ctx)
	m := e.monitors()
	extra, _ := e.eng.Create(ctx, uptime.Config{Name: "switch", Type: "ping", Target: "192.0.2.1", Interval: 30, Retries: 1, RetryInterval: 20})
	cfg := m["qemu/100"].Config
	cfg.ParentIDs = append(cfg.ParentIDs, extra.ID)
	if _, err := e.eng.Update(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	e.clk.add(30 * time.Second)
	e.svc.Poll(ctx)
	if v, _ := e.eng.View(m["qemu/100"].ID); !slices.Equal(v.ParentIDs, []int64{m["node/pve1"].ID, extra.ID}) {
		t.Fatalf("parents %v", v.ParentIDs)
	}
	// It migrates to pve2: the old node goes, the hand-chosen parent stays.
	e.poller(t, pve, 30*time.Second)(resourcesWith(t, [2]string{`"id":"qemu/100","type":"qemu","node":"pve1"`, `"id":"qemu/100","type":"qemu","node":"pve2"`}))
	if v, _ := e.eng.View(m["qemu/100"].ID); !slices.Equal(v.ParentIDs, []int64{extra.ID, m["node/pve2"].ID}) {
		t.Fatalf("after migrating: %v", v.ParentIDs)
	}
}

// A parent a person set that the link also wants is still theirs: it stays
// when the link goes.
func TestHandChosenParentThatTheLinkAlsoWantsStays(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	ctx := context.Background()
	e.svc.Poll(ctx)
	node := e.monitors()["node/pve1"]
	mach, _ := e.eng.Create(ctx, uptime.Config{Name: "web", Type: "machine", Target: "7", MachineID: 7, Interval: 30, Retries: 3, RetryInterval: 20, Notify: true, System: true, ParentIDs: []int64{node.ID}})
	name := "web"
	e.svc.Machines = func() []MachineRef { return []MachineRef{{ID: 7, Name: name, MonitorID: mach.ID}} }
	e.svc.Poll(ctx)
	if v, _ := e.eng.View(mach.ID); len(v.ParentIDs) != 3 {
		t.Fatalf("linked: %v", v.ParentIDs)
	}
	name = "renamed"
	e.svc.Poll(ctx)
	if v, _ := e.eng.View(mach.ID); !slices.Equal(v.ParentIDs, []int64{node.ID}) {
		t.Fatalf("after the link went away: %v, want the hand-chosen %d", v.ParentIDs, node.ID)
	}
}

// noGuests is the documented cluster after every guest was deleted.
func noGuests(t *testing.T) string {
	return strings.NewReplacer(`"type":"qemu"`, `"type":"pool"`, `"type":"lxc"`, `"type":"pool"`).Replace(resourcesWith(t))
}

// A token that sees everything reads a cluster whose guests were all
// deleted: they are forgotten as usual, and a new VM under a VMID (older
// Proxmox, no rtime) with another name starts clean.
func TestClusterWithoutGuestsForgetsThem(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	ctx := context.Background()
	slow := e.poller(t, pve, forgetAfter/2)
	first := slow("")
	if _, err := e.svc.SetPower(ctx, "qemu/100", "intermittent"); err != nil {
		t.Fatal(err)
	}
	var m map[string]uptime.View
	for i := 0; i < forgetReads; i++ {
		m = slow(noGuests(t))
	}
	for _, ref := range []string{"qemu/100", "qemu/101", "lxc/200"} {
		if _, ok := m[ref]; ok {
			t.Fatalf("%s still watched in a cluster without guests", ref)
		}
	}
	if m["node/pve1"].ID != first["node/pve1"].ID {
		t.Fatal("the nodes are still there")
	}
	again := slow(resourcesWith(t, [2]string{`"vmid":100,"name":"web"`, `"vmid":100,"name":"mail"`}))
	if p := e.power("qemu/100"); p != "always" || again["qemu/100"].Name != "mail (VM 100)" {
		t.Fatalf("the new guest kept the old power: %q", p)
	}
}

// A monitor a person deletes while its guest is missing stays deleted when
// the guest comes back.
func TestMonitorDeletedWhileMissingStaysDeleted(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	ctx := context.Background()
	slow := e.poller(t, pve, forgetAfter/2)
	first := slow("")
	without := resourcesWith(t, [2]string{`{"id":"qemu/100","type":"qemu"`, `{"id":"pool/x","type":"pool"`})
	slow(without)
	if err := e.eng.Delete(ctx, first["qemu/100"].ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < forgetReads; i++ {
		slow(without)
	}
	if back := slow(""); back["qemu/100"].ID != 0 {
		t.Fatalf("a monitor deleted while its guest was missing came back: %d", back["qemu/100"].ID)
	}
}

// A guest whose monitor a person deleted misses one read and comes back
// renamed (no rtime): it is the same guest, and stays without a monitor.
func TestWatchOffSurvivesOneMissedReadAndARename(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	ctx := context.Background()
	fast := e.poller(t, pve, 30*time.Second)
	first := fast("")
	if err := e.eng.Delete(ctx, first["lxc/200"].ID); err != nil {
		t.Fatal(err)
	}
	fast("")
	fast(resourcesWith(t, [2]string{`{"id":"lxc/200","type":"lxc"`, `{"id":"pool/z","type":"pool"`}))
	if back := fast(resourcesWith(t, [2]string{`"name":"dns"`, `"name":"resolver"`})); back["lxc/200"].ID != 0 {
		t.Fatal("a renamed guest got back the monitor a person deleted")
	}
}

// When the monitor's id cannot be recorded, the monitor just created is
// deleted: the next pass would otherwise create a second one.
func TestUnrecordedMonitorIsNotLeftBehind(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	if _, err := e.svc.DB.Exec(`CREATE TRIGGER no_monitor BEFORE UPDATE OF monitor_id ON proxmox_objects BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	poll := e.poller(t, pve, 30*time.Second)
	poll("")
	poll("")
	e.svc.DB.Exec(`DROP TRIGGER no_monitor`)
	m := poll("")
	n := 0
	for _, v := range e.eng.Views() {
		if v.Type == "pve" {
			n++
		}
	}
	if n != len(m) || n != 6 {
		t.Fatalf("%d pve monitors for %d objects, want 6", n, len(m))
	}
}

// PVEAuditor on / and NoAccess on /vms: the ACL on /vms replaces the
// inherited one, and Proxmox leaves /vms out of the token's privileges. The
// token sees no guest, which does not mean they were deleted.
func TestTokenWithoutAccessToTheGuestsForgetsNothing(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	poll := e.poller(t, pve, forgetAfter/2)
	before := poll("")
	pve.set(func(f *fakePVE) { f.perms = "permissions_vms_noaccess.json" })
	var after map[string]uptime.View
	for i := 0; i < 2*forgetReads; i++ {
		after = poll(noGuests(t))
	}
	if inv := e.svc.Inventory(); inv.State != "insufficient" || fmt.Sprint(inv.Missing) != "[VM.Audit]" {
		t.Fatalf("state %q missing %v", inv.State, inv.Missing)
	}
	for ref, v := range before {
		if after[ref].ID != v.ID {
			t.Fatalf("%s forgotten with a token that cannot see it", ref)
		}
	}
}

// NoAccess on one guest (or on its pool) does not show in the token's
// privileges: the guest is asked about by itself before it is forgotten.
func TestGuestTheTokenMayNotSeeIsNotForgotten(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	poll := e.poller(t, pve, forgetAfter/2)
	first := poll("")
	pve.set(func(f *fakePVE) { f.noAccess = "/vms/100" })
	var m map[string]uptime.View
	for i := 0; i < 3*forgetReads; i++ {
		m = poll(noGuests(t))
	}
	if m["qemu/100"].ID != first["qemu/100"].ID {
		t.Fatal("a guest the token may not see was forgotten")
	}
	if _, ok := m["qemu/101"]; ok {
		t.Fatal("a deleted guest is still watched")
	}
	pve.set(func(f *fakePVE) { f.noAccess = "" })
	for i := 0; i < forgetReads; i++ {
		m = poll(noGuests(t))
	}
	if _, ok := m["qemu/100"]; ok {
		t.Fatal("still watched once the token may see it and it is not there")
	}
}

// orphans are the live "pve" monitors in the database that no row refers to.
func (e env) orphans(t *testing.T) (n int) {
	t.Helper()
	if err := e.svc.DB.QueryRow(`SELECT count(*) FROM monitors WHERE deleted_at IS NULL AND json_extract(config,'$.type')='pve'
		AND id NOT IN (SELECT monitor_id FROM proxmox_objects WHERE monitor_id IS NOT NULL)`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Forgetting a guest fails halfway, at either write: nothing is taken for a
// person's deletion, no monitor is left without its row, and the next read
// finishes the job.
func TestForgettingThatFailsHalfwayIsRetried(t *testing.T) {
	for name, trigger := range map[string]string{
		"the row":     `CREATE TRIGGER fail BEFORE UPDATE ON proxmox_objects WHEN NEW.monitor_id IS NULL BEGIN SELECT RAISE(ABORT, 'disk full'); END`,
		"the monitor": `CREATE TRIGGER fail BEFORE UPDATE OF deleted_at ON monitors WHEN NEW.deleted_at IS NOT NULL BEGIN SELECT RAISE(ABORT, 'disk full'); END`,
	} {
		t.Run(name, func(t *testing.T) {
			pve := newFakePVE(t)
			e := newEnv(t, pve, nil)
			poll := e.poller(t, pve, forgetAfter/2)
			first := poll("")
			without := resourcesWith(t, [2]string{`{"id":"qemu/100","type":"qemu"`, `{"id":"pool/x","type":"pool"`})
			if _, err := e.svc.DB.Exec(trigger); err != nil {
				t.Fatal(err)
			}
			var m map[string]uptime.View
			for i := 0; i < 2*forgetReads; i++ {
				m = poll(without)
			}
			if o, _ := e.row("qemu/100"); m["qemu/100"].ID != first["qemu/100"].ID || o.monitorID != first["qemu/100"].ID || !o.watch {
				t.Fatalf("after the failure: monitor %d (was %d), row %+v", m["qemu/100"].ID, first["qemu/100"].ID, o)
			}
			if _, err := e.svc.DB.Exec(`DROP TRIGGER fail`); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < forgetReads; i++ {
				m = poll(without)
			}
			if _, ok := m["qemu/100"]; ok {
				t.Fatal("not forgotten once the database works again")
			}
			if n := e.orphans(t); n != 0 {
				t.Fatalf("%d monitors without a row", n)
			}
			if back := poll(""); back["qemu/100"].ID == 0 {
				t.Fatal("the guest came back and is not watched")
			}
		})
	}
}

// The same for a guest replaced by another one under its VMID.
func TestReplacingThatFailsHalfwayIsRetried(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	poll := e.poller(t, pve, 30*time.Second)
	first := poll(resourcesWith(t, [2]string{`"vmid":100,`, `"vmid":100,"rtime":1700000000000,`}))
	e.svc.DB.Exec(`CREATE TRIGGER fail BEFORE UPDATE OF deleted_at ON monitors BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	other := resourcesWith(t, [2]string{`"vmid":100,"name":"web"`, `"vmid":100,"rtime":1800000000000,"name":"mail"`})
	poll(other)
	e.svc.DB.Exec(`DROP TRIGGER fail`)
	m := poll(other)
	if m["qemu/100"].ID == first["qemu/100"].ID || m["qemu/100"].Name != "mail (VM 100)" {
		t.Fatalf("the new guest: %+v", m["qemu/100"])
	}
	if n := e.orphans(t); n != 0 {
		t.Fatalf("%d monitors without a row", n)
	}
}

// A row that cannot be read stops the pass: with part of the rows, the
// others would look new and get a second monitor.
func TestUnreadableRowStopsThePass(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	poll := e.poller(t, pve, 30*time.Second)
	first := poll("")
	if _, err := e.svc.DB.Exec(`UPDATE proxmox_objects SET missing_reads='x' WHERE ref='qemu/100'`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.objects(context.Background()); err == nil {
		t.Fatal("a row that cannot be read is not an error")
	}
	poll("")
	e.svc.DB.Exec(`UPDATE proxmox_objects SET missing_reads=0 WHERE ref='qemu/100'`)
	after := poll("")
	n := 0
	for _, v := range e.eng.Views() {
		if v.Type == "pve" {
			n++
		}
	}
	if n != len(first) || e.orphans(t) != 0 {
		t.Fatalf("%d pve monitors, want %d; %d without a row", n, len(first), e.orphans(t))
	}
	for ref, v := range first {
		if after[ref].ID != v.ID {
			t.Fatalf("%s: monitor %d became %d", ref, v.ID, after[ref].ID)
		}
	}
}

// Proxmox leaves a node out of the read while a guest still names it: the
// node is there, and its monitor stays however long that lasts.
func TestNodeAGuestNamesIsNotForgotten(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	poll := e.poller(t, pve, forgetAfter/2)
	first := poll("")
	withoutNode := resourcesWith(t, [2]string{`"type":"node","node":"pve1"`, `"type":"pool","node":"pve1"`})
	var m map[string]uptime.View
	for i := 0; i < 2*forgetReads; i++ {
		m = poll(withoutNode)
	}
	if m["node/pve1"].ID != first["node/pve1"].ID {
		t.Fatalf("pve1's monitor %d became %d while its guests were still listed", first["node/pve1"].ID, m["node/pve1"].ID)
	}
	// Its guests are gone too: now it is forgotten.
	for i := 0; i < forgetReads; i++ {
		m = poll(strings.NewReplacer(`"type":"qemu"`, `"type":"pool"`).Replace(withoutNode))
	}
	if _, ok := m["node/pve1"]; ok {
		t.Fatal("still watched with no guest naming it")
	}
}

// Proxmox always fails when asked about one deleted guest: that one stays as
// it was, asked about now and then, and the rest of the pass goes on.
func TestGuestProxmoxDoesNotAnswerAboutDoesNotStopTheRest(t *testing.T) {
	pve := newFakePVE(t)
	e := newEnv(t, pve, nil)
	var log strings.Builder
	e.svc.Log = slog.New(slog.NewTextHandler(&log, nil))
	poll := e.poller(t, pve, forgetAfter/2)
	first := poll("")
	pve.set(func(f *fakePVE) { f.permFails = "/vms/100" })
	// web and games are deleted, a new VM appears.
	after := strings.Replace(noGuests(t), `{"id":"qemu/100"`, `{"id":"qemu/300","type":"qemu","node":"pve1","vmid":300,"name":"new","status":"running","maxcpu":1},{"id":"qemu/100"`, 1)
	var m map[string]uptime.View
	for i := 0; i < forgetReads; i++ {
		m = poll(after)
	}
	if m["qemu/300"].ID == 0 {
		t.Fatal("the new VM got no monitor")
	}
	if m["qemu/100"].ID != first["qemu/100"].ID {
		t.Fatal("a guest Proxmox did not answer about was forgotten")
	}
	if _, ok := m["qemu/101"]; ok {
		t.Fatal("the guest after it is still watched")
	}
	if n := strings.Count(log.String(), "ref=qemu/100"); n != 1 {
		t.Fatalf("logged %d times:\n%s", n, log.String())
	}
	asked := pve.count("/access/permissions")
	fast := e.poller(t, pve, time.Second)
	for i := 0; i < 5; i++ {
		fast(after)
	}
	if n := pve.count("/access/permissions"); n != asked {
		t.Fatalf("asked %d more times in 5 quick reads", n-asked)
	}
	pve.set(func(f *fakePVE) { f.permFails = "" })
	poll(after)
	if m = poll(after); m["qemu/100"].ID != 0 {
		t.Fatal("not forgotten once Proxmox answers")
	}
}
