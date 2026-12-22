package report

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
)

type fixture struct {
	*Monthly
	got  chan notice
	jobs []fleet.JobView
}

type notice struct{ Title, Message string }

func utc(s string) time.Time {
	t, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		panic(err)
	}
	return t
}

func (f *fixture) at(s string) { f.now = func() time.Time { return utc(s) } }

func (f *fixture) set(t *testing.T, fn func(a *settings.All)) {
	t.Helper()
	if _, err := f.Settings.Update(context.Background(), func(a *settings.All) error { fn(a); return nil }); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) tick(t *testing.T) {
	t.Helper()
	if err := f.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// sent returns the only notice that arrives, or "" when none does.
func (f *fixture) sent() notice {
	select {
	case n := <-f.got:
		return n
	case <-time.After(300 * time.Millisecond):
		return notice{}
	}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, err := secrets.New(secrets.Keys{Seal: [32]byte{1}})
	if err != nil {
		t.Fatal(err)
	}
	set, err := settings.Load(ctx, st, box, "")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{got: make(chan notice, 8)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var n notice
		json.NewDecoder(r.Body).Decode(&n)
		f.got <- n
	}))
	t.Cleanup(srv.Close)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	disp := notify.NewDispatcher(set, outbound.New(), false, log)
	go disp.Run(ctx)
	eng := &uptime.Engine{DB: st.DB, Hub: events.NewHub(), Notifier: disp, Log: log, PublicURL: func() string { return "" },
		Probe: func(context.Context, uptime.Config) uptime.Observation {
			return uptime.Observation{At: time.Now(), Outcome: uptime.OutcomeOK}
		}}
	ectx, stop := context.WithCancel(ctx)
	if err := eng.Start(ectx); err != nil {
		t.Fatal(err)
	}
	stop() // no check loop: the tests write the history
	f.Monthly = &Monthly{Store: st, Engine: eng, Backups: func() []fleet.JobView { return f.jobs }, Settings: set, Notify: disp, Log: log}
	f.set(t, func(a *settings.All) {
		a.General.Timezone = "Etc/UTC"
		a.Notifications.Ntfy = settings.Ntfy{Enabled: true, Server: srv.URL, Topic: "t"}
	})
	return f
}

func (f *fixture) monitor(t *testing.T, name string) int64 {
	t.Helper()
	v, err := f.Engine.Create(context.Background(), uptime.Config{Name: name, Type: "tcp", Target: "192.0.2.1:80"})
	if err != nil {
		t.Fatal(err)
	}
	return v.ID
}

func (f *fixture) hour(t *testing.T, id int64, at string, up, down int) {
	t.Helper()
	if _, err := f.Store.DB.Exec(`INSERT INTO rollups(monitor_id,res,t,n,up_n,degraded_n,down_n,other_n) VALUES(?,3600,?,?,?,0,?,0)`, id, utc(at).UnixMilli(), up+down, up, down); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) incident(t *testing.T, id int64, status, from, to string, suppressedBy any) {
	t.Helper()
	var end any
	if to != "" {
		end = utc(to).UnixMilli()
	}
	if _, err := f.Store.DB.Exec(`INSERT INTO incidents(monitor_id,status,started_at,ended_at,cause,suppressed_by) VALUES(?,?,?,?,'check',?)`, id, status, utc(from).UnixMilli(), end, suppressedBy); err != nil {
		t.Fatal(err)
	}
}

