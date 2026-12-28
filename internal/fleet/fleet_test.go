package fleet

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
)

var jsonUnmarshal = json.Unmarshal

type nopNotifier struct{}

func (nopNotifier) Send(notify.Notification) {}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newFleet(t *testing.T) (*Fleet, *clock) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var key [32]byte
	key[1] = 7
	box, _ := secrets.New(secrets.Keys{Seal: key})
	hub := events.NewHub()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	c := &clock{t: time.Now()}
	f := &Fleet{DB: st.DB, Hub: hub, Audit: audit.New(st.DB, hub), Review: review.New(st.DB, hub), Box: box, Log: log, now: c.now}
	// Monitors here are judged by hand through Step; the engine's own loops
	// must not interfere, so its base probe never counts.
	eng := &uptime.Engine{DB: st.DB, Hub: hub, Notifier: nopNotifier{}, Log: log, PublicURL: func() string { return "" },
		Probe: func(context.Context, uptime.Config) uptime.Observation {
			return uptime.Observation{At: time.Now(), Outcome: uptime.OutcomeInconclusive}
		}}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	f.Engine = eng
	if err := f.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.connectSyncs.Wait) // before the store closes under them
	return f, c
}

func TestRawStatus(t *testing.T) {
	now := time.Now()
	iv := 30 * time.Second
	cases := []struct {
		name            string
		approval, power string
		connected       bool
		lastSeen, bye   time.Time
		want            string
	}{
		{"talking", "approved", "always", true, now, time.Time{}, "up"},
		{"said goodbye", "approved", "always", false, now.Add(-time.Hour), now.Add(-time.Hour), "off"},
		{"intermittent silent", "approved", "intermittent", false, now.Add(-10 * time.Minute), time.Time{}, "off"},
		{"always silent", "approved", "always", false, now.Add(-10 * time.Minute), time.Time{}, "down"},
		{"just dropped", "approved", "always", false, now.Add(-40 * time.Second), time.Time{}, "up"},
		{"pending", "pending", "always", true, now, time.Time{}, "pending"},
	}
	for _, c := range cases {
		if got := RawStatus(c.approval, c.power, c.connected, c.lastSeen, c.bye, now, iv); got != c.want {
			t.Errorf("%s: got %s want %s", c.name, got, c.want)
		}
	}
}

