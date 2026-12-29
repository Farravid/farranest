package network

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

func (e *env) watch(t *testing.T, mac string) {
	t.Helper()
	on := true
	if _, err := e.svc.Patch(e.ctx, mac, Patch{Watch: &on}, "sam"); err != nil {
		t.Fatal(err)
	}
}

func kinds(e *env) []string {
	var out []string
	for _, n := range e.rec.all() {
		out = append(out, n.Kind)
	}
	return out
}

// scanFor sweeps with only ds every 5 minutes until mins minutes have passed.
func (e *env) scanFor(t *testing.T, mins int, ds ...agentproto.ScanDevice) {
	t.Helper()
	for end := e.now.Add(time.Duration(mins) * time.Minute); e.now.Before(end); {
		e.scan(t, ds...)
	}
}

func TestPresenceGracePeriodThenBack(t *testing.T) {
	e := newEnv(t)
	a, b, c := dev("aa:00:00:00:00:01", "192.0.2.10", false), dev("aa:00:00:00:00:02", "192.0.2.11", false), dev("aa:00:00:00:00:03", "192.0.2.12", false)
	e.scan(t, a, b, c)
	e.watch(t, b.MAC)
	lastSeen := e.now.Add(-5 * time.Minute)

	// b and c (unwatched) leave. After two missed sweeps b is away, counted from when it was last seen.
	e.scan(t, a)
	e.scan(t, a)
	d := e.get(t, b.MAC)
	if d.AwaySince == nil || !d.AwaySince.Equal(lastSeen) || d.Online {
		t.Fatalf("away since its last sighting: %+v", d.AwaySince)
	}
	if n := len(e.rec.all()); n != 0 {
		t.Fatalf("inside the 30 min grace: no alert, got %v", kinds(e))
	}
	e.scanFor(t, 25, a)
	got := e.rec.all()
	if len(got) != 1 || got[0].Kind != "device_away" || got[0].Event != "device.away" || got[0].Webhook == nil {
		t.Fatalf("one away alert once the grace is over (unwatched c stays silent), got %v", kinds(e))
	}
	if got[0].Title != "'aa:00:00:00:00:02' left the network" {
		t.Fatalf("title %q", got[0].Title)
	}
	e.scanFor(t, 60, a)
	if len(e.rec.all()) != 1 {
		t.Fatalf("the absence alerts once, got %v", kinds(e))
	}

	e.scan(t, a, b, c)
	got = e.rec.all()
	if len(got) != 2 || got[1].Kind != "device_back" || got[1].Event != "device.back" {
		t.Fatalf("back alert, got %v", kinds(e))
	}
	var body map[string]any
	json.Unmarshal(got[1].Webhook.Body, &body)
	if body["event"] != "device.back" || body["awaySeconds"].(float64) < 90*60 {
		t.Fatalf("webhook: %s", got[1].Webhook.Body)
	}
	if d := e.get(t, b.MAC); d.AwaySince != nil {
		t.Fatal("back means not away")
	}

	// A short absence, inside the grace, alerts neither way.
	e.scan(t, a)
	e.scan(t, a)
	e.scan(t, a, b)
	if len(e.rec.all()) != 2 {
		t.Fatalf("short absence: no alerts, got %v", kinds(e))
	}
}

func TestPresenceMutedAndAlreadyAwayWhenWatched(t *testing.T) {
	e := newEnv(t)
	a, b := dev("aa:00:00:00:00:01", "192.0.2.10", false), dev("aa:00:00:00:00:02", "192.0.2.11", false)
	e.scan(t, a, b)
	e.scanFor(t, 60, a)
	// Watching a device that has been gone an hour does not alert about that hour…
	e.watch(t, b.MAC)
	e.scan(t, a)
	if len(e.rec.all()) != 0 {
		t.Fatalf("no alert for an absence that started before watching, got %v", kinds(e))
	}
	// …but its return is news.
	e.scan(t, a, b)
	if k := kinds(e); len(k) != 1 || k[0] != "device_back" {
		t.Fatalf("back alert, got %v", k)
	}
	muted := true
	e.svc.Patch(e.ctx, b.MAC, Patch{Muted: &muted}, "sam")
	e.scanFor(t, 60, a)
	e.scan(t, a, b)
	if len(e.rec.all()) != 1 {
		t.Fatalf("a muted device never alerts, got %v", kinds(e))
	}
}

