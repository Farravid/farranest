package uptime

import (
	"context"
	"net"
	"os"
	"regexp"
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

// routed is the self check of a network whose gateway answers pings or not.
func routed(answers *bool) *SelfCheck {
	return &SelfCheck{gateway: func() net.IP { return net.IPv4(192, 0, 2, 1) },
		ping: func(context.Context, string) netcheck.Outcome {
			if *answers {
				return netcheck.OK
			}
			return netcheck.Fail
		}}
}

func TestOutageBehindAGatewayThatDropsPings(t *testing.T) {
	inHouse(t, func(h *house) {
		answers := false
		h.Self = routed(&answers)
		h.Probe = func(context.Context, Config) Observation {
			return Observation{At: time.Now(), Outcome: OutcomeFail, NetError: true, Message: "Connection refused"}
		}
		v := h.add(Config{Name: "web"})
		h.wait(10 * time.Minute)
		h.want("a gateway that never answers", "Down: web")
		if s := h.status(v); s != StatusDown {
			t.Fatalf("status %s", s)
		}
	})
}

func TestGatewayThatAnsweredTellsAnOutageOfTheNetwork(t *testing.T) {
	ctx, answers := context.Background(), true
	s := routed(&answers)
	s.Learn(ctx)
	answers = false
	if s.OK(ctx) {
		t.Fatal("the gateway answered at start and not now: the network is down")
	}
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
