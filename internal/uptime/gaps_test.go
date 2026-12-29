package uptime

import (
	"context"
	"fmt"
	"net"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/netcheck"
)

// closedPort is a local address nobody listens on.
func closedPort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// network is one whose gateway can change, and answer pings or not.
type network struct {
	mu      sync.Mutex
	gw      net.IP
	answers bool
	pings   int
}

func (n *network) set(gw net.IP, answers bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.gw, n.answers = gw, answers
}

// check is the self check of that network. Hosts named "local…" are on this
// machine.
func (n *network) check() *SelfCheck {
	return &SelfCheck{
		gateway: func() net.IP { n.mu.Lock(); defer n.mu.Unlock(); return n.gw },
		ping: func(context.Context, string) netcheck.Outcome {
			n.mu.Lock()
			defer n.mu.Unlock()
			n.pings++
			if n.answers {
				return netcheck.OK
			}
			return netcheck.Fail
		},
		leaves: func(_ context.Context, host, _ string, _ []net.IP) bool { return !strings.HasPrefix(host, "local") }}
}

var gwA, gwB = net.IPv4(192, 0, 2, 1), net.IPv4(192, 0, 2, 254)

// refuse makes the checks set to fail do it as a network does.
func (h *house) refuse() {
	h.probe = func(_ context.Context, cfg Config) Observation {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.out[cfg.Name] == OutcomeFail {
			return refused()
		}
		return Observation{At: time.Now(), Outcome: OutcomeOK}
	}
}

func TestOutageBehindAGatewayThatDropsPings(t *testing.T) {
	inHouse(t, func(h *house) {
		h.self = (&network{gw: gwA}).check()
		h.refuse()
		h.restart()
		h.set(OutcomeFail, "web")
		v := h.add(Config{Name: "web"})
		h.wait(10 * time.Minute)
		h.want("a gateway that never answers", "Down: web")
		if s := h.status(v); s != StatusDown {
			t.Fatalf("status %s", s)
		}
	})
}

func TestGatewayThatAnsweredTellsAnOutageOfTheNetwork(t *testing.T) {
	for name, gw := range map[string]net.IP{"the same": gwA, "another since": gwB} {
		t.Run(name, func(t *testing.T) {
			ctx, n := context.Background(), &network{gw: gwA, answers: true}
			s := n.check()
			s.Learn(ctx)
			n.set(gw, true)
			s.Learn(ctx)
			n.set(gw, false)
			if s.OK(ctx) {
				t.Fatal("the gateway answered and does not now: the network is down")
			}
		})
	}
}

// Farranest starts with the power, before the router is up. What runs on the
// same machine answers meanwhile.
func TestStartBeforeTheRouter(t *testing.T) {
	inHouse(t, func(h *house) {
		n := &network{gw: gwA, answers: true}
		h.self = n.check()
		h.refuse()
		h.restart()
		h.add(Config{Name: "git"})
		h.add(Config{Name: "wiki"})
		h.add(Config{Name: "local"})
		h.wait(time.Hour)
		h.want("with network", "")
		n.set(gwA, false)
		h.set(OutcomeFail, "git", "wiki")
		h.self = n.check()
		h.restart()
		h.wait(3 * time.Hour)
		h.want("the router is starting", "Farranest has lost its network")
	})
}

// A router that is off for a while, with another machine at home answering.
func TestRouterOffForAWhile(t *testing.T) {
	inHouse(t, func(h *house) {
		n := &network{gw: gwA, answers: true}
		h.self = n.check()
		h.refuse()
		h.restart()
		h.add(Config{Name: "git"})
		h.add(Config{Name: "wiki"})
		h.add(Config{Name: "nas"})
		h.wait(time.Hour)
		if n.mu.Lock(); n.pings > 14 {
			t.Errorf("%d pings in an hour with network, want one every five minutes", n.pings)
		}
		n.mu.Unlock()
		for range 3 { // each outage counts from its own start
			n.set(gwA, false)
			h.set(OutcomeFail, "git", "wiki")
			h.wait(30 * time.Minute)
			n.set(gwA, true)
			h.set(OutcomeOK, "git", "wiki")
			h.wait(20 * time.Minute)
			h.want("the router was off", "Farranest has lost its network|Farranest has its network back")
		}
	})
}