func TestPresenceWaitsForMaintenance(t *testing.T) {
	e := newEnv(t)
	maint := true
	e.svc.InMaintenance = func(time.Time) bool { return maint }
	a, b := dev("aa:00:00:00:00:01", "192.0.2.10", false), dev("aa:00:00:00:00:02", "192.0.2.11", false)
	e.scan(t, a, b)
	e.watch(t, b.MAC)
	e.scanFor(t, 60, a)
	if len(e.rec.all()) != 0 {
		t.Fatalf("no alert during maintenance, got %v", kinds(e))
	}
	maint = false
	e.scan(t, a)
	if k := kinds(e); len(k) != 1 || k[0] != "device_away" {
		t.Fatalf("still gone when the window closes: alert then, got %v", k)
	}
	maint = true
	e.scan(t, a, b)
	if len(e.rec.all()) != 1 {
		t.Fatalf("no back alert during maintenance, got %v", kinds(e))
	}
	if d := e.get(t, b.MAC); d.AwaySince != nil {
		t.Fatal("the return is recorded even while its alert waits")
	}
	e.scan(t, a, b)
	if len(e.rec.all()) != 1 {
		t.Fatalf("the back alert keeps waiting while the window is open, got %v", kinds(e))
	}
	// The window closes: the held return goes out once, with the time it was away.
	maint = false
	e.scanFor(t, 30, a, b)
	got := e.rec.all()
	if len(got) != 2 || got[1].Kind != "device_back" {
		t.Fatalf("the back alert goes out when the window closes, got %v", kinds(e))
	}
	var body map[string]any
	json.Unmarshal(got[1].Webhook.Body, &body)
	if body["awaySeconds"].(float64) < 60*60 {
		t.Fatalf("away time of the held return: %s", got[1].Webhook.Body)
	}
}

// A device that comes back during a window and leaves again before it closes:
// the person heard it left and never that it came back, so neither the stale
// return nor a second departure alerts; the next return does.
func TestPresenceHeldReturnThenGoneAgain(t *testing.T) {
	e := newEnv(t)
	maint := false
	e.svc.InMaintenance = func(time.Time) bool { return maint }
	a, b := dev("aa:00:00:00:00:01", "192.0.2.10", false), dev("aa:00:00:00:00:02", "192.0.2.11", false)
	e.scan(t, a, b)
	e.watch(t, b.MAC)
	e.scanFor(t, 60, a)
	maint = true
	e.scan(t, a, b)
	e.scanFor(t, 60, a)
	maint = false
	e.scanFor(t, 30, a)
	if k := kinds(e); len(k) != 1 || k[0] != "device_away" {
		t.Fatalf("only the first departure, got %v", k)
	}
	e.scan(t, a, b)
	if k := kinds(e); len(k) != 2 || k[1] != "device_back" {
		t.Fatalf("the next return alerts, got %v", k)
	}
}

// A sweep whose ARP failed on one subnet does not move the devices of that
// subnet; the other subnet goes on as usual.
func TestPresencePartialSweepHoldsFailedSubnet(t *testing.T) {
	e := newEnv(t)
	a, b, c := dev("aa:00:00:00:00:01", "192.0.2.10", false), dev("aa:00:00:00:00:02", "192.0.2.11", false), dev("aa:00:00:00:00:03", "198.51.100.5", false)
	e.scan(t, a, b, c)
	e.watch(t, b.MAC)
	e.watch(t, c.MAC)
	broken := func(ds ...agentproto.ScanDevice) {
		t.Helper()
		if err := e.svc.Ingest(e.ctx, agentproto.ScanResult{StartedAt: e.now.UnixMilli(), EndedAt: e.now.UnixMilli(), Devices: ds,
			Errors: []string{"ARP on 192.0.2.0/24: sendto: network is down", "3 hosts answer ping but their MAC was not seen (routed subnet, or no ARP sweep): they cannot be identified."}}); err != nil {
			t.Fatal(err)
		}
		e.now = e.now.Add(5 * time.Minute)
	}
	for end := e.now.Add(60 * time.Minute); e.now.Before(end); {
		broken(c) // only the other subnet answers
	}
	if d := e.get(t, b.MAC); d.AwaySince != nil {
		t.Fatalf("a device on the failed subnet stays as it was: away since %v", d.AwaySince)
	}
	if len(e.rec.all()) != 0 {
		t.Fatalf("no alerts from a failed subnet, got %v", kinds(e))
	}
	// b was last seen before the failures: once it really goes away it would
	// alert at once for that long absence. Stop watching it to follow c.
	off := false
	e.svc.Patch(e.ctx, b.MAC, Patch{Watch: &off}, "sam")
	// Misses count again once the subnet sweeps: one is not enough, two are.
	e.scan(t, c)
	if e.get(t, b.MAC).AwaySince != nil {
		t.Fatal("one real miss is not two")
	}
	e.scan(t, c)
	if e.get(t, b.MAC).AwaySince == nil {
		t.Fatal("two real misses: away")
	}
	// The healthy subnet's device leaving during the failures is still seen.
	e.scanFor(t, 60, a, b)
	if k := kinds(e); len(k) != 1 || k[0] != "device_away" {
		t.Fatalf("c left on a healthy subnet: one alert, got %v", k)
	}
}