func TestReportText(t *testing.T) {
	f := newFixture(t)
	f.at("2026-12-01 09:00")
	web, db, files := f.monitor(t, "Web"), f.monitor(t, "Database"), f.monitor(t, "Files")
	f.hour(t, web, "2026-11-03 14:00", 9999, 1)
	f.hour(t, db, "2026-11-01 00:00", 45, 5)
	f.hour(t, db, "2026-11-30 23:00", 45, 5)
	f.hour(t, files, "2026-11-03 14:00", 0, 1)
	f.hour(t, files, "2026-11-10 00:00", 99999, 0)
	f.hour(t, files, "2026-10-31 23:00", 0, 60) // October
	f.hour(t, files, "2026-12-01 00:00", 0, 60) // December
	f.incident(t, web, "down", "2026-11-03 14:05", "2026-11-03 14:30", nil)
	f.incident(t, web, "degraded", "2026-11-05 10:00", "2026-11-06 10:00", nil)
	f.incident(t, files, "down", "2026-11-03 14:05", "2026-11-03 14:30", web)
	f.incident(t, db, "down", "2026-10-31 20:00", "2026-11-01 02:00", nil)
	f.incident(t, db, "down", "2026-11-30 23:00", "", nil)
	f.incident(t, db, "down", "2026-10-02 10:00", "2026-10-02 11:00", nil)
	good := &agentproto.JobRun{Start: utc("2026-11-28 03:00").UnixMilli()}
	f.jobs = []fleet.JobView{
		{Title: "Photos", MachineName: "atlas", MachineStatus: "up", Status: uptime.StatusUp, LastOK: good},
		{Title: "Documents", MachineName: "atlas", MachineStatus: "up", Status: uptime.StatusDown, LastOK: good},
		{Title: "Laptop", MachineName: "mercury", MachineStatus: "off", Status: uptime.StatusUp, LastOK: good},
		{Title: "On demand", MachineName: "atlas", MachineStatus: "up", Status: uptime.StatusUp},
	}
	n, err := f.Preview(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := "Monthly report, November 2026: 96.66 %"; n.Title != want {
		t.Errorf("title %q, want %q", n.Title, want)
	}
	want := `Average availability: 96.66 % (monitors: 3)
Database: 90.00 %
Web: 99.99 %
Files: 99.99 %
Data for 1 of 30 days

Outages: 3, 3 h 25 min in total
Database: 2 h, since before this month
Database: 1 h on day 30, 23:00, still down
Web: 25 min on day 3, 14:05

Backups today: 1 of 4 fine
Documents (atlas): not working, last good copy 2026-11-28
Laptop (mercury): the machine is not reporting, last good copy 2026-11-28
On demand (atlas): state unknown, no good copy yet`
	if n.Message != want {
		t.Errorf("got\n%s\n\nwant\n%s", n.Message, want)
	}

	f.set(t, func(a *settings.All) { a.General.Language = "es" })
	n, _ = f.Preview(context.Background())
	for _, s := range []string{"Disponibilidad media: 96,66 % (monitores: 3)", "Caídas: 3, 3 h 25 min en total", "Web: 25 min el día 3, 14:05", "Database: 1 h el día 30, 23:00, sigue caído", "Copias hoy: 1 de 4 bien", "Documents (atlas): no funciona, última copia buena 2026-11-28"} { // spanish:ok, the text a Spanish install sends
		if !strings.Contains(n.Title+"\n"+n.Message, s) {
			t.Errorf("missing %q in\n%s\n%s", s, n.Title, n.Message)
		}
	}
	if n.Title != "Informe mensual, noviembre de 2026: 96,66 %" { // spanish:ok, the text a Spanish install sends
		t.Errorf("title %q", n.Title)
	}
}

func TestReportNamesFiveAndCountsTheRest(t *testing.T) {
	f := newFixture(t)
	f.at("2026-12-01 09:00")
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		f.hour(t, f.monitor(t, "svc-"+n), "2026-11-03 14:00", 99999, 1)
	}
	n, err := f.Preview(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(n.Message, "svc-e: 99.99 %\nAnd 2 more.") || strings.Contains(n.Message, "svc-f") {
		t.Errorf("got\n%s", n.Message)
	}
}

func TestPreviewOfANewInstallUsesTheMonthInCourse(t *testing.T) {
	f := newFixture(t)
	f.at("2026-12-10 12:00")
	f.hour(t, f.monitor(t, "Web"), "2026-12-09 14:00", 60, 0)
	n, err := f.Preview(context.Background())
	if err != nil || n.Title != "Monthly report, December 2026: 100 %" {
		t.Fatalf("%q %v", n.Title, err)
	}
}

func TestSentOncePerMonth(t *testing.T) {
	f := newFixture(t)
	f.at("2026-12-20 12:00")
	f.tick(t) // off: November is not owed
	f.set(t, func(a *settings.All) { a.Notifications.MonthlyReport = true })
	f.tick(t)
	if n := f.sent(); n.Title != "" {
		t.Fatalf("sent %q on enabling", n.Title)
	}
	f.at("2027-01-01 08:55")
	f.tick(t)
	if n := f.sent(); n.Title != "" {
		t.Fatalf("sent %q before its hour", n.Title)
	}
	// The hub was off on the 1st; then it restarts twice.
	f.at("2027-01-03 18:00")
	f.tick(t)
	if n := f.sent(); !strings.HasPrefix(n.Title, "Monthly report, December 2026") {
		t.Fatalf("sent %q", n.Title)
	}
	restarted := *f.Monthly
	for _, at := range []string{"2027-01-03 18:01", "2027-01-31 23:59"} {
		restarted.now = func() time.Time { return utc(at) }
		if err := restarted.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.sent(); n.Title != "" {
		t.Fatalf("sent again: %q", n.Title)
	}
	f.at("2027-02-01 09:00")
	f.tick(t)
	if n := f.sent(); !strings.HasPrefix(n.Title, "Monthly report, January 2027") {
		t.Fatalf("next month: %q", n.Title)
	}
}

func TestWaitsForQuietHoursAndForAChannel(t *testing.T) {
	f := newFixture(t)
	f.set(t, func(a *settings.All) {
		a.Notifications.MonthlyReport = true
		a.Notifications.Quiet = settings.QuietHours{Enabled: true, From: "22:00", To: "10:00"}
		a.Notifications.Ntfy.MinSeverity = "warning"
	})
	f.at("2026-11-15 12:00")
	f.tick(t)
	f.at("2026-12-01 10:00")
	f.tick(t)
	if n := f.sent(); n.Title != "" {
		t.Fatalf("sent %q to a channel that asks for warnings", n.Title)
	}
	f.set(t, func(a *settings.All) { a.Notifications.Ntfy.MinSeverity = "" })
	f.at("2026-12-02 09:30")
	f.tick(t)
	if n := f.sent(); n.Title != "" {
		t.Fatalf("sent %q in quiet hours", n.Title)
	}
	f.at("2026-12-02 10:00")
	f.tick(t)
	if n := f.sent(); !strings.HasPrefix(n.Title, "Monthly report, November 2026") || !strings.Contains(n.Message, "No backups are watched") {
		t.Fatalf("after quiet hours: %+v", n)
	}
}

// Each row is the outages of one night, seen by the report of that month.
func TestOutagesNobodyElseExplains(t *testing.T) {
	const none = "No outages"
	for _, c := range []struct {
		name  string
		setup func(f *fixture, router, web int64)
		want  string
	}{
		{"back with its parent", func(f *fixture, router, web int64) {
			f.incident(t, router, "down", "2026-11-03 14:00", "2026-11-03 14:30", nil)
			f.incident(t, web, "down", "2026-11-03 13:59", "2026-11-03 14:31", router)
		}, "Outages: 1, 30 min in total\nRouter: 30 min on day 3, 14:00"},
		{"still down after its parent came back", func(f *fixture, router, web int64) {
			f.incident(t, router, "down", "2026-11-03 14:00", "2026-11-03 14:30", nil)
			f.incident(t, web, "down", "2026-11-03 14:01", "2026-11-03 16:30", router)
		}, "Outages: 2, 2 h 30 min in total\nWeb: 2 h on day 3, 14:30\nRouter: 30 min on day 3, 14:00"},
		{"its parent is archived", func(f *fixture, router, web int64) {
			if _, err := f.Engine.SetArchived(context.Background(), router, true); err != nil {
				t.Fatal(err)
			}
			f.incident(t, router, "down", "2026-11-03 14:00", "2026-11-03 14:30", nil)
			f.incident(t, web, "down", "2026-11-03 14:01", "2026-11-03 14:31", router)
		}, "Outages: 1, 30 min in total\nWeb: 30 min on day 3, 14:01"},
		{"its parent came back after the month ended", func(f *fixture, router, web int64) {
			f.hour(t, router, "2026-11-30 23:00", 60, 60)
			f.hour(t, web, "2026-11-30 23:00", 60, 60)
			f.incident(t, router, "down", "2026-11-30 22:00", "2026-12-01 02:00", nil)
			f.incident(t, web, "down", "2026-11-30 22:01", "2026-12-01 08:00", router)
		}, "Outages: 1, 2 h in total\nRouter: 2 h on day 30, 22:00"},
		{"in maintenance all along", func(f *fixture, router, web int64) {
			f.incident(t, web, "down", "2026-11-20 02:00", "2026-11-20 04:00", nil)
		}, none},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.at("2026-12-01 09:00")
			router, web := f.monitor(t, "Router"), f.monitor(t, "Web")
			for _, h := range []string{"14:00", "15:00", "16:00"} {
				f.hour(t, router, "2026-11-03 "+h, 30, 30)
				f.hour(t, web, "2026-11-03 "+h, 30, 30)
			}
			f.hour(t, web, "2026-11-20 02:00", 60, 0)
			c.setup(f, router, web)
			n, err := f.Preview(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if parts := strings.Split(n.Message, "\n\n"); parts[1] != c.want {
				t.Errorf("got\n%s\n\nwant\n%s", parts[1], c.want)
			}
		})
	}
}

func TestReportSaysWhatItDoesNotKnow(t *testing.T) {
	f := newFixture(t)
	f.at("2036-12-01 09:00") // the monitors exist since today
	web := f.monitor(t, "Web")
	f.monitor(t, "Idle")
	for h := range 3 * 24 {
		f.hour(t, web, utc("2036-11-05 00:00").Add(time.Duration(h)*time.Hour).Format("2006-01-02 15:04"), 60, 0)
	}
	n, err := f.Preview(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(n.Message, "(monitors: 1)\nWithout data: 1\nData for 3 of 30 days\n") {
		t.Errorf("got\n%s", n.Message)
	}
	for h := range 30*24 - 23 {
		at := utc("2036-11-01 00:00").Add(time.Duration(h) * time.Hour)
		f.Store.DB.Exec(`INSERT OR IGNORE INTO rollups(monitor_id,res,t,n,up_n,degraded_n,down_n,other_n) VALUES(?,3600,?,60,60,0,0,0)`, web, at.UnixMilli())
	}
	if n, _ = f.Preview(context.Background()); strings.Contains(n.Message, "Data for") {
		t.Errorf("less than a day is missing:\n%s", n.Message)
	}
}

func TestClockAheadDoesNotSilenceTheReport(t *testing.T) {
	f := newFixture(t)
	f.at("2031-05-10 12:00") // wrong clock
	f.tick(t)
	f.set(t, func(a *settings.All) { a.Notifications.MonthlyReport = true })
	f.at("2026-12-10 12:00")
	f.tick(t)
	if n := f.sent(); n.Title != "" {
		t.Fatalf("sent %q when the clock was put right", n.Title)
	}
	f.at("2027-01-01 09:00")
	f.tick(t)
	if n := f.sent(); !strings.HasPrefix(n.Title, "Monthly report, December 2026") {
		t.Fatalf("sent %q", n.Title)
	}
}

func TestClockBehindDoesNotRepeatTheReport(t *testing.T) {
	f := newFixture(t)
	f.set(t, func(a *settings.All) { a.Notifications.MonthlyReport = true })
	f.at("2026-10-15 12:00")
	f.tick(t)
	f.at("2026-11-01 09:00")
	f.tick(t)
	if n := f.sent(); !strings.HasPrefix(n.Title, "Monthly report, October 2026") {
		t.Fatalf("sent %q", n.Title)
	}
	f.at("2023-01-01 00:20") // no battery and no network yet
	f.tick(t)
	f.at("2026-11-15 12:00")
	f.tick(t)
	if n := f.sent(); n.Title != "" {
		t.Fatalf("sent again: %q", n.Title)
	}
	f.at("2026-12-01 09:00")
	f.tick(t)
	if n := f.sent(); !strings.HasPrefix(n.Title, "Monthly report, November 2026") {
		t.Fatalf("next month: %q", n.Title)
	}
}

// Summer time ends in New York on 1 November 2026: 09:00 is ten hours after midnight.
func TestSendsAtNineOnTheDayTheClockChanges(t *testing.T) {
	f := newFixture(t)
	f.set(t, func(a *settings.All) {
		a.General.Timezone = "America/New_York"
		a.Notifications.MonthlyReport = true
	})
	f.at("2026-10-15 12:00")
	f.tick(t)
	f.at("2026-11-01 13:30") // 08:30
	f.tick(t)
	if n := f.sent(); n.Title != "" {
		t.Fatalf("sent %q at 08:30", n.Title)
	}
	f.at("2026-11-01 14:00")
	f.tick(t)
	if n := f.sent(); !strings.HasPrefix(n.Title, "Monthly report, October 2026") {
		t.Fatalf("sent %q", n.Title)
	}
}