// A service fails just as the router stops answering pings for good.
func TestNetworkIsBackOnceTheGatewayIsForgotten(t *testing.T) {
	inHouse(t, func(h *house) {
		n := &network{gw: gwA, answers: true}
		h.self = n.check()
		h.refuse()
		h.restart()
		h.add(Config{Name: "git"})
		h.add(Config{Name: "wiki"})
		h.wait(time.Hour)
		n.set(gwA, false)
		h.set(OutcomeFail, "git")
		h.wait(30 * time.Minute)
		h.want("it may be the network", "Farranest has lost its network")
		h.wait(time.Hour)
		h.want("the gateway is forgotten", "Farranest has its network back|Down: git")
	})
}

// A router that stops answering pings, by an update or a setting, while the
// network works.
func TestGatewayThatStopsAnsweringHidesNoOutage(t *testing.T) {
	inHouse(t, func(h *house) {
		n := &network{gw: gwA, answers: true}
		h.self = n.check()
		h.refuse()
		h.restart()
		h.add(Config{Name: "git"})
		h.add(Config{Name: "wiki"})
		h.wait(time.Hour)
		n.set(gwA, false)
		h.wait(2 * time.Hour)
		for _, name := range []string{"git", "wiki"} { // the second, after a restart
			h.set(OutcomeFail, "git", "wiki")
			h.set(OutcomeOK, map[string]string{"git": "wiki", "wiki": "git"}[name])
			h.wait(10 * time.Minute)
			if got := h.told(); !strings.Contains(got, "Down: "+name) || strings.Contains(got, "network") {
				t.Fatalf("%s fails: %q", name, got)
			}
			h.self = n.check()
			h.restart()
		}
	})
}

func TestOnlyOtherMachinesProveTheNetwork(t *testing.T) {
	ctx := context.Background()
	const gw, other = "192.0.2.1", "198.51.100.7"
	own := sourceFor(gw)
	if own == nil {
		t.Skip("this machine has no network")
	}
	for host, want := range map[string]bool{"127.0.0.1": false, own.String(): false, other: true} {
		if got := leavesMachine(ctx, host, gw, nil); got != want {
			t.Errorf("%s: %v, want %v", host, got, want)
		}
	}
	for target, want := range map[string]string{"https://git.example.com:8443/x": "git.example.com", "192.0.2.7:22": "192.0.2.7", "nas.home.arpa": "nas.home.arpa"} {
		if got := targetHost(target); got != want {
			t.Errorf("%s: %q, want %q", target, got, want)
		}
	}
}

// Someone presses "check now" on a slow address and changes it meanwhile.
func TestCheckNowOfAnAddressThatChanged(t *testing.T) {
	inHouse(t, func(h *house) {
		slow := make(chan struct{})
		h.probe = func(_ context.Context, c Config) Observation {
			if c.Target == "old.invalid:80" {
				<-slow
				return refused()
			}
			return Observation{At: time.Now(), Outcome: OutcomeOK}
		}
		h.restart()
		ctx := context.Background()
		v := h.add(Config{Name: "web", Retries: 1, Interval: 3600})
		h.wait(time.Minute)
		to := func(target string) {
			cfg, _, _ := h.Snapshot(v.ID)
			cfg.Target = target
			if _, err := h.Update(ctx, cfg); err != nil {
				t.Fatal(err)
			}
		}
		to("old.invalid:80")
		answer := make(chan Heartbeat, 1)
		go func() { hb, _ := h.CheckNow(ctx, v.ID); answer <- hb }()
		h.wait(time.Second)
		to("new.invalid:80")
		h.wait(time.Minute)
		close(slow)
		if hb := <-answer; hb.Status != StatusDown || hb.Message != "Connection refused" {
			t.Fatalf("whoever asked got %+v", hb)
		}
		h.wait(time.Second)
		h.want("the new address works", "")
	})
}

// Many presses in one short cut, at once or one after another.
func TestManyPressesDoNotConfirmAnOutage(t *testing.T) {
	for _, together := range []bool{true, false} {
		inHouse(t, func(h *house) {
			v := h.add(Config{Name: "web", Retries: 3, Interval: 60})
			h.wait(time.Minute)
			h.set(OutcomeFail, "web")
			var wg sync.WaitGroup
			for range 10 {
				wg.Go(func() {
					if hb, err := h.CheckNow(context.Background(), v.ID); err != nil || hb.Status != StatusDown {
						t.Errorf("%+v %v, want down", hb, err)
					}
				})
				if !together {
					wg.Wait()
				}
			}
			wg.Wait()
			h.set(OutcomeOK, "web")
			h.wait(10 * time.Minute)
			h.want("a cut of a moment", "")
		})
	}
}