func TestPresenceUnplacedSweepErrorHoldsEverything(t *testing.T) {
	e := newEnv(t)
	a, b := dev("aa:00:00:00:00:01", "192.0.2.10", false), dev("aa:00:00:00:00:02", "192.0.2.11", false)
	e.scan(t, a, b)
	for i := 0; i < 5; i++ {
		e.svc.Ingest(e.ctx, agentproto.ScanResult{Devices: []agentproto.ScanDevice{a}, Errors: []string{"Ping on ???: socket: permission denied"}})
		e.now = e.now.Add(5 * time.Minute)
	}
	if d := e.get(t, b.MAC); d.AwaySince != nil {
		t.Fatal("a failure Farranest cannot place holds every device")
	}
}

func TestFailedSubnets(t *testing.T) {
	got, all := failedSubnets([]string{"ARP on 192.0.2.7/24: x", "Ping on 198.51.100.0/25: y", "Neighbour table: z", "Invalid subnet: nope"})
	if all || len(got) != 2 || got[0].String() != "192.0.2.0/24" || got[1].String() != "198.51.100.0/25" {
		t.Fatalf("%v %v", got, all)
	}
	if _, all := failedSubnets([]string{"ARP on nope: x"}); !all {
		t.Fatal("an unreadable subnet holds everything")
	}
}

// Two sweeps at once record a departure and alert once.
func TestIngestSerialised(t *testing.T) {
	e := newEnv(t)
	a, b := dev("aa:00:00:00:00:01", "192.0.2.10", false), dev("aa:00:00:00:00:02", "192.0.2.11", false)
	e.scan(t, a, b)
	e.watch(t, b.MAC)
	e.scanFor(t, 25, a)
	e.now = e.now.Add(time.Hour)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.svc.Ingest(e.ctx, agentproto.ScanResult{Devices: []agentproto.ScanDevice{a}})
		}()
	}
	wg.Wait()
	var n int
	e.svc.DB.QueryRow(`SELECT count(*) FROM device_events WHERE mac=? AND kind='away'`, b.MAC).Scan(&n)
	if n != 1 || len(e.rec.all()) != 1 {
		t.Fatalf("one away row and one alert, got %d rows and %v", n, kinds(e))
	}
}

// A device gone for longer than the history keeps: its away row is deleted,
// but its timeline still shows it away.
func TestTimelineAwayLongerThanHistory(t *testing.T) {
	e := newEnv(t)
	a, b := dev("aa:00:00:00:00:01", "192.0.2.10", false), dev("aa:00:00:00:00:02", "192.0.2.11", false)
	e.scan(t, a, b)
	e.scan(t, a)
	e.scan(t, a)
	e.now = e.now.Add(100 * 24 * time.Hour)
	e.scan(t, a)
	var n int
	e.svc.DB.QueryRow(`SELECT count(*) FROM device_events WHERE mac=?`, b.MAC).Scan(&n)
	if n != 0 {
		t.Fatalf("the away row should have aged out, %d left", n)
	}
	tl, err := e.svc.Timeline(e.ctx, b.MAC, 30)
	if err != nil {
		t.Fatal(err)
	}
	if len(tl.Periods) != 1 || tl.Periods[0].State != "away" {
		t.Fatalf("gone 100 days: all away, got %+v", tl.Periods)
	}
}

func TestPresenceEmptySweepChangesNothing(t *testing.T) {
	e := newEnv(t)
	a := dev("aa:00:00:00:00:01", "192.0.2.10", false)
	e.scan(t, a)
	e.watch(t, a.MAC)
	e.scanFor(t, 60)
	if d := e.get(t, a.MAC); d.AwaySince != nil || len(e.rec.all()) != 0 {
		t.Fatalf("a sweep that finds nothing is the scanner failing: %+v %v", d.AwaySince, kinds(e))
	}
}

