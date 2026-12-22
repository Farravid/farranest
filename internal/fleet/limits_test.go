package fleet

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

func knock(f *Fleet, key ed25519.PrivateKey, inv agentproto.Inventory) (int64, agentproto.Status) {
	return f.admit(context.Background(), &agentproto.Session{PeerKey: key.Public().(ed25519.PublicKey), Hello: agentproto.ClientHello{Inventory: inv}}, false)
}

func approved(t *testing.T, f *Fleet, d DemoMachine) int64 {
	t.Helper()
	d.OS, d.Power, d.Approval, d.LastSeen = "linux", "always", "approved", f.clock()
	id, err := f.PutDemoMachine(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func countMonitors(f *Fleet, id int64) int {
	n := 0
	for _, v := range f.Engine.Views() {
		if v.MachineID == id {
			n++
		}
	}
	return n
}

// A pending agent writes its own inventory, and nobody has trusted it yet.
func TestAdmitClampsInventoryText(t *testing.T) {
	f, _ := newFleet(t)
	inv := agentproto.Inventory{Hostname: "nas\n\u202e" + strings.Repeat("ü", 500), OS: "linux", OSVersion: strings.Repeat("v", 500) + "\x00", Arch: strings.Repeat("a", 500)}
	id, st := knock(f, newKey(), inv)
	if st.State != "pending" {
		t.Fatalf("status %+v", st)
	}
	want := "nas" + strings.Repeat("ü", maxInventoryText-3)
	m, _ := f.Machine(id)
	if m.Name != want || m.Hostname != want || len(m.OSVersion) != maxInventoryText || len(m.Arch) != maxInventoryText {
		t.Fatalf("stored as sent: %+v", m)
	}
	items, _ := f.Review.List(context.Background(), false)
	if len(items) != 1 || items[0].Title != "Trust "+want+"?" || strings.Contains(items[0].Summary, strings.Repeat("v", maxInventoryText+1)) {
		t.Fatalf("review %+v", items)
	}

	// The same goes for the hellos of an admitted agent.
	f.onMessage(context.Background(), &conn{f: f, machine: id}, agentproto.Msg("hello", inv))
	if m, _ := f.Machine(id); m.Hostname != want {
		t.Fatalf("hello stored %q", m.Hostname)
	}
}

func TestPendingWithApprovedNameWarns(t *testing.T) {
	f, _ := newFleet(t)
	ctx := context.Background()
	approved(t, f, DemoMachine{Name: "Storage", Hostname: "nas.home.arpa", Fingerprint: "a"})
	id, _ := knock(f, newKey(), agentproto.Inventory{Hostname: "NAS", OS: "linux"})
	other, _ := knock(f, newKey(), agentproto.Inventory{Hostname: "tower", OS: "linux"})
	if m, _ := f.Machine(id); m.SameNameAs != "Storage" {
		t.Fatalf("no warning for the copied name: %+v", m)
	}
	if m, _ := f.Machine(other); m.SameNameAs != "" {
		t.Fatalf("warning for a new name: %q", m.SameNameAs)
	}
	items, _ := f.Review.List(ctx, false)
	for _, it := range items {
		if warns := strings.Contains(it.Summary, "“Storage” is already an approved machine"); warns != (it.ResourceID == id) {
			t.Fatalf("review %+v", it)
		}
	}
	// Once approved (a reinstalled agent), there is nothing left to warn about.
	f.Approve(ctx, id, "")
	if m, _ := f.Machine(id); m.SameNameAs != "" {
		t.Fatal("an approved machine still warns")
	}
}

// Twenty hellos must not close the door to every later agent, and agents that
// keep trying keep their place.
func TestSilentPendingGivesUpItsPlace(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	alive := newKey()
	inv := agentproto.Inventory{Hostname: "x", OS: "linux"}
	aliveID, _ := knock(f, alive, inv)
	for i := 1; i < maxPending; i++ {
		knock(f, newKey(), inv)
	}
	c.add(pendingSilence - time.Minute)
	if _, st := knock(f, newKey(), inv); st.State != "rejected" {
		t.Fatalf("over the cap: %+v", st)
	}
	knock(f, alive, inv)
	c.add(2 * time.Minute)
	id, st := knock(f, newKey(), agentproto.Inventory{Hostname: "tower", OS: "linux"})
	if st.State != "pending" {
		t.Fatalf("silent machines still hold every place: %+v", st)
	}
	if _, ok := f.Machine(aliveID); !ok {
		t.Fatal("dropped an agent that keeps trying")
	}
	items, _ := f.Review.List(ctx, false)
	var rows int
	f.DB.QueryRow(`SELECT count(*) FROM machines`).Scan(&rows)
	if len(items) != maxPending || rows != maxPending {
		t.Fatalf("%d approvals and %d machines, want %d", len(items), rows, maxPending)
	}
	if items[0].Title != "Trust tower?" || items[0].ResourceID != id {
		t.Fatalf("newest approval %+v", items[0])
	}
}

func containersNamed(prefix string, n int) []agentproto.Container {
	out := make([]agentproto.Container, n)
	for i := range out {
		out[i] = agentproto.Container{Name: fmt.Sprintf("%s-%d", prefix, i), State: "running"}
	}
	return out
}

func TestSetContainersCapsList(t *testing.T) {
	f, _ := newFleet(t)
	ctx := context.Background()
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "a"})
	f.SetContainers(ctx, id, containersNamed("a", maxReported+50))
	if n := len(f.Containers(id)); n != maxReported {
		t.Fatalf("%d containers stored, cap %d", n, maxReported)
	}
	if n := countMonitors(f, id); n != maxReported+1 {
		t.Fatalf("%d monitors", n)
	}
	// New names in every report don't add monitors forever.
	f.SetContainers(ctx, id, containersNamed("b", maxReported))
	f.SetContainers(ctx, id, containersNamed("c", maxReported))
	if n := countMonitors(f, id); n != maxMachineMonitors {
		t.Fatalf("%d monitors, cap %d", n, maxMachineMonitors)
	}
	var traces int
	f.DB.QueryRow(`SELECT count(*) FROM audit WHERE action='machine.monitor_cap'`).Scan(&traces)
	if traces != 1 {
		t.Fatalf("%d audit entries for the cap, want 1", traces)
	}
	// Another machine is not affected.
	other := approved(t, f, DemoMachine{Name: "tower", Fingerprint: "b"})
	f.SetContainers(ctx, other, containersNamed("a", 2))
	if n := countMonitors(f, other); n != 3 {
		t.Fatalf("%d monitors on another machine", n)
	}
}