// Someone presses while the scheduled check is under way: one probe.
func TestCheckNowJoinsTheScheduledCheck(t *testing.T) {
	inHouse(t, func(h *house) {
		var probes atomic.Int32
		h.probe = func(_ context.Context, cfg Config) Observation {
			probes.Add(1)
			time.Sleep(5 * time.Second)
			return refused()
		}
		h.restart()
		v := h.add(Config{Name: "web", Retries: 2, Interval: 3600, RetryInterval: 3600})
		for probes.Load() == 0 {
			h.wait(time.Second)
		}
		if _, err := h.CheckNow(context.Background(), v.ID); err != nil {
			t.Fatal(err)
		}
		h.wait(time.Minute)
		if n := probes.Load(); n != 1 {
			t.Fatalf("%d probes, want 1", n)
		}
		h.want("one failure of two", "")
	})
}

func TestCheckNowDoesNotCountWhatIsNotTheService(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for name, c := range map[string]struct {
		target string
		cancel bool
		want   Status
	}{
		"the person left":          {l.Addr().String(), true, StatusUp},
		"Farranest has no network": {closedPort(t), false, StatusUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			te := newTestEngine(t)
			v, err := te.Create(context.Background(), Config{Name: "web", Type: "tcp", Target: c.target, Paused: true})
			if err != nil {
				t.Fatal(err)
			}
			te.Probe = NewChecker(nil).Probe
			te.Self = &SelfCheck{Target: func() string { return closedPort(t) }}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if c.cancel {
				cancel()
			}
			hb, err := te.CheckNow(ctx, v.ID)
			if err != nil || hb.Status != c.want {
				t.Fatalf("%+v %v, want %s", hb, err, c.want)
			}
		})
	}
}

func TestYearLatencyIgnoresHoursWithoutAnAnswer(t *testing.T) {
	te := newTestEngine(t)
	id := te.create(t, "web")
	const day = int64(86400_000)
	now := time.UnixMilli(1_700_000_000_000 / day * day)
	for h, lat := range []any{100.0, nil} {
		if _, err := te.DB.Exec(`INSERT INTO rollups(monitor_id,res,t,n,lat_min,lat_avg,lat_max,up_n,degraded_n,down_n,other_n) VALUES(?,3600,?,60,?,?,?,0,0,0,0)`,
			id, now.UnixMilli()-day+int64(h)*3600_000, lat, lat, lat); err != nil {
			t.Fatal(err)
		}
	}
	h, err := LoadHistory(context.Background(), te.DB, id, "1y", now)
	if err != nil || len(h.Points) != 1 || h.Points[0].Latency == nil || *h.Points[0].Latency != 100 {
		t.Fatalf("%+v %v, want one point of 100 ms", h, err)
	}
}