func TestTimelinePeriodsAndIPChanges(t *testing.T) {
	e := newEnv(t)
	a, b := dev("aa:00:00:00:00:01", "192.0.2.10", false), dev("aa:00:00:00:00:02", "192.0.2.11", false)
	start := e.now
	e.scan(t, a, b) // b seen at start
	e.scanFor(t, 30, a)
	b.IP = "192.0.2.50"
	back := e.now
	e.scan(t, a, b)
	tl, err := e.svc.Timeline(e.ctx, b.MAC, 7)
	if err != nil {
		t.Fatal(err)
	}
	// Away counts from its last sighting, which is also its first: no empty present period before it.
	want := []Period{{"away", start, back}, {"present", back, e.now}}
	if len(tl.Periods) != len(want) {
		t.Fatalf("periods %+v", tl.Periods)
	}
	for i, p := range tl.Periods {
		if p.State != want[i].State || !p.Start.Equal(want[i].Start) || !p.End.Equal(want[i].End) {
			t.Fatalf("period %d: %+v, want %+v", i, p, want[i])
		}
	}
	if len(tl.Events) != 3 || tl.Events[2].Kind != "away" {
		t.Fatalf("events newest first: %+v", tl.Events)
	}
	var ip *Event
	for i := range tl.Events {
		if tl.Events[i].Kind == "ip" {
			ip = &tl.Events[i]
		}
	}
	if ip == nil || ip.IP != "192.0.2.50" || ip.PrevIP != "192.0.2.11" {
		t.Fatalf("IP change: %+v", tl.Events)
	}
	if _, err := e.svc.Timeline(e.ctx, "aa:00:00:00:00:99", 7); err != ErrNotFound {
		t.Fatalf("unknown MAC: %v", err)
	}
}

func TestTimelineStartsAwayFromEarlierEvent(t *testing.T) {
	e := newEnv(t)
	a, b := dev("aa:00:00:00:00:01", "192.0.2.10", false), dev("aa:00:00:00:00:02", "192.0.2.11", false)
	e.scan(t, a, b)
	e.scanFor(t, 3*24*60, a) // b gone for three days
	tl, _ := e.svc.Timeline(e.ctx, b.MAC, 1)
	if len(tl.Periods) != 1 || tl.Periods[0].State != "away" || len(tl.Events) != 0 {
		t.Fatalf("the last day is all away: %+v", tl)
	}
}

func TestPresenceHistoryRetention(t *testing.T) {
	e := newEnv(t)
	a := dev("aa:00:00:00:00:01", "192.0.2.10", false)
	e.scan(t, a)
	old, kept := e.now.Add(-historyKeep-time.Hour), e.now.Add(-historyKeep+time.Hour)
	e.svc.addEvent(e.ctx, a.MAC, old, "away", a.IP, "")
	e.svc.addEvent(e.ctx, a.MAC, kept, "back", a.IP, "")
	e.scan(t, a)
	var ats []int64
	rows, _ := e.svc.DB.Query(`SELECT at FROM device_events WHERE mac=?`, a.MAC)
	for rows.Next() {
		var at int64
		rows.Scan(&at)
		ats = append(ats, at)
	}
	rows.Close()
	if len(ats) != 1 || ats[0] != kept.UnixMilli() {
		t.Fatalf("rows older than %v are deleted on a sweep: %v", historyKeep, ats)
	}
	// Forgetting a device deletes its timeline.
	if err := e.svc.Delete(e.ctx, a.MAC, "sam"); err != nil {
		t.Fatal(err)
	}
	var n int
	e.svc.DB.QueryRow(`SELECT count(*) FROM device_events`).Scan(&n)
	if n != 0 {
		t.Fatalf("timeline left behind: %d", n)
	}
}

func TestForgetUndoKeepsTheAnnouncedAbsence(t *testing.T) {
	e := newEnv(t)
	a, b := dev("aa:00:00:00:00:01", "192.0.2.10", false), dev("aa:00:00:00:00:02", "192.0.2.11", false)
	e.scan(t, a, b)
	e.watch(t, b.MAC)
	e.scanFor(t, 60, a)
	if k := kinds(e); len(k) != 1 || k[0] != "device_away" {
		t.Fatalf("setup: %v", k)
	}
	since := e.get(t, b.MAC).AwaySince
	if err := e.svc.Delete(e.ctx, b.MAC, "sam"); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := e.svc.DB.QueryRow(`SELECT max(id) FROM audit WHERE action='device.delete'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Audit.Undo(e.ctx, id, "sam"); err != nil {
		t.Fatal(err)
	}
	e.scan(t, a)
	if k := kinds(e); len(k) != 1 {
		t.Fatalf("the same absence alerted again: %v", k)
	}
	if d := e.get(t, b.MAC); d.AwaySince == nil || !d.AwaySince.Equal(*since) {
		t.Fatalf("away since %v, want %v", d.AwaySince, since)
	}
	e.scan(t, a, b)
	if k := kinds(e); len(k) != 2 || k[1] != "device_back" {
		t.Fatalf("its return is news: %v", k)
	}
}