func TestHostPower(t *testing.T) {
	now := time.Now()
	iv := 30 * time.Second
	cases := []struct {
		name, power, raw string
		lastSeen         time.Time
		want             string
	}{
		{"off", "intermittent", "off", now.Add(-time.Hour), "off"},
		{"always-on said goodbye", "always", "off", now.Add(-time.Hour), "off"},
		{"reporting", "intermittent", "up", now.Add(-10 * time.Second), ""},
		{"intermittent late", "intermittent", "up", now.Add(-50 * time.Second), "quiet"},
		{"always-on late", "always", "up", now.Add(-50 * time.Second), ""},
		{"down", "always", "down", now.Add(-time.Hour), ""},
	}
	for _, c := range cases {
		if got := hostPower(c.power, c.raw, c.lastSeen, now, iv); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

// notifies runs n observations through the pure state machine with the
// monitor's own policy and counts alerts.
func notifies(t *testing.T, f *Fleet, monID int64, probe func() uptime.Observation, n int) []int {
	t.Helper()
	cfg, _, ok := f.Engine.Snapshot(monID)
	if !ok {
		t.Fatal("monitor missing")
	}
	var st uptime.State
	var at []int
	for i := 1; i <= n; i++ {
		var effs []uptime.Effect
		st, effs, _ = uptime.Step(st, probe(), cfg.Policy(), uptime.Env{})
		for _, e := range effs {
			if e.Kind == uptime.EffectNotify {
				at = append(at, i)
			}
		}
	}
	return at
}

func TestPowerSemantics(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	now := c.now()
	always, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "nas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "a", LastSeen: now.Add(-10 * time.Minute)})
	desk, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "pc", OS: "linux", Power: "intermittent", Approval: "approved", Fingerprint: "b", LastSeen: now.Add(-10 * time.Minute)})
	bye, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "srv", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "c", LastSeen: now.Add(-time.Hour), ByeAt: now.Add(-time.Hour)})

	probe := func(id int64) func() uptime.Observation {
		return func() uptime.Observation {
			cfg, _, _ := f.Engine.Snapshot(f.ms[id].monitorID)
			return f.probeMachine(cfg)
		}
	}
	// An always-on machine that went silent alerts only once the confirmation is complete.
	cfg, _, _ := f.Engine.Snapshot(f.ms[always].monitorID)
	got := notifies(t, f, f.ms[always].monitorID, probe(always), cfg.Retries+2)
	if len(got) != 1 || got[0] != cfg.Retries {
		t.Fatalf("always-on silence: alerts at %v, want one at check %d", got, cfg.Retries)
	}
	if o := probe(always)(); o.Kind != "machine_offline" {
		t.Fatalf("kind %q", o.Kind)
	}
	if m, _ := f.Machine(always); m.Status != "degraded" {
		t.Fatalf("before confirmation the machine is degraded, got %s", m.Status)
	}
	// Silence is normal for an intermittent machine, and a goodbye is never an outage.
	for _, id := range []int64{desk, bye} {
		if got := notifies(t, f, f.ms[id].monitorID, probe(id), 6); len(got) != 0 {
			t.Fatalf("machine %d alerted at %v", id, got)
		}
		if m, _ := f.Machine(id); m.Status != "off" {
			t.Fatalf("machine %d: %s, want off", id, m.Status)
		}
	}
	// Bye from a connected agent turns it off at once.
	f.AttachPeer(ctx, always, nil)
	f.Bye(ctx, always)
	if m, _ := f.Machine(always); m.Status != "off" {
		t.Fatalf("after bye: %s", m.Status)
	}
}

func metricsAt(t time.Time, cpu float64) agentproto.Metrics {
	return agentproto.Metrics{At: t.UnixMilli(), CPU: agentproto.CPU{Pct: &cpu, Cores: 4}}
}

func TestThresholdIsWindowAverage(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "atlas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "x", LastSeen: c.now()})
	f.AttachPeer(ctx, id, nil)
	cfg := uptime.Config{Type: "threshold", MachineID: id, Metric: "cpu", Target: "cpu", Above: 90, Window: 5, Severity: "warning", Retries: 2, RetryInterval: 30, Interval: 60, Notify: true}
	report := func(minutes int, cpu func(i int) float64) {
		for i := 0; i < minutes*6; i++ {
			c.add(10 * time.Second)
			f.Ingest(ctx, id, metricsAt(c.now(), cpu(i)))
		}
	}
	judge := func() uptime.Observation { return f.probeThreshold(cfg) }

	// A one-minute spike to 100 % inside five quiet minutes stays under the average.
	report(5, func(i int) float64 {
		if i >= 12 && i < 18 {
			return 100
		}
		return 20
	})
	if o := judge(); o.Outcome != uptime.OutcomeOK {
		t.Fatalf("spike: %v %s", o.Outcome, o.Message)
	}
	// Five sustained minutes at 97 % cross it.
	report(5, func(int) float64 { return 97 })
	if o := judge(); o.Outcome != uptime.OutcomeDegraded || o.Kind != "threshold" {
		t.Fatalf("sustained: %v %s", o.Outcome, o.Message)
	}
	var st uptime.State
	pol := cfg.Policy()
	pol.ConfirmFor = 0 // this test is about the window average, not the 15 min wait
	var alerts int
	for i := 0; i < 3; i++ {
		var effs []uptime.Effect
		st, effs, _ = uptime.Step(st, judge(), pol, uptime.Env{})
		for _, e := range effs {
			if e.Kind == uptime.EffectNotify {
				alerts++
			}
		}
	}
	if alerts != 1 || st.Status != uptime.StatusDegraded {
		t.Fatalf("sustained load: %d alerts, status %s", alerts, st.Status)
	}
	// Back to normal: it recovers.
	report(6, func(int) float64 { return 15 })
	var effs []uptime.Effect
	st, effs, _ = uptime.Step(st, judge(), pol, uptime.Env{})
	if st.Status != uptime.StatusUp || len(effs) == 0 {
		t.Fatalf("recovery: %s %v", st.Status, effs)
	}
	// With the machine off, thresholds never count.
	f.Bye(ctx, id)
	if o := judge(); o.Outcome != uptime.OutcomeInconclusive {
		t.Fatalf("machine off: %v", o.Outcome)
	}
}