func TestReportsCapTheirLists(t *testing.T) {
	f, _ := newFleet(t)
	ctx := context.Background()
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "a"})
	over := maxReported + 5
	units := make([]agentproto.Unit, over)
	disks := make([]agentproto.Disk, over)
	for i := range over {
		units[i].Name = fmt.Sprintf("u%d.service", i)
		disks[i].Mount = fmt.Sprintf("/m%d", i)
	}
	f.SetUnits(ctx, id, units)
	f.Ingest(ctx, id, agentproto.Metrics{Disks: disks, GPUs: make([]agentproto.GPU, over)})
	// Disks and jobs are remembered between reports, so the cap is on the total.
	for r := range 2 {
		smart := make([]agentproto.SmartDisk, maxReported-r)
		jobs := make([]agentproto.Job, maxReported-r)
		for i := range smart {
			smart[i].ID = fmt.Sprintf("disk-%d-%d", r, i)
			jobs[i] = agentproto.Job{ID: fmt.Sprintf("job-%d-%d", r, i), Kind: "backup"}
		}
		f.IngestSmart(ctx, id, agentproto.SmartReport{Disks: smart})
		f.IngestJobs(ctx, id, agentproto.JobsReport{Jobs: jobs})
	}
	f.mu.Lock()
	m := f.ms[id]
	got := []int{len(m.units), len(m.latest.Disks), len(m.smart), len(m.jobs), len(m.latest.GPUs)}
	f.mu.Unlock()
	if want := []int{maxReported, maxDisks, maxDisks, maxReported, maxGPUs}; !slices.Equal(got, want) {
		t.Fatalf("units, disks, smart, jobs, gpus: %v, want %v", got, want)
	}
	for table, want := range map[string]int{"smart_disks": maxDisks, "jobs": maxReported} {
		var n int
		f.DB.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n)
		if n != want {
			t.Fatalf("%s has %d rows, cap %d", table, n, want)
		}
	}
	if m, _ := f.Machine(id); !slices.Equal(m.Truncated, []string{"units", "jobs", "disks"}) {
		t.Fatalf("truncated %v", m.Truncated)
	}
}

