package uptime

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/store"
)

// house runs engines with their real loops in a synctest bubble, so a day of
// waiting takes no time. What fails is set by name.
type house struct {
	*Engine
	t    *testing.T
	st   *store.Store
	sent *sentNotices
	stop context.CancelFunc
	// Used by the next start: the engine reads them from its loops.
	self  *SelfCheck
	probe Prober

	mu     sync.Mutex
	out    map[string]Outcome // OutcomeOK when unset
	probes []time.Time
}

func inHouse(t *testing.T, f func(h *house)) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		// SQLite waits for another connection's write with a real sleep while the
		// engine's lock is held, and in a bubble that never ends.
		st.DB.SetMaxOpenConns(1)
		h := &house{t: t, st: st, sent: &sentNotices{}, out: map[string]Outcome{}}
		h.start()
		defer func() {
			h.stop()
			synctest.Wait()
			st.Close()
		}()
		f(h)
	})
}

func (h *house) start() {
	h.Engine = &Engine{DB: h.st.DB, Hub: events.NewHub(), Notifier: h.sent, Self: h.self, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		PublicURL: func() string { return "" },
		Probe: func(_ context.Context, cfg Config) Observation {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.probes = append(h.probes, time.Now())
			o := h.out[cfg.Name]
			if o == "" {
				o = OutcomeOK
			}
			return Observation{At: time.Now(), Outcome: o, Message: "x"}
		}}
	if h.probe != nil {
		h.Probe = h.probe
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.stop = cancel
	if err := h.Start(ctx); err != nil {
		h.t.Fatal(err)
	}
}

func (h *house) restart() {
	h.stop()
	synctest.Wait()
	h.start()
}

func (h *house) set(o Outcome, names ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, n := range names {
		h.out[n] = o
	}
}

func (h *house) add(cfg Config) View {
	h.t.Helper()
	cfg.Notify = true
	if cfg.Type == "" {
		cfg.Type, cfg.Target = "tcp", cfg.Name+".invalid:80"
	}
	v, err := h.Create(context.Background(), cfg)
	if err != nil {
		h.t.Fatal(err)
	}
	return v
}

func (h *house) wait(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// told is the notices since the last call, without those of the windows.
func (h *house) told() string {
	h.sent.mu.Lock()
	defer h.sent.mu.Unlock()
	var out []string
	for _, n := range h.sent.all {
		if strings.HasPrefix(n.Kind, "maintenance.") {
			continue
		}
		s := n.Title
		if n.Kind == "dependency" {
			s += " [" + n.Message[strings.LastIndex(n.Message, ": ")+2:] + "]"
		}
		out = append(out, s)
	}
	h.sent.all = nil
	return strings.Join(out, "|")
}

func (h *house) want(when, want string) {
	h.t.Helper()
	if got := h.told(); got != want {
		h.t.Fatalf("%s: notices %q, want %q", when, got, want)
	}
}

// serverDown has a server and its apps confirmed down, the apps in silence.
func (h *house) serverDown(interval int, apps ...string) {
	h.t.Helper()
	srv := h.add(Config{Name: "server"})
	for _, a := range apps {
		h.add(Config{Name: a, Interval: interval, ParentIDs: []int64{srv.ID}})
	}
	h.wait(time.Minute)
	h.set(OutcomeFail, "server")
	h.wait(5 * time.Minute)
	h.set(OutcomeFail, apps...)
	h.wait(time.Duration(interval)*time.Second + 5*time.Minute)
	if got := h.told(); !strings.HasPrefix(got, "Down: server") || strings.Contains(got, "|") {
		h.t.Fatalf("server down: %q", got)
	}
}

// The apps of a server that comes back need a moment to start: nobody is told
// they are "still down" when they are only starting.
func TestAppsThatReturnAfterTheirServerAreQuiet(t *testing.T) {
	inHouse(t, func(h *house) {
		h.serverDown(60, "git", "wiki")
		h.set(OutcomeOK, "server")
		h.wait(65 * time.Second)
		h.set(OutcomeOK, "git", "wiki")
		h.wait(10 * time.Minute)
		h.want("all back", "Recovered: server")
	})
}

func TestAppsStillDownAfterTheirServerGetOneNotice(t *testing.T) {
	inHouse(t, func(h *house) {
		h.serverDown(60, "git", "news", "wiki")
		h.set(OutcomeOK, "server", "news")
		h.wait(10 * time.Minute)
		h.want("two still down", "Recovered: server|Still down after server came back [git, wiki.]")
		h.set(OutcomeOK, "git", "wiki")
		h.wait(5 * time.Minute)
		if got := h.told(); strings.Count(got, "Recovered: ") != 2 {
			h.t.Fatalf("recoveries: %q", got)
		}
	})
}

// The wait after the server's return never loses the notice of an app that
// stays down.
func TestStillDownNoticeIsNotLost(t *testing.T) {
	const want = "Still down after server came back [git.]"
	back := func(h *house) {
		h.set(OutcomeOK, "server")
		for h.told() == "" {
			h.wait(time.Second)
		}
		h.wait(20 * time.Second)
	}
	t.Run("restart", func(t *testing.T) {
		inHouse(t, func(h *house) {
			h.serverDown(60, "git")
			back(h)
			h.restart()
			h.wait(5 * time.Minute)
			h.want("after the restart", want)
		})
	})
	for _, interval := range []int{60, 86400} {
		t.Run("maintenance, every "+itoa(interval)+" s", func(t *testing.T) {
			inHouse(t, func(h *house) {
				h.serverDown(interval, "git")
				back(h)
				now := time.Now()
				if _, err := h.OpenWindow(context.Background(), Window{Name: "disks", StartsAt: now, EndsAt: now.Add(time.Hour)}); err != nil {
					h.t.Fatal(err)
				}
				h.wait(59 * time.Minute)
				h.want("inside the window", "")
				h.wait(5 * time.Minute)
				h.want("after the window", want)
			})
		})
	}
	t.Run("checked once a day", func(t *testing.T) {
		inHouse(t, func(h *house) {
			h.serverDown(86400, "git")
			back(h)
			h.wait(3 * time.Minute)
			h.want("minutes later", want)
		})
	})
	t.Run("checked once a day, slow to start", func(t *testing.T) {
		inHouse(t, func(h *house) {
			h.serverDown(86400, "git")
			back(h)
			h.set(OutcomeOK, "git")
			h.wait(3 * time.Minute)
			h.want("minutes later", "")
		})
	})
	t.Run("checks that cannot tell", func(t *testing.T) {
		inHouse(t, func(h *house) {
			h.serverDown(60, "git")
			h.set(OutcomeInconclusive, "git")
			back(h)
			h.wait(10 * time.Minute)
			h.want("while they cannot tell", "")
			h.set(OutcomeFail, "git")
			h.wait(3 * time.Minute)
			h.want("once they can", want)
		})
	})
	t.Run("the server is deleted", func(t *testing.T) {
		inHouse(t, func(h *house) {
			h.serverDown(60, "git")
			back(h)
			for _, v := range h.Views() {
				if v.Name == "server" {
					if _, err := h.DeleteDetaching(context.Background(), v.ID); err != nil {
						h.t.Fatal(err)
					}
				}
			}
			h.wait(5 * time.Minute)
			h.want("without its server", "Down: git")
		})
	})
	t.Run("the job said it failed", func(t *testing.T) {
		inHouse(t, func(h *house) {
			srv := h.add(Config{Name: "server"})
			job := h.add(Config{Name: "copy", Type: "push", Interval: 86400, Retries: 1, ParentIDs: []int64{srv.ID}})
			h.wait(time.Minute)
			h.set(OutcomeFail, "server")
			h.wait(5 * time.Minute)
			token := job.PushURL[strings.LastIndex(job.PushURL, "/")+1:]
			if err := h.Push(token, "down", "no space", nil); err != nil {
				h.t.Fatal(err)
			}
			h.told()
			back(h)
			h.wait(3 * time.Minute)
			h.want("minutes later", "Still down after server came back [copy.]")
		})
	})
}

// An app with two parents stays quiet until both are back.
func TestAppWaitsForItsOtherParent(t *testing.T) {
	inHouse(t, func(h *house) {
		a, b := h.add(Config{Name: "server"}), h.add(Config{Name: "router"})
		h.add(Config{Name: "git", ParentIDs: []int64{a.ID, b.ID}})
		h.wait(time.Minute)
		h.set(OutcomeFail, "server", "router")
		h.wait(5 * time.Minute)
		h.set(OutcomeFail, "git")
		h.wait(5 * time.Minute)
		h.told()
		h.set(OutcomeOK, "server")
		h.wait(10 * time.Minute)
		h.want("one parent back", "Recovered: server")
		h.set(OutcomeOK, "router")
		h.wait(10 * time.Minute)
		h.want("both back", "Recovered: router|Still down after router came back [git.]")
	})
}

func (h *house) push(v View, status string) {
	h.t.Helper()
	if err := h.Push(v.PushURL[strings.LastIndex(v.PushURL, "/")+1:], status, "", nil); err != nil {
		h.t.Fatal(err)
	}
	synctest.Wait()
}

func (h *house) status(v View) Status {
	got, _ := h.View(v.ID)
	return got.Status
}

// until sleeps to the next time the clock says hh:mm.
func (h *house) until(hh, mm int) {
	now := time.Now()
	at := time.Date(now.Year(), now.Month(), now.Day(), hh, mm, 0, 0, now.Location())
	if !at.After(now) {
		at = at.AddDate(0, 0, 1)
	}
	h.wait(at.Sub(now))
}

func (h *house) nightly(from, to int) {
	h.t.Helper()
	now := time.Now()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if _, err := h.OpenWindow(context.Background(), Window{Name: "night", Recurrence: "daily",
		StartsAt: day.Add(time.Duration(from) * time.Hour), EndsAt: day.Add(time.Duration(to) * time.Hour)}); err != nil {
		h.t.Fatal(err)
	}
}

// A daily copy that stops arriving inside a daily window is due again inside
// the next one: the notice has to go out when the window closes.
func TestDailyJobMissedInsideADailyWindow(t *testing.T) {
	inHouse(t, func(h *house) {
		h.nightly(3, 5)
		job := h.add(Config{Name: "copy", Type: "push", Interval: 86400, Grace: 300, Retries: 1})
		h.until(3, 30)
		h.push(job, "up")
		h.until(5, 2)
		if s := h.status(job); s != StatusUp {
			h.t.Fatalf("after a window with a good signal: %s", s)
		}
		h.until(4, 59)
		h.want("inside the window", "")
		h.until(5, 2)
		h.want("after the window", "Down: copy")
		if s := h.status(job); s != StatusDown {
			h.t.Fatalf("after the window: %s", s)
		}
		h.wait(4 * 24 * time.Hour)
		h.want("days later", "")
	})
}

// A job that says it failed inside a window has nothing overdue when the
// window closes, and is still news then.
func TestJobThatFailedInsideAWindow(t *testing.T) {
	inHouse(t, func(h *house) {
		h.nightly(3, 5)
		job := h.add(Config{Name: "copy", Type: "push", Interval: 86400, Grace: 300, Retries: 1})
		h.until(3, 30)
		h.push(job, "down")
		h.until(5, 2)
		h.want("after the window", "Down: copy")
		h.push(job, "up")
		h.want("fixed", "Recovered: copy")
	})
}

// A monitor whose check cannot tell when the window closes is asked again at
// its own pace, not every half minute.
func TestWindowCloseWakesOnce(t *testing.T) {
	inHouse(t, func(h *house) {
		v := h.add(Config{Name: "app", Interval: 86400, RetryInterval: 3600, Retries: 1})
		now := time.Now()
		if _, err := h.OpenWindow(context.Background(), Window{Name: "disks", StartsAt: now, EndsAt: now.Add(time.Hour)}); err != nil {
			h.t.Fatal(err)
		}
		h.set(OutcomeFail, "app")
		h.wait(time.Minute)
		h.set(OutcomeInconclusive, "app")
		h.wait(90 * time.Minute)
		h.mu.Lock()
		n := len(h.probes)
		h.mu.Unlock()
		if n != 2 || h.status(v) != StatusMaintenance {
			h.t.Fatalf("%d checks, status %s", n, h.status(v))
		}
		h.set(OutcomeFail, "app")
		h.wait(time.Hour)
		h.want("once it can tell", "Down: app")
	})
}

// The close of a window does not check every monitor at the same instant.
func TestWindowCloseSpreadsTheChecks(t *testing.T) {
	for _, byHand := range []bool{false, true} {
		inHouse(t, func(h *house) {
			for i := range 100 {
				h.add(Config{Name: "app" + itoa(i), Interval: 86400})
			}
			h.wait(time.Minute)
			now := time.Now()
			id, err := h.OpenWindow(context.Background(), Window{Name: "disks", StartsAt: now, EndsAt: now.Add(time.Hour)})
			if err != nil {
				h.t.Fatal(err)
			}
			h.mu.Lock()
			h.probes = nil
			h.mu.Unlock()
			if byHand {
				h.CloseWindow(context.Background(), id)
			}
			h.wait(2 * time.Hour)
			h.mu.Lock()
			defer h.mu.Unlock()
			at := map[int64]int{}
			for _, p := range h.probes {
				at[p.Unix()]++
			}
			for s, n := range at {
				if n > 25 {
					h.t.Errorf("by hand %v: %d checks in second %d", byHand, n, s)
				}
			}
			if len(h.probes) != 100 {
				h.t.Errorf("by hand %v: %d checks, want one for each of the 100", byHand, len(h.probes))
			}
		})
	}
}

// The wait of a push monitor starts at its last signal, or when it is resumed
// if that is later. A restart keeps it, and so does an edit.
func TestPushWaitIsKept(t *testing.T) {
	daily := Config{Name: "copy", Type: "push", Interval: 86400, Grace: 300, Retries: 1}
	t.Run("resumed, then a restart", func(t *testing.T) {
		inHouse(t, func(h *house) {
			job := h.add(daily)
			h.push(job, "up")
			h.SetPaused(context.Background(), job.ID, true)
			h.wait(7 * 24 * time.Hour)
			h.SetPaused(context.Background(), job.ID, false)
			h.wait(time.Hour)
			h.restart()
			h.wait(22 * time.Hour)
			h.want("before a day is over", "")
			h.wait(2 * time.Hour)
			h.want("a day after it was resumed", "Down: copy")
		})
	})
	t.Run("renamed", func(t *testing.T) {
		inHouse(t, func(h *house) {
			job := h.add(daily)
			h.push(job, "up")
			h.wait(20 * time.Hour)
			cfg := job.Config
			cfg.Name = "nightly copy"
			if _, err := h.Update(context.Background(), cfg); err != nil {
				h.t.Fatal(err)
			}
			h.wait(5 * time.Hour)
			h.want("a day after its signal", "Down: nightly copy")
		})
	})
	t.Run("renamed before its first signal", func(t *testing.T) {
		inHouse(t, func(h *house) {
			job := h.add(daily)
			h.wait(20 * time.Hour)
			cfg := job.Config
			cfg.Name = "nightly copy"
			if _, err := h.Update(context.Background(), cfg); err != nil {
				h.t.Fatal(err)
			}
			h.restart()
			h.wait(5 * time.Hour)
			h.want("a day after it was created", "Down: nightly copy")
		})
	})
	t.Run("its job said it failed, then a restart", func(t *testing.T) {
		inHouse(t, func(h *house) {
			job := h.add(daily)
			h.wait(20 * time.Hour)
			h.push(job, "down")
			h.told()
			h.restart()
			h.wait(20 * time.Hour)
			if got, _ := h.View(job.ID); got.LastMessage != "The service reports a failure" {
				h.t.Fatalf("taken for overdue: %q", got.LastMessage)
			}
		})
	})
	// Saved by a version that did not keep the wait: from the last check if it
	// was up.
	t.Run("state from before", func(t *testing.T) {
		inHouse(t, func(h *house) {
			job := h.add(daily)
			h.wait(30 * 24 * time.Hour)
			h.push(job, "up")
			h.told()
			if _, err := h.DB.Exec(`UPDATE monitors SET state=json_remove(state,'$.lastPush','$.pushFrom') WHERE id=?`, job.ID); err != nil {
				h.t.Fatal(err)
			}
			h.restart()
			h.wait(23 * time.Hour)
			h.want("within the day", "")
			h.wait(2 * time.Hour)
			h.want("a day later", "Down: copy")
		})
	})
}

// A job that says it failed is telling what happened: with the defaults, one
// such signal is enough.
func TestJobThatFailedAlertsWithTheDefaults(t *testing.T) {
	inHouse(t, func(h *house) {
		job := h.add(Config{Name: "copy", Type: "push", Interval: 86400})
		h.push(job, "down")
		h.want("one failed copy", "Down: copy")
	})
}

// An update reads whether the app came back while its window holds the notices.
func TestRealStatusInsideAWindow(t *testing.T) {
	inHouse(t, func(h *house) {
		id := h.add(Config{Name: "app", Interval: 60}).ID
		h.wait(2 * time.Minute)
		win, err := h.OpenWindow(context.Background(), Window{Name: "w", MonitorIDs: []int64{id}, StartsAt: time.Now(), EndsAt: time.Now().Add(time.Hour), Quiet: true})
		if err != nil {
			t.Fatal(err)
		}
		h.set(OutcomeFail, "app")
		h.wait(10 * time.Minute)
		if v, _ := h.View(id); v.Status != StatusMaintenance {
			t.Fatalf("view: %s", v.Status)
		}
		if st, ok := h.RealStatus(id); !ok || st != StatusDown {
			t.Fatalf("real status: %s", st)
		}
		h.want("inside the window", "")
		if _, err := h.CloseWindow(context.Background(), win); err != nil {
			t.Fatal(err)
		}
		h.wait(2 * time.Minute)
		if h.told() == "" {
			t.Fatal("still down when the window closes: nobody was told")
		}
	})
}

// A check by hand that fails is confirmed at the pace of the retries, also
// when the monitor looks once an hour. Pressing it several times is no faster.
func TestCheckNowIsConfirmedBeforeTheInterval(t *testing.T) {
	inHouse(t, func(h *house) {
		id := h.add(Config{Name: "app", Interval: 3600, RetryInterval: 20, Retries: 3}).ID
		h.wait(time.Minute)
		h.set(OutcomeFail, "app")
		h.mu.Lock()
		h.probes = nil
		h.mu.Unlock()
		for range 3 {
			if _, err := h.CheckNow(context.Background(), id); err != nil {
				t.Fatal(err)
			}
			h.wait(time.Second)
		}
		h.wait(30 * time.Second)
		if st, _ := h.RealStatus(id); st != StatusUp {
			t.Fatalf("%s after two failures", st)
		}
		h.wait(5 * time.Minute)
		h.want("minutes after the check", "Down: app")
		h.mu.Lock()
		n := len(h.probes)
		h.mu.Unlock()
		if n != 5 {
			t.Errorf("%d checks, want 3 by hand and 2 retries", n)
		}
	})
}

// An update that is undone: its monitor was down inside the window, and only
// alerts if the previous version did not start before the window ended.
func TestDownInsideAWindowThatEnds(t *testing.T) {
	for _, back := range []bool{true, false} {
		inHouse(t, func(h *house) {
			id := h.add(Config{Name: "app", Interval: 3600, RetryInterval: 20}).ID
			h.wait(time.Minute)
			if _, err := h.OpenWindow(context.Background(), Window{Name: "w", MonitorIDs: []int64{id}, StartsAt: time.Now(), EndsAt: time.Now().Add(10 * time.Minute), Quiet: true}); err != nil {
				t.Fatal(err)
			}
			h.set(OutcomeFail, "app")
			h.CheckNow(context.Background(), id)
			h.wait(5 * time.Minute)
			if st, _ := h.RealStatus(id); st != StatusDown {
				t.Fatalf("real status: %s", st)
			}
			want := "Down: app"
			if back {
				h.set(OutcomeOK, "app")
				want = ""
			}
			h.wait(7 * time.Minute)
			h.want("after the window", want)
		})
	}
}