// handshake connects an agent with key priv (and token) and returns the hub's verdict.
func handshake(t *testing.T, f *Fleet, priv ed25519.PrivateKey, token string, local bool) agentproto.Status {
	t.Helper()
	a, b := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.serveTransport(ctx, &agentproto.StreamTransport{RW: b}, local)
		close(done)
	}()
	sess, err := agentproto.Dial(&agentproto.StreamTransport{RW: a}, priv, f.PublicKey(), token, agentproto.Inventory{Hostname: "pc", OS: "linux", Chassis: "desktop", Power: "intermittent"})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	m, err := sess.RecvMsg()
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	var st agentproto.Status
	if err := jsonUnmarshal(m.Data, &st); err != nil {
		t.Fatal(err)
	}
	cancel()
	a.Close()
	<-done
	return st
}

func newKey() ed25519.PrivateKey {
	_, k, _ := ed25519.GenerateKey(nil)
	return k
}

func TestEnrollment(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()

	e, err := f.Enroll(ctx, "sam", "https://farranest.home.arpa")
	if err != nil {
		t.Fatal(err)
	}
	k1 := newKey()
	if st := handshake(t, f, k1, e.Token, false); st.State != "accepted" || st.Machine == 0 {
		t.Fatalf("valid token: %+v", st)
	}
	// The same token again, by another key: spent, so the newcomer waits.
	k2 := newKey()
	if st := handshake(t, f, k2, e.Token, false); st.State != "pending" {
		t.Fatalf("reused token: %+v", st)
	}
	// The enrolled key reconnects without token.
	if st := handshake(t, f, k1, "", false); st.State != "accepted" {
		t.Fatalf("known key: %+v", st)
	}
	// Expired token.
	c.add(-25 * time.Hour)
	old, _ := f.Enroll(ctx, "sam", "")
	c.add(25 * time.Hour)
	k3 := newKey()
	if st := handshake(t, f, k3, old.Token, false); st.State != "pending" {
		t.Fatalf("expired token: %+v", st)
	}
	// No token: pending with an approval in the review, until a person approves.
	k4 := newKey()
	st := handshake(t, f, k4, "", false)
	if st.State != "pending" {
		t.Fatalf("no token: %+v", st)
	}
	items, _ := f.Review.List(ctx, false)
	var pending int64
	for _, it := range items {
		if it.Kind == "approval" && it.Resource == "machine" && strings.Contains(it.Summary, agentproto.Fingerprint(k4.Public().(ed25519.PublicKey))) {
			pending = it.ID
		}
	}
	if pending == 0 {
		t.Fatalf("no approval item for the new key: %+v", items)
	}
	f.Review.HandleApprove("machine", func(ctx context.Context, data json.RawMessage) error {
		var d struct {
			MachineID int64 `json:"machineId"`
		}
		jsonUnmarshal(data, &d)
		return f.Approve(ctx, d.MachineID, "")
	})
	if _, err := f.Review.Decide(ctx, pending, "approve", "sam"); err != nil {
		t.Fatal(err)
	}
	if st := handshake(t, f, k4, "", false); st.State != "accepted" {
		t.Fatalf("after approval: %+v", st)
	}
	// The local socket pairs the host by itself and tells it not to report containers.
	k5 := newKey()
	st = handshake(t, f, k5, "", true)
	if st.State != "accepted" || st.Containers {
		t.Fatalf("local socket: %+v", st)
	}
	if f.LocalID() != st.Machine {
		t.Fatalf("local machine %d, got %d", f.LocalID(), st.Machine)
	}
	// Strangers without a token can't pile up pending machines forever.
	for i := 0; i < maxPending; i++ {
		handshake(t, f, newKey(), "", false)
	}
	if st := handshake(t, f, newKey(), "", false); st.State != "rejected" {
		t.Fatalf("pending machines must be capped: %+v", st)
	}
}

