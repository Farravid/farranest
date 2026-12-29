package uptime

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/notify"
)

func (s *sentNotices) kinds() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, n := range s.all {
		out = append(out, n.Kind+" "+n.Title)
	}
	return strings.Join(out, "|")
}

// A planned window is announced when it opens and when it closes; one that
// Farranest opens around its own action is not.
func TestMaintenanceWindowsAreAnnounced(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	now := time.Now()
	quiet, err := te.OpenWindow(ctx, Window{Name: "Restart of web", StartsAt: now, EndsAt: now.Add(3 * time.Minute), Quiet: true})
	if err != nil {
		t.Fatal(err)
	}
	id, err := te.OpenWindow(ctx, Window{Name: "NAS disks", StartsAt: now.Add(-time.Minute), EndsAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if got := te.sent.kinds(); got != "maintenance.started Maintenance started: NAS disks" {
		t.Fatalf("after opening: %q", got)
	}
	te.CloseWindow(ctx, quiet)
	te.CloseWindow(ctx, id)
	if got := te.sent.kinds(); got != "maintenance.started Maintenance started: NAS disks|maintenance.ended Maintenance ended: NAS disks" {
		t.Fatalf("after closing: %q", got)
	}
}

// After a restart a window already open is not announced again.
func TestRestartDoesNotAnnounceOpenWindows(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	now := time.Now()
	te.OpenWindow(ctx, Window{Name: "NAS disks", StartsAt: now.Add(-time.Minute), EndsAt: now.Add(time.Hour)})
	again := &sentNotices{}
	e2 := &Engine{DB: te.DB, Hub: te.Hub, Notifier: again, Log: te.Log, PublicURL: te.PublicURL, Probe: te.Probe}
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := e2.Start(c); err != nil {
		t.Fatal(err)
	}
	e2.announceWindows(time.Now())
	if got := again.kinds(); got != "" {
		t.Errorf("restart announced %q", got)
	}
}

// A window that starts or ends while Farranest is stopped is announced when
// it is back.
func TestWindowsAnnouncedAfterDowntime(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	now := time.Now()
	nas, err := te.OpenWindow(ctx, Window{Name: "NAS disks", StartsAt: now.Add(-time.Minute), EndsAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	// Farranest stops; meanwhile the NAS window ends and a router window starts.
	if _, err := te.DB.Exec(`UPDATE maintenance SET ends_at=? WHERE id=?`, now.Add(-time.Second).UnixMilli(), nas); err != nil {
		t.Fatal(err)
	}
	if _, err := te.DB.Exec(`INSERT INTO maintenance(name,starts_at,ends_at,created_at) VALUES('Router firmware',?,?,?)`, now.Add(-30*time.Second).UnixMilli(), now.Add(time.Hour).UnixMilli(), now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	again := &sentNotices{}
	e2 := &Engine{DB: te.DB, Hub: te.Hub, Notifier: again, Log: te.Log, PublicURL: te.PublicURL, Probe: te.Probe}
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := e2.Start(c); err != nil {
		t.Fatal(err)
	}
	got := again.kinds()
	if !strings.Contains(got, "Maintenance ended: NAS disks") || !strings.Contains(got, "Maintenance started: Router firmware") || strings.Count(got, "|") != 1 {
		t.Errorf("after the restart: %q", got)
	}
}

// Degraded → down is worse: an acknowledgement of the degraded incident does
// not carry over, and "Down" notifies.
func TestDownAfterAcknowledgedDegradedNotifies(t *testing.T) {
	te := newTestEngine(t)
	id := te.create(t, "db")
	at := time.Now().Add(-time.Hour)
	apply := func(o Outcome) {
		at = at.Add(time.Minute)
		te.Apply(id, Observation{At: at, Outcome: o, Message: "x"})
	}
	apply(OutcomeOK)
	for range 3 {
		apply(OutcomeDegraded)
	}
	if _, err := te.DB.Exec(`UPDATE incidents SET acked_at=1, acked_by='sam', silenced_until=? WHERE monitor_id=? AND ended_at IS NULL`, time.Now().Add(time.Hour).UnixMilli(), id); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		apply(OutcomeFail)
	}
	var down *notify.Notification
	for _, n := range te.sent.about(id) {
		if n.Kind == "down" {
			down = &n
		}
	}
	if down == nil || len(down.AlertIDs) == 0 {
		t.Fatalf("no down notice: %v", kinds(te.sent.about(id)))
	}
	if Muted(context.Background(), te.DB, down.AlertIDs, time.Now()) {
		t.Errorf("the down incident %v inherited the acknowledgement of the degraded one", down.AlertIDs)
	}
}

// A kv that cannot be read announces nothing (it would repeat what was
// announced) and is read again at the next look.
func TestAnnounceWaitsForReadableKV(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	now := time.Now()
	if _, err := te.OpenWindow(ctx, Window{Name: "NAS disks", StartsAt: now.Add(-time.Minute), EndsAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := te.DB.Exec(`ALTER TABLE kv RENAME TO kv_off`); err != nil {
		t.Fatal(err)
	}
	again := &sentNotices{}
	e2 := &Engine{DB: te.DB, Hub: te.Hub, Notifier: again, Log: te.Log, PublicURL: te.PublicURL, Probe: te.Probe}
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := e2.Start(c); err != nil {
		t.Fatal(err)
	}
	e2.announceWindows(time.Now())
	if _, err := te.DB.Exec(`ALTER TABLE kv_off RENAME TO kv`); err != nil {
		t.Fatal(err)
	}
	e2.announceWindows(time.Now())
	if got := again.kinds(); got != "" {
		t.Errorf("announced %q again", got)
	}
}

// A failed kv write is retried at the next look even if nothing changed.
func TestAnnounceRetriesTheWrite(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	now := time.Now()
	block := `CREATE TRIGGER no_announce BEFORE UPDATE ON kv WHEN NEW.key='` + announcedKey + `' BEGIN SELECT RAISE(FAIL,'disk full'); END`
	if _, err := te.DB.Exec(block); err != nil {
		t.Fatal(err)
	}
	if _, err := te.OpenWindow(ctx, Window{Name: "NAS disks", StartsAt: now.Add(-time.Minute), EndsAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	te.DB.Exec(`DROP TRIGGER no_announce`)
	te.announceWindows(time.Now())
	var v string
	te.DB.QueryRow(`SELECT value FROM kv WHERE key=?`, announcedKey).Scan(&v)
	if !strings.Contains(v, "NAS disks") {
		t.Errorf("kv after the retry: %q", v)
	}
}

func TestMaintenanceHourInTheZoneOfSettings(t *testing.T) {
	te := newTestEngine(t)
	loc := time.FixedZone("", 5*3600+1800)
	te.Location = func() *time.Location { return loc }
	now := time.Now()
	end := now.Add(time.Hour)
	te.OpenWindow(context.Background(), Window{Name: "NAS disks", StartsAt: now.Add(-time.Minute), EndsAt: end})
	te.sent.mu.Lock()
	defer te.sent.mu.Unlock()
	if l := te.sent.all; len(l) != 1 || !strings.Contains(l[0].Message, "Until "+end.In(loc).Format("2006-01-02 15:04")) {
		t.Errorf("%+v", l)
	}
}

func TestMuted(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	m := te.create(t, "db")
	now := time.Now()
	ins := func(acked, silenced any) int64 {
		res, err := te.DB.Exec(`INSERT INTO incidents(monitor_id,status,started_at,cause,acked_at,silenced_until) VALUES(?,?,?,?,?,?)`, m, "down", now.UnixMilli(), "x", acked, silenced)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	plain := ins(nil, nil)
	acked := ins(now.UnixMilli(), nil)
	silenced := ins(nil, now.Add(time.Hour).UnixMilli())
	expired := ins(nil, now.Add(-time.Minute).UnixMilli())
	for _, c := range []struct {
		ids  []int64
		want bool
	}{
		{nil, false},
		{[]int64{plain}, false},
		{[]int64{acked}, true},
		{[]int64{silenced}, true},
		{[]int64{expired}, false},
		{[]int64{acked, silenced}, true},
		{[]int64{acked, plain}, false},
	} {
		if got := Muted(ctx, te.DB, c.ids, now); got != c.want {
			t.Errorf("Muted(%v) = %v, want %v", c.ids, got, c.want)
		}
	}
}

// Down → degraded opens a new incident: an acknowledgement or a silence of
// the outage carries over, so the degraded part does not notify again.
func TestDegradedKeepsTheAcknowledgement(t *testing.T) {
	te := newTestEngine(t)
	id := te.create(t, "db")
	at := time.Now().Add(-time.Hour)
	apply := func(o Outcome) {
		at = at.Add(time.Minute)
		te.Apply(id, Observation{At: at, Outcome: o, Message: "x"})
	}
	apply(OutcomeOK)
	for range 3 {
		apply(OutcomeFail)
	}
	until := time.Now().Add(time.Hour).UnixMilli()
	if _, err := te.DB.Exec(`UPDATE incidents SET acked_at=1, acked_by='sam', silenced_until=? WHERE monitor_id=? AND ended_at IS NULL`, until, id); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		apply(OutcomeDegraded)
	}
	var status, by string
	var acked, silenced sql.NullInt64
	if err := te.DB.QueryRow(`SELECT status, acked_at, acked_by, silenced_until FROM incidents WHERE monitor_id=? AND ended_at IS NULL`, id).Scan(&status, &acked, &by, &silenced); err != nil {
		t.Fatal(err)
	}
	if status != "degraded" || acked.Int64 != 1 || by != "sam" || silenced.Int64 != until {
		t.Errorf("open incident %s acked %v by %q silenced %v", status, acked, by, silenced)
	}
}