func TestOnlyMaintenanceIsDrawnAsMaintenance(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	off, window := te.create(t, "off"), te.create(t, "window")
	const hour = int64(3600_000)
	now := time.UnixMilli(1_700_000_000_000 / hour * hour)
	for m := int64(1); m <= 24*60; m++ {
		for id, status := range map[int64]Status{off: StatusOff, window: StatusMaintenance} {
			if _, err := te.DB.Exec(`INSERT INTO heartbeats(monitor_id,t,status,message) VALUES(?,?,?,'')`, id, now.UnixMilli()-m*60_000, string(status)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := Compact(ctx, te.DB, now, true); err != nil {
		t.Fatal(err)
	}
	for _, rng := range []string{"24h", "7d", "30d", "1y"} {
		for id, want := range map[int64]Status{off: StatusUnknown, window: StatusMaintenance} {
			h, err := LoadHistory(ctx, te.DB, id, rng, now)
			if err != nil || len(h.Points) == 0 {
				t.Fatalf("%s: %d points, %v", rng, len(h.Points), err)
			}
			for _, p := range h.Points {
				if p.Status != want {
					t.Fatalf("%s: %s, want %s", rng, p.Status, want)
				}
			}
		}
	}
}

func TestEveryValidationCodeHasItsText(t *testing.T) {
	for _, file := range []string{"config.go", "request.go"} {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`(?:errors\.New|fmt\.Errorf)\("([a-z_]+)"\)`).FindAllStringSubmatch(string(src), -1) {
			if ErrorTexts[m[1]] == "" {
				t.Errorf("%s: %s has no text", file, m[1])
			}
		}
	}
}

// A container stopped for a minute, whose app is back with it.
func TestAppThatReturnsWithItsContainerIsQuiet(t *testing.T) {
	inHouse(t, func(h *house) {
		ctr := h.add(Config{Name: "ctr", Type: "docker", Target: "app", Interval: 30, Retries: 1})
		h.add(Config{Name: "app", Interval: 30, Retries: 2, ParentIDs: []int64{ctr.ID}})
		h.wait(5 * time.Minute)
		h.set(OutcomeFail, "ctr", "app")
		h.wait(time.Minute)
		h.want("stopped", "Down: ctr")
		h.set(OutcomeOK, "ctr", "app")
		h.apply("ctr", OutcomeOK) // seen back before the app is checked
		h.wait(10 * time.Minute)
		h.want("started", "Recovered: ctr")
	})
}

// A parent that is paused, archived or deleted while it silences a monitor, or
// while that one waits after its return, does not keep the outage quiet.
func TestParentLeavesWhileItsChildIsDown(t *testing.T) {
	for _, how := range []string{"pause", "archive", "delete"} {
		for _, waiting := range []bool{false, true} {
			for _, typ := range []string{"tcp", "daily", "push"} {
				name := how + "/" + typ
				if waiting {
					name += "/waiting"
				}
				t.Run(name, func(t *testing.T) {
					inHouse(t, func(h *house) {
						ctx := context.Background()
						srv := h.add(Config{Name: "server"})
						c := Config{Name: "git", ParentIDs: []int64{srv.ID}, Interval: 60}
						if typ != "tcp" {
							c.Interval = 86400
						}
						if typ == "push" {
							c.Type = "push"
						}
						v := h.add(c)
						h.wait(time.Minute)
						h.set(OutcomeFail, "server")
						h.wait(5 * time.Minute)
						h.set(OutcomeFail, "git")
						if typ == "push" {
							h.push(v, "down")
						} else {
							for range 3 {
								h.apply("git", OutcomeFail)
							}
						}
						h.told()
						if waiting {
							h.set(OutcomeOK, "server")
							h.apply("server", OutcomeOK)
							h.wait(20 * time.Second)
							h.want("the server is back", "Recovered: server")
						}
						var err error
						switch how {
						case "pause":
							_, err = h.SetPaused(ctx, srv.ID, true)
						case "archive":
							_, err = h.SetArchived(ctx, srv.ID, true)
						case "delete":
							_, err = h.DeleteDetaching(ctx, srv.ID)
						}
						if err != nil {
							t.Fatal(err)
						}
						h.wait(10 * time.Minute)
						h.want("ten minutes later", "Down: git")
						h.wait(26 * time.Hour)
						h.want("a day later", "")
					})
				})
			}
		}
	}
}

func TestSilencingParentIsPausedAndTheOtherReturns(t *testing.T) {
	inHouse(t, func(h *house) {
		a, b := h.add(Config{Name: "aa"}), h.add(Config{Name: "bb"})
		h.add(Config{Name: "git", Interval: 86400, ParentIDs: []int64{a.ID, b.ID}})
		h.wait(time.Minute)
		h.set(OutcomeFail, "aa", "bb", "git")
		h.wait(5 * time.Minute)
		for range 3 {
			h.apply("git", OutcomeFail)
		}
		h.told()
		if _, err := h.SetPaused(context.Background(), a.ID, true); err != nil {
			t.Fatal(err)
		}
		h.wait(10 * time.Minute)
		h.want("the other is still down", "")
		h.set(OutcomeOK, "bb")
		h.wait(10 * time.Minute)
		h.want("the other is back", "Recovered: bb|Still down after bb came back [git.]")
	})
}

// A child the person already heard is degraded.
func TestDegradedIsNotToldTwice(t *testing.T) {
	inHouse(t, func(h *house) {
		srv := h.add(Config{Name: "server"})
		h.add(Config{Name: "git", Interval: 86400, ParentIDs: []int64{srv.ID}})
		h.wait(time.Minute)
		three := func(o Outcome) {
			h.set(o, "git")
			for range 3 {
				h.apply("git", o)
			}
		}
		three(OutcomeDegraded)
		h.want("degraded", "Degraded: git")
		h.set(OutcomeFail, "server")
		h.wait(5 * time.Minute)
		three(OutcomeFail)
		three(OutcomeDegraded)
		h.told()
		if _, err := h.SetPaused(context.Background(), srv.ID, true); err != nil {
			t.Fatal(err)
		}
		h.wait(26 * time.Hour)
		h.want("it was told already", "")
	})
}

// A parent that stays down but is no longer the child's, or that is only
// degraded, with a window, a restart and a second parent mixed in: one notice
// of the child, one recovery, and nobody hears that the parent came back.
func TestParentStopsBeingDown(t *testing.T) {
	for _, how := range []string{"degrade", "detach", "swap"} {
		for _, typ := range []string{"tcp", "daily", "push"} {
			for _, mix := range []string{"plain", "restart", "restart-late", "window", "window-late", "two"} {
				t.Run(how+"/"+typ+"/"+mix, func(t *testing.T) {
					t.Parallel()
					inHouse(t, func(h *house) {
						ctx := context.Background()
						srv, other := h.add(Config{Name: "server"}), h.add(Config{Name: "other"})
						c := Config{Name: "git", ParentIDs: []int64{srv.ID}, Interval: 60}
						if mix == "two" {
							c.ParentIDs = []int64{srv.ID, other.ID}
						}
						if typ != "tcp" {
							c.Interval = 86400
						}
						if typ == "push" {
							c.Type = "push"
						}
						v := h.add(c)
						h.wait(time.Minute)
						h.set(OutcomeFail, "server")
						h.wait(5 * time.Minute)
						h.set(OutcomeFail, "git")
						if typ == "push" {
							h.push(v, "down")
						} else {
							for range 3 {
								h.apply("git", OutcomeFail)
							}
						}
						h.want("silenced", "Down: server")
						window := func() {
							now := time.Now()
							if _, err := h.OpenWindow(ctx, Window{Name: "w", MonitorIDs: []int64{v.ID}, StartsAt: now, EndsAt: now.Add(20 * time.Minute)}); err != nil {
								t.Fatal(err)
							}
						}
						if mix == "window" {
							window()
							h.wait(time.Minute)
						}
						var err error
						switch how {
						case "degrade":
							h.set(OutcomeDegraded, "server")
							for range 3 {
								h.apply("server", OutcomeDegraded)
							}
						case "detach", "swap":
							cfg, _, _ := h.Snapshot(v.ID)
							cfg.ParentIDs = nil
							if how == "swap" {
								cfg.ParentIDs = []int64{other.ID}
							}
							_, err = h.Update(ctx, cfg)
						}
						if err != nil {
							t.Fatal(err)
						}
						switch mix {
						case "restart":
							h.restart()
						case "restart-late":
							h.wait(50 * time.Second)
							h.restart()
						case "window-late":
							h.wait(50 * time.Second)
							window()
						}
						h.wait(40 * time.Minute)
						got := h.told()
						n := strings.Count(got, "Down: git") + strings.Count(got, "[git.]")
						if n != 1 {
							t.Errorf("%d notices of git: %q", n, got)
						}
						if strings.Contains(got, "came back") {
							t.Errorf("the server did not come back: %q", got)
						}
						if typ != "push" { // its next check may be a day away
							h.apply("git", OutcomeFail)
						}
						h.wait(time.Minute)
						h.want("the next check", "")
						h.set(OutcomeOK, "git")
						if typ == "push" {
							h.push(v, "up")
						} else {
							h.apply("git", OutcomeOK)
						}
						h.wait(time.Minute)
						h.want("git is back", "Recovered: git")
						var open int
						h.DB.QueryRow(fmt.Sprintf(`SELECT count(*) FROM incidents WHERE monitor_id=%d AND ended_at IS NULL`, v.ID)).Scan(&open)
						if open != 0 {
							t.Errorf("%d incidents left open", open)
						}
					})
				})
			}
		}
	}
}