func TestContainersIncorporatedAndUndoRemembered(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "atlas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "z", LastSeen: c.now()})
	f.Review.HandleUndo("container.forget", f.ForgetContainers)
	list := []agentproto.Container{{Name: "jellyfin", State: "running"}, {Name: "speedtest", State: "exited"}}
	f.SetContainers(ctx, id, list)

	byName := map[string]uptime.View{}
	for _, v := range f.Engine.Views() {
		if v.Type == "docker" && v.MachineID == id {
			byName[v.Target] = v
		}
	}
	if len(byName) != 2 {
		t.Fatalf("container monitors: %v", byName)
	}
	if !byName["speedtest"].Paused || byName["jellyfin"].Paused {
		t.Fatal("a container already stopped when found starts paused; a running one does not")
	}
	if n := byName["jellyfin"].Name; n != "jellyfin" {
		t.Fatalf("container monitor name %q: the UI shows the type, the name carries no suffix", n)
	}
	if p := byName["jellyfin"].ParentIDs; len(p) != 1 || p[0] != f.ms[id].monitorID {
		t.Fatalf("container monitor must depend on the machine: %v", p)
	}
	items, _ := f.Review.List(ctx, false)
	if len(items) != 1 || items[0].Kind != "added" || !items[0].Undoable {
		t.Fatalf("review: %+v", items)
	}
	// A second snapshot adds nothing.
	f.SetContainers(ctx, id, list)
	if items, _ := f.Review.List(ctx, false); len(items) != 1 {
		t.Fatalf("second snapshot re-added: %+v", items)
	}
	if _, err := f.Review.Decide(ctx, items[0].ID, "undo", "sam"); err != nil {
		t.Fatal(err)
	}
	for _, v := range f.Engine.Views() {
		if v.Type == "docker" {
			t.Fatalf("undo left monitor %s", v.Name)
		}
	}
	// Seen again: the decision is remembered.
	f.SetContainers(ctx, id, list)
	for _, v := range f.Engine.Views() {
		if v.Type == "docker" {
			t.Fatalf("undone container came back: %s", v.Name)
		}
	}
	if items, _ := f.Review.List(ctx, false); len(items) != 0 {
		t.Fatalf("undone item came back: %+v", items)
	}
}

// With a plain http:// public URL, the command must not pipe a script that
// anyone on the path could replace into sudo sh.
func TestEnrollCommandRefusesPipeOverHTTP(t *testing.T) {
	f, _ := newFleet(t)
	e, err := f.Enroll(context.Background(), "sam", "http://farranest.home.arpa")
	if err != nil {
		t.Fatal(err)
	}
	if !e.Insecure || strings.Contains(e.Commands.Linux, "curl") || strings.Contains(e.Commands.Linux, "|") {
		t.Fatalf("http:// enrollment: insecure=%v linux=%q", e.Insecure, e.Commands.Linux)
	}
	if !strings.Contains(e.Commands.Linux, "--hub-key "+e.HubKey) || !strings.Contains(e.Commands.Linux, "--hub http://farranest.home.arpa") {
		t.Fatalf("manual command lost its flags: %q", e.Commands.Linux)
	}
	if strings.Contains(e.Commands.Windows, "irm") || !strings.Contains(e.Commands.Windows, `-File .\install.ps1 -Hub http://farranest.home.arpa -HubKey `+e.HubKey+" -Token "+e.Token) {
		t.Fatalf("http:// enrollment: windows=%q", e.Commands.Windows)
	}
	e, _ = f.Enroll(context.Background(), "sam", "https://farranest.home.arpa")
	if want := "& ([scriptblock]::Create((irm https://farranest.home.arpa/api/v1/agent/install.ps1))) -Hub https://farranest.home.arpa -HubKey " + e.HubKey + " -Token " + e.Token; e.Commands.Windows != want {
		t.Fatalf("https:// enrollment: windows=%q", e.Commands.Windows)
	}
	if e.Insecure || !strings.Contains(e.Commands.Linux, "| sudo sh -s --") {
		t.Fatalf("https:// enrollment: insecure=%v linux=%q", e.Insecure, e.Commands.Linux)
	}
}