// A flood waits; reports at the fastest interval an agent accepts don't, and
// neither does a log stream someone asked for.
func TestThrottleDelaysFloods(t *testing.T) {
	f, _ := newFleet(t)
	id := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "a"})
	ctx := context.Background()
	start := time.Now()
	for range messageBurst {
		f.throttle(ctx, id)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("a burst of reports waited %v", d)
	}
	f.mu.Lock()
	f.ms[id].nextMessage = time.Now()
	f.mu.Unlock()
	start = time.Now()
	for range 3 {
		f.throttle(ctx, id)
	}
	if d := time.Since(start); d < 250*time.Millisecond {
		t.Fatalf("a flood waited only %v", d)
	}
	if 8*messageEvery > time.Second {
		t.Fatal("an agent that reports every second would fall behind")
	}
	c := &conn{f: f, machine: id, streams: map[string]func(agentproto.Message){"1": func(agentproto.Message) {}}}
	if !c.asked(agentproto.Message{Type: "stream", ID: "1"}) || c.asked(agentproto.Message{Type: "stream", ID: "2"}) || c.asked(agentproto.Message{Type: "containers"}) {
		t.Fatal("only what the hub asked for skips the limit")
	}
}

func TestFloodIsHeldBackOnTheWire(t *testing.T) {
	f, _ := newFleet(t)
	sess, id, _, _ := connectAgent(t, f)
	go func() {
		for range messageBurst + 5 {
			if sess.SendMsg(agentproto.Msg("padding", nil)) != nil {
				return
			}
		}
		sess.SendMsg(agentproto.Msg("bye", nil))
	}()
	start := time.Now()
	waitFor(t, "bye after the flood", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return !f.ms[id].byeAt.IsZero()
	})
	if d := time.Since(start); d < 300*time.Millisecond {
		t.Fatalf("the flood went through in %v", d)
	}
}

func TestAddrsOfAnotherMachineAreContested(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	hello := func(id int64, addrs ...agentproto.Addr) {
		f.onMessage(ctx, &conn{f: f, machine: id}, agentproto.Msg("hello", agentproto.Inventory{OS: "linux", Addrs: addrs}))
	}
	contested := func(id int64) (out []bool) {
		m, _ := f.Machine(id)
		for _, a := range m.Addrs {
			out = append(out, a.Contested)
		}
		return out
	}
	// The claimer has the lower id, so it would win a plain tie.
	claimer := approved(t, f, DemoMachine{Name: "claimer", Fingerprint: "a"})
	nas := approved(t, f, DemoMachine{Name: "nas", Fingerprint: "b"})
	nasAddr := agentproto.Addr{Iface: "eth0", CIDR: "192.0.2.10/24", MAC: "00:00:5e:00:53:10"}
	hello(nas, nasAddr)
	own := agentproto.Addr{Iface: "eth0", CIDR: "192.0.2.20/24", MAC: "00:00:5e:00:53:20"}
	byIP := agentproto.Addr{Iface: "eth1", CIDR: "192.0.2.10/32"}
	byMAC := agentproto.Addr{Iface: "eth2", CIDR: "192.0.2.21/24", MAC: "00:00:5E:00:53:10"}
	hello(claimer, own, byIP, byMAC)
	if got := fmt.Sprint(contested(claimer)); got != "[false true true]" {
		t.Fatalf("contested %s", got)
	}
	hello(nas, nasAddr)
	if contested(nas)[0] {
		t.Fatal("the machine that held the address lost it")
	}
	if got, disputed := f.MachineMonitorAt(ctx, "192.0.2.10"); got != 0 || !disputed {
		t.Fatalf("monitor %d answers for an address two machines report, disputed %v", got, disputed)
	}
	// With both off, the one that held it.
	at := c.now()
	c.add(addrHold)
	if got, _ := f.MachineMonitorAt(ctx, "192.0.2.10"); got != f.ensureMonitor(ctx, nas) {
		t.Fatalf("both off: monitor %d answers for the address, want the holder's", got)
	}
	c.add(at.Sub(c.now()))
	// An agent can't clear or keep the mark by itself, and it survives a restart.
	hello(claimer, own, byIP, byMAC)
	f2 := &Fleet{DB: f.DB, ms: map[int64]*mstate{}}
	if err := f2.load(ctx); err != nil {
		t.Fatal(err)
	}
	if a := f2.ms[claimer].addrs; !a[1].Contested || a[0].Contested {
		t.Fatalf("after reload %+v", a)
	}

	// Once the holder is gone, whoever reports the address has it: DHCP
	// reuse, or the same machine with a reinstalled agent.
	c.add(addrHold + time.Minute)
	hello(claimer, own, byIP)
	if got := fmt.Sprint(contested(claimer)); got != "[false false]" {
		t.Fatalf("still contested after the holder left: %s", got)
	}
	if got, _ := f.MachineMonitorAt(ctx, "192.0.2.10"); got != f.ensureMonitor(ctx, claimer) {
		t.Fatalf("monitor %d, want the live machine's", got)
	}
}