// The list colours its meters with the machine's own thresholds, the same the
// detail page uses, so each machine in /machines carries them.
func TestMachineViewCarriesItsThresholds(t *testing.T) {
	f, _ := newFleet(t)
	ctx := context.Background()
	f.ensureLocal(ctx)
	id := f.LocalID()
	f.ensureThresholds(ctx, id, []agentproto.Disk{{Mount: "/srv", TotalBytes: 8 << 40}}, nil, false, false)
	var found bool
	for _, m := range f.Machines() {
		if m.ID != id {
			continue
		}
		for _, th := range m.Thresholds {
			if th.Metric == "disk" && th.Target != nil && *th.Target == "/srv" && th.Above == 90 && th.Severity == "warning" {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("/machines must carry the disk thresholds")
	}
}

// The command says which agent it installs: a binary changed on the hub or in
// the release after the command was made does not pass install.sh.
func TestEnrollCommandPinsAgentSHA256(t *testing.T) {
	f, _ := newFleet(t)
	f.AgentDist = t.TempDir()
	linux := func(url string) string {
		t.Helper()
		e, err := f.Enroll(context.Background(), "sam", url)
		if err != nil {
			t.Fatal(err)
		}
		return e.Commands.Linux
	}
	if got := linux("https://farranest.home.arpa"); strings.Contains(got, "--sha256") || strings.Contains(got, "--from-hub") {
		t.Errorf("without binaries: %q", got)
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(f.AgentDist, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("farranest-agent-linux-amd64", "x86")
	write("farranest-agent-linux-arm64", "arm")
	sums := fmt.Sprintf(" --sha256 amd64:%x,arm64:%x", sha256.Sum256([]byte("x86")), sha256.Sum256([]byte("arm")))
	for _, url := range []string{"https://farranest.home.arpa", "http://farranest.home.arpa"} {
		if got := linux(url); !strings.HasSuffix(got, " --from-hub"+sums) {
			t.Errorf("a hub that is no release: %q", got)
		}
	}
	write("release", "v1.2.3\n")
	if got := linux("https://farranest.home.arpa"); !strings.HasSuffix(got, " --version v1.2.3"+sums) {
		t.Errorf("a release: %q", got)
	}
	if e, _ := f.Enroll(context.Background(), "sam", "https://farranest.home.arpa"); strings.Contains(e.Commands.Windows, "-Sha256") {
		t.Errorf("no Windows binary to pin: %q", e.Commands.Windows)
	}
	write("farranest-agent-windows-amd64.exe", "exe")
	pin := fmt.Sprintf(" -Sha256 %x", sha256.Sum256([]byte("exe")))
	if e, _ := f.Enroll(context.Background(), "sam", "https://farranest.home.arpa"); !strings.HasSuffix(e.Commands.Windows, " -Version v1.2.3"+pin) {
		t.Errorf("a release for Windows: %q", e.Commands.Windows)
	}
	os.Remove(filepath.Join(f.AgentDist, "release"))
	if e, _ := f.Enroll(context.Background(), "sam", "https://farranest.home.arpa"); !strings.HasSuffix(e.Commands.Windows, " -FromHub"+pin) {
		t.Errorf("a hub that is no release, for Windows: %q", e.Commands.Windows)
	}
}
