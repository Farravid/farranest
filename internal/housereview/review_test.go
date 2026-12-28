package housereview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/schedule"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
)

// model is the scripted agent: it tells every finding unless aside or say.
type model struct {
	calls []perfiles.Call
	err   func(n int) error
	aside string // kind it sets aside
	skip  string // kind it leaves out while skips lasts
	skips int
	why   string // added to every reason
	also  []also
	act   func(c perfiles.Call) (pilotgate.Request, error)
	req   *pilotgate.Request
}

var keyLine = regexp.MustCompile(`(?m)^- (F\d+) \[(\w+)\]`)

func (m *model) Run(_ context.Context, c perfiles.Call) (perfiles.Reply, error) {
	m.calls = append(m.calls, c)
	if m.err != nil {
		if err := m.err(len(m.calls)); err != nil {
			return perfiles.Reply{}, err
		}
	}
	a := answer{Findings: []verdict{}, Also: m.also}
	m.skips--
	for _, k := range keyLine.FindAllStringSubmatch(c.User, -1) {
		if k[2] == m.skip && m.skips >= 0 {
			continue
		}
		a.Findings = append(a.Findings, verdict{Key: k[1], Tell: k[2] != m.aside, Why: "why " + k[2] + m.why})
	}
	rep := perfiles.Reply{Model: "scripted"}
	if m.act != nil {
		r, err := m.act(c)
		if err != nil {
			return rep, err
		}
		m.req, rep.Action, rep.ActionID = &r, r.Title+": done", 7
	}
	b, _ := json.Marshal(a)
	rep.Text = string(b)
	return rep, nil
}
func (m *model) Correct(context.Context, perfiles.Correction) {}

type fixture struct {
	*Service
	t      *testing.T
	now    time.Time
	house  House
	model  *model
	sent   []notify.Notification
	series map[int64][]fleet.Point
	logs   map[string][]agentproto.LookLine // container, or "journal:<machine>"
	noLogs bool
}

func p[T any](v T) *T { return &v }

// newFixture is a healthy house where everything can be read: a machine with a
// container, watched and backed up.
func newFixture(t *testing.T) *fixture {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	f := &fixture{t: t, now: time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC), model: &model{}, series: map[int64][]fleet.Point{}, logs: map[string][]agentproto.LookLine{}}
	f.house = House{
		Machines:   []fleet.Machine{{ID: 1, Name: "atlas", Hostname: "atlas", Status: "up", Look: "ready", MonitorID: 1, Disks: []agentproto.Disk{{Mount: "/", Pct: 40, TotalBytes: 100e9, UsedBytes: 40e9}}}},
		Containers: []fleet.ContainerView{ctr(1, "web")},
		Monitors:   []uptime.View{{ID: 1, Name: "atlas", Status: "up", MachineID: 1}},
		Jobs:       []fleet.JobView{{ID: 5, MachineID: 1, Title: "nightly", Status: "up", Tool: "restic", Runs: copies(50e9, 50e9, 51e9, 51e9)}},
		Proxmox:    "off",
	}
	f.grows("/", 40, 0)
	f.Service = &Service{Store: Store{S: st}, Agents: f.model, AIOn: func() bool { return true },
		Gather:   func(context.Context) House { return f.house },
		Daily:    func() schedule.Daily { return schedule.Daily{At: "02:00", Loc: time.UTC} },
		Now:      func() time.Time { return f.now },
		Lang:     func() string { return "en" },
		PageURL:  func(p string) string { return "http://farranest.home.arpa" + p },
		Notify:   func(n notify.Notification) { f.sent = append(f.sent, n) },
		Diagnose: func(context.Context, int64) ([]string, []string, error) { return nil, nil, nil },
		Series:   func(_ context.Context, m int64, _ []string) ([]fleet.Point, error) { return f.series[m], nil },
		Logs: func(_ context.Context, m int64, c string, q agentproto.LookLogsArgs) (out agentproto.LookLogs, err error) {
			if f.noLogs {
				return out, errors.New("the agent did not answer")
			}
			if c == "" {
				c = fmt.Sprintf("journal:%d", m)
			}
			for _, l := range f.logs[c] {
				if l.T >= q.Since && (q.Until == 0 || l.T < q.Until) && strings.Contains(strings.ToLower(l.Line), strings.ToLower(q.Text)) && (q.Unit == "" || q.Unit == l.Unit) {
					out.Lines = append(out.Lines, l)
				}
			}
			return out, nil
		}}
	return f
}

func ctr(m int64, name string) fleet.ContainerView {
	c := fleet.ContainerView{MachineID: m}
	c.ID, c.Name, c.State, c.Image = fmt.Sprintf("%d:%s", m, name), name, "running", "registry.example.com/"+name+":1"
	c.Created, c.StartedAt, c.MemBytes = "2026-11-01T00:00:00Z", p("2026-11-01T00:00:00Z"), p(uint64(50))
	return c
}

// copies are the runs of a restic job that read those bytes.
func copies(read ...int64) (out []agentproto.JobRun) {
	for i, n := range read {
		r := agentproto.JobRun{}
		r.End, r.Result, r.Restic = int64(i+1), "ok", &agentproto.ResticStats{ProcessedBytes: n}
		out = append(out, r)
	}
	return out
}

// grows gives a disk of atlas 13 days of history up to now, at a pace.
func (f *fixture) grows(mount string, now, perDay float64) {
	f.series[1] = slices.DeleteFunc(f.series[1], func(x fleet.Point) bool { return x.V["disk:"+mount] != nil })
	for d := range 13 {
		f.series[1] = append(f.series[1], fleet.Point{T: f.now.Add(-time.Duration(d)*day - time.Hour).UnixMilli(), V: map[string]*float64{"disk:" + mount: p(now - perDay*float64(d))}})
	}
}

func (f *fixture) lines(where, unit, line string, ago ...time.Duration) {
	for _, a := range ago {
		f.logs[where] = append(f.logs[where], agentproto.LookLine{T: f.now.Add(-a).UnixMilli(), Unit: unit, Line: line})
	}
}

func (f *fixture) review() *Run {
	f.t.Helper()
	if err := f.Review(context.Background(), "schedule"); err != nil {
		f.t.Fatal(err)
	}
	return f.Last(context.Background())
}

// open are the open findings, by kind and resource. A log may have several.
func (f *fixture) open() map[string]Finding {
	f.t.Helper()
	l, err := f.Store.Open(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[string]Finding{}
	for _, x := range l {
		out[x.Kind+" "+x.Resource] = x
	}
	return out
}

func TestHealthyHouseSaysNothing(t *testing.T) {
	f := newFixture(t)
	f.lines("1:web", "", "GET / 200, 0 errors", time.Hour, 2*time.Hour, 3*time.Hour)
	run := f.review()
	if len(f.sent) != 0 || run.Found != 0 || len(f.model.calls) != 1 || run.Machines != 1 || run.Containers != 1 || run.Error != "" || len(run.Unread) != 0 {
		t.Fatalf("%d notices, %+v, open %v", len(f.sent), run, f.open())
	}
}

// broken puts one problem of each kind in the house.
func broken(f *fixture) []string {
	h := &f.house
	atlas := &h.Machines[0]
	atlas.Disks = append(atlas.Disks, agentproto.Disk{Mount: "/data", Pct: 86, TotalBytes: 100e9, UsedBytes: 86e9})
	f.grows("/data", 86, 2)
	h.Machines = append(h.Machines, fleet.Machine{ID: 2, Name: "borealis", Status: "up", Look: "ready"})
	h.Repos = []fleet.Repo{{ID: 3, MachineID: 1, Name: "offsite", ReadAt: &f.now, Snapshots: 12}}
	small := fleet.JobView{ID: 6, MachineID: 1, Title: "photos", Status: "up", Tool: "restic", Runs: copies(90e9, 91e9, 92e9, 4e9)}
	h.Jobs = append(h.Jobs, small)
	h.Monitors = append(h.Monitors,
		uptime.View{ID: 20, Name: "shop.example.com", Status: "up", CertExpiresAt: p(f.now.Add(6 * day)), CertIssuedAt: p(f.now.Add(-84 * day))},
		uptime.View{ID: 21, Name: "old", Status: "retired"})
	loops := ctr(1, "worker")
	loops.RestartCount, loops.StartedAt = 9, p(f.now.Add(-time.Hour).Format(time.RFC3339))
	full := ctr(1, "cache")
	full.MemBytes, full.MemLimitBytes = p(uint64(97)), p(uint64(100))
	lost := ctr(1, "blog")
	lost.EnvHints = []agentproto.EnvHint{{Key: "DB_HOST", Value: "blog-db"}}
	h.Containers = append(h.Containers, loops, full, lost)
	h.Routes = []Route{{Host: "wiki.example.com", Text: "Can't find 'wiki:80' among the containers, machines or devices"}}
	f.lines("1:web", "", "started", 5*day)
	f.lines("1:web", "", "ERROR could not write the session 41 to the database", time.Hour, 2*time.Hour, 3*time.Hour)
	f.lines("journal:1", "", "started", 5*day)
	f.lines("journal:1", "nfs.service", "mount of the share failed: timed out", time.Hour, 2*time.Hour, 3*time.Hour)
	return []string{"disk_fills disk:1:/data", "backup_untested repo:3", "backup_shrunk job:6", "cert_expiring monitor:20", "monitor_orphan monitor:21",
		"restarts container:1:worker", "memory_limit container:1:cache", "broken_connection container:1:blog", "broken_connection route:wiki.example.com",
		"log_errors container:1:web", "log_errors unit:1:nfs.service", "no_backup machine:2", "no_monitor machine:2"}
}

func TestOneProblemOfEachKind(t *testing.T) {
	f := newFixture(t)
	want := broken(f)
	run := f.review()
	open := f.open()
	for _, id := range want {
		x, ok := open[id]
		if !ok || x.Verdict != Tell || x.Why == "" || x.NotifiedAt == nil {
			t.Errorf("%s: %+v", id, x)
		}
		// Every text of the code has its translation.
		for _, s := range []string{x.Title, x.Detail} {
			if !strings.HasPrefix(s, "Can't find") && l10n.Translate("es", s) == s {
				t.Errorf("no Spanish for %q", s)
			}
		}
		delete(open, id)
	}
	if len(open) != 0 {
		t.Errorf("more than there is: %v", open)
	}
	if len(f.sent) != 1 || run.New != len(want) || !strings.HasSuffix(f.sent[0].Click, "/automation/review") {
		t.Fatalf("%d notices, %+v", len(f.sent), run)
	}

	// The next day all is the same: on the page, with no other notice.
	f.now = f.now.Add(day)
	for _, l := range f.logs {
		for i := range l {
			l[i].T += day.Milliseconds()
		}
	}
	for i := range f.series[1] {
		f.series[1][i].T += day.Milliseconds()
	}
	f.house.Monitors[1].CertExpiresAt = p(f.now.Add(5 * day))
	f.house.Containers[1].StartedAt = p(f.now.Add(-time.Hour).Format(time.RFC3339))
	if run := f.review(); len(f.sent) != 1 || run.New != 0 || run.Found != len(want) {
		t.Fatalf("%d notices, %+v, %v", len(f.sent), run, f.open())
	}

	// Fixed, they go; one that gets worse is told again.
	f.house.Containers = f.house.Containers[:1]
	f.house.Routes, f.house.Repos = nil, nil
	f.house.Monitors[1].CertExpiresAt = p(f.now.Add(2 * day))
	f.review()
	if len(f.sent) != 2 || !strings.Contains(f.sent[1].Message, "shop.example.com") || strings.Contains(f.sent[1].Message, "photos") {
		t.Fatalf("%+v", f.sent[1:])
	}
	if _, ok := f.open()["restarts container:1:worker"]; ok {
		t.Error("a container that is gone keeps its finding")
	}
}

func TestInventedFindingsAreDiscarded(t *testing.T) {
	f := newFixture(t)
	f.lines("1:web", "", "upstream payments refused the connection at 10:41", time.Hour)
	f.model.also = []also{
		{Kind: LogErrors, Container: "1:web", Quote: "FATAL the database is corrupt", Why: "x"},
		{Kind: BrokenConnection, Container: "1:ghost", Quote: "upstream payments refused the connection", Why: "x"},
		{Kind: "volcano", Container: "1:web", Quote: "upstream payments refused the connection", Why: "x"},
		{Kind: LogErrors, Container: "1:web", Quote: "refused", Why: "x"},
	}
	if run := f.review(); run.Discarded != 4 || run.Found != 0 || len(f.sent) != 0 {
		t.Fatalf("%+v %v", run, f.open())
	}
	// What is in the log stays, and goes when its line does.
	f.model.also = []also{{Kind: BrokenConnection, Container: "1:web", Quote: "payments refused the connection at 10:59", Why: "its payments app is gone"}}
	f.review()
	x := f.open()["broken_connection container:1:web"]
	if x.Verdict != Tell || !strings.Contains(x.Proof, "10:41") || len(f.sent) != 1 {
		t.Fatalf("%+v, %d notices", x, len(f.sent))
	}
	f.model.also, f.now = nil, f.now.Add(2*day)
	if f.review(); len(f.open()) != 0 {
		t.Fatalf("%v", f.open())
	}
}

func TestBigHouseFitsAndAFailedPartStaysAlone(t *testing.T) {
	f := newFixture(t)
	f.house = House{}
	for m := int64(1); m <= 10; m++ {
		f.house.Machines = append(f.house.Machines, fleet.Machine{ID: m, Name: fmt.Sprintf("node-%d", m), Status: "up", Look: "ready"})
		for i := range 15 {
			c := ctr(m, fmt.Sprintf("a-container-with-a-long-name-%d-%d", m, i))
			c.Image = "registry.example.com/" + strings.Repeat("a-long-path/", 12)
			for range 6 {
				c.EnvHints = append(c.EnvHints, agentproto.EnvHint{Key: "UPSTREAM_SERVICE_HOST", Value: strings.Repeat("name-", 30)})
			}
			f.house.Containers = append(f.house.Containers, c)
		}
	}
	f.model.err = func(n int) error {
		if n == 1 {
			return errors.New("the server is down")
		}
		return nil
	}
	run := f.review()
	if run.Failed != 1 || run.Parts < 3 || run.Parts != len(f.model.calls) {
		t.Fatalf("%+v", run)
	}
	seen := ""
	for _, c := range f.model.calls {
		if len(c.User) > maxPart+500 {
			t.Errorf("a part of %d characters", len(c.User))
		}
		if strings.Contains(c.User, "truncated") {
			t.Error("a part was cut")
		}
		seen += c.User
	}
	for _, c := range f.house.Containers {
		if strings.Count(seen, "- container "+c.ID+":") != 1 {
			t.Errorf("%s is not in the parts once", c.ID)
		}
	}
	judged, not := 0, 0
	for _, x := range f.open() {
		if x.NotifiedAt == nil {
			t.Errorf("%s was not told", x.id())
		}
		if x.Verdict == "" {
			not++
		} else {
			judged++
		}
	}
	if judged == 0 || not == 0 || len(f.sent) != 1 {
		t.Fatalf("%d judged, %d not, %d notices", judged, not, len(f.sent))
	}
}

func TestKnownAndSetAside(t *testing.T) {
	f := newFixture(t)
	f.house.Containers[0].MemBytes, f.house.Containers[0].MemLimitBytes = p(uint64(97)), p(uint64(100))
	f.house.Monitors = append(f.house.Monitors, uptime.View{ID: 21, Name: "old", Status: "retired"})
	f.model.aside = MonitorOrphan
	f.review()
	if len(f.sent) != 1 || strings.Contains(f.sent[0].Message, "old") {
		t.Fatalf("%+v", f.sent)
	}
	ctx := context.Background()
	x := f.open()["memory_limit container:1:web"]
	if _, err := f.Store.Know(ctx, x.ID, "ana", true, f.now); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(day)
	f.review()
	if strings.Contains(f.model.calls[1].User, "[memory_limit]") || len(f.sent) != 1 {
		t.Fatal("a known finding goes to the model or is told again")
	}
	if x := f.open()["memory_limit container:1:web"]; x.KnownBy != "ana" {
		t.Fatalf("%+v", x)
	}
	if _, err := f.Store.Know(ctx, 999, "ana", true, f.now); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestUnreadKeepsWhatWasThere(t *testing.T) {
	f := newFixture(t)
	broken(f)
	f.review()
	was := len(f.open())
	f.now, f.noLogs = f.now.Add(day), true
	f.house.Machines[0].Status = "down"
	f.house.Machines[1].Status = "down"
	run := f.review()
	if got := f.open(); len(run.Unread) != 2 || len(got) != was || len(f.sent) != 1 {
		t.Fatalf("%d findings of %d, %+v", len(got), was, run)
	}
}

// A machine with an alert of its own is degraded, and the rest of it is still
// reviewed; one that went silent is not.
func TestMachineWithAnAlertIsReviewed(t *testing.T) {
	for silent, unread := range map[time.Duration]int{time.Minute: 0, time.Hour: 1} {
		f := newFixture(t)
		f.house.Machines[0].Status, f.house.Machines[0].LastSeen = "degraded", p(f.now.Add(-silent))
		f.house.Containers[0].RestartCount, f.house.Containers[0].StartedAt = 5, p(f.now.Add(-time.Hour).Format(time.RFC3339))
		if run := f.review(); len(run.Unread) != unread || run.Found != 1-unread {
			t.Fatalf("silent for %s: %+v", silent, run)
		}
	}
}

func TestActsOnlyOnItsFindings(t *testing.T) {
	f := newFixture(t)
	f.house.Containers[0].MemBytes, f.house.Containers[0].MemLimitBytes, f.house.Containers[0].MonitorID = p(uint64(97)), p(uint64(100)), p(int64(1))
	f.house.Containers = append(f.house.Containers, ctr(1, "db"))
	f.model.act = func(c perfiles.Call) (pilotgate.Request, error) {
		for tool, args := range map[string]map[string]any{
			"run_runbook":  {"runbookId": "restart", "target": "1:db"},
			"restart_unit": {"unit": "", "machineId": 1.0},
			"run_task":     {"taskId": 4.0},
			"start_guest":  {},
		} {
			if _, err := c.Act(tool, args); err == nil {
				t.Errorf("%s was allowed", tool)
			}
		}
		return c.Act("run_runbook", map[string]any{"runbookId": "restart", "target": "1:web"})
	}
	f.review()
	x := f.open()["memory_limit container:1:web"]
	var in params
	json.Unmarshal(f.model.req.Params, &in)
	if f.model.req.Action != pilotgate.RunbooksOnAlert || f.model.req.Target != fmt.Sprintf("finding:%d", x.ID) || in.FindingID != x.ID || in.MonitorID != 1 || x.ActionID != 7 || x.Action == "" {
		t.Fatalf("%+v %+v %+v", f.model.req, in, x)
	}
	if !strings.Contains(f.sent[0].Message, "Restart web") {
		t.Fatalf("the notice leaves out what was done: %s", f.sent[0].Message)
	}
}

func TestProposesACommandOnlyOnTheMachineOfAFinding(t *testing.T) {
	f := newFixture(t)
	f.house.Containers[0].MemBytes, f.house.Containers[0].MemLimitBytes = p(uint64(97)), p(uint64(100))
	asked := int64(0)
	// The pilot's record of the action, which the fake model numbers 7.
	if _, err := f.Store.S.DB.Exec(`INSERT INTO pilot_actions(id,action,target,title,source,mode,state,created_at) VALUES(7,'command.run','finding:1','x','agent:inventory','ask','awaiting',0)`); err != nil {
		t.Fatal(err)
	}
	f.model.why = "it needs docker image prune -f"
	f.PrepareCommand = func(_ context.Context, machine int64, command, why string) (string, string, string, string, error) {
		asked = machine
		return "atlas", "ab", "s1", why, nil
	}
	f.model.act = func(c perfiles.Call) (pilotgate.Request, error) {
		if _, err := c.Act("run_command", map[string]any{"machineId": 2.0, "command": "id", "why": "x"}); err == nil || asked != 0 {
			t.Error("on a machine without a finding")
		}
		return c.Act("run_command", map[string]any{"machineId": 1.0, "command": "docker image prune -f", "why": "the disk is full"})
	}
	f.review()
	r := f.model.req
	if r == nil || r.Action != pilotgate.CommandRun || !strings.HasPrefix(r.Target, "finding:") || r.Title != "Run a command on atlas" || strings.Contains(r.Detail+r.Reason, "prune") {
		t.Fatalf("%+v", r)
	}
	var in params
	json.Unmarshal(r.Params, &in)
	if in.Command != "docker image prune -f" || in.SHA256 != "ab" || in.Seen != "s1" || in.MachineID != 1 || in.FindingID == 0 {
		t.Fatalf("%s", r.Params)
	}
	if strings.Contains(f.sent[0].Message, "prune") {
		t.Fatalf("the notice carries the command: %s", f.sent[0].Message)
	}
}

func TestSchedule(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	on := false
	f.AIOn = func() bool { return on }
	f.now = time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	f.Step(ctx)
	if f.Next(ctx) != nil || f.Last(ctx) != nil || !errors.Is(f.ReviewNow(), ErrNoModel) {
		t.Fatal("it works without a model")
	}
	on = true
	f.Step(ctx) // it waits for the night
	if n := f.Next(ctx); len(f.model.calls) != 0 || n == nil || !n.Equal(time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC)) {
		t.Fatalf("%d calls, next %v", len(f.model.calls), n)
	}
	// The model is off: it is owed, tried again later, and what the code
	// found is not kept quiet for ever.
	f.house.Containers[0].MemBytes, f.house.Containers[0].MemLimitBytes = p(uint64(97)), p(uint64(100))
	f.model.err = func(int) error { return errors.New("down") }
	f.now = time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC)
	f.Step(ctx)
	f.Step(ctx)
	if len(f.model.calls) != 1 || f.Last(ctx).Error == "" || len(f.sent) != 0 {
		t.Fatalf("%d calls, %+v, %d notices", len(f.model.calls), f.Last(ctx), len(f.sent))
	}
	for range 2 {
		f.now = f.now.Add(7 * time.Hour)
		f.Step(ctx)
	}
	if len(f.sent) != 1 {
		t.Fatalf("%d notices after %d calls", len(f.sent), len(f.model.calls))
	}
	f.model.err = nil
	f.now = f.now.Add(7 * time.Hour)
	f.Step(ctx)
	f.now = f.now.Add(time.Hour)
	f.Step(ctx)
	if len(f.model.calls) != 4 || f.Last(ctx).Error != "" {
		t.Fatalf("%d calls, %+v", len(f.model.calls), f.Last(ctx))
	}
}

func TestDiskTrend(t *testing.T) {
	now := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)
	days := func(v ...float64) (out []fleet.Point) { // the last is today
		for i, x := range v {
			out = append(out, fleet.Point{T: now.Add(-time.Duration(len(v)-1-i) * day).UnixMilli(), V: map[string]*float64{"d": p(x)}})
		}
		return out
	}
	for name, c := range map[string]struct {
		pts  []fleet.Point
		want bool
	}{
		"steady":              {days(70, 72, 74, 76, 78, 80, 82, 84, 86, 88), true},
		"full in a year":      {days(80, 80.1, 80.2, 80.3, 80.4, 80.5, 80.6), false},
		"one big copy":        {days(60, 60, 60, 60, 88, 88, 88, 88, 88, 88), false},
		"cleaned every night": {days(80, 88, 80, 88, 80, 88, 80, 88), false},
		"two days known":      {days(70, 88), false},
		"one night's jump":    {days(60, 60, 88, 88), false},
		"a jump in two days":  {days(60, 74, 88, 88), false},
		"jump, six days":      {days(60, 60, 60, 88, 88, 88), false},
		"fast, four days":     {days(55, 68, 80, 94), true},
		"fast, not every day": {days(50, 65, 65, 80, 80, 95), true},
		"steady plus a jump":  {days(50, 52, 54, 56, 76, 78, 80, 82), true},
	} {
		last := *c.pts[len(c.pts)-1].V["d"]
		if left, _, why := fillsIn(c.pts, "d", last, now); (why == "" && left < 14) != c.want {
			t.Errorf("%s: %v %s", name, left, why)
		}
	}
}

// What the answer leaves out is asked once more, on its own, before anyone is told.
func TestLeftOutIsAskedAgain(t *testing.T) {
	for skips, failed := range map[int]int{1: 0, 2: 1} {
		f := newFixture(t)
		f.house.Machines = append(f.house.Machines, fleet.Machine{ID: 2, Name: "spare", Status: "up", Look: "ready"})
		f.house.Routes = []Route{{Host: "wiki.example.com", Text: "Can't find 'wiki:80' among the containers, machines or devices"}}
		f.model.skip, f.model.skips, f.model.aside = BrokenConnection, skips, BrokenConnection
		run := f.review()
		x := f.open()["broken_connection route:wiki.example.com"]
		if len(f.model.calls) != 2 || run.Parts != 2 || run.Failed != failed {
			t.Fatalf("%d calls, %+v", len(f.model.calls), run)
		}
		if again := f.model.calls[1].User; strings.Contains(again, "# Machine") || !strings.Contains(again, "wiki.example.com") {
			t.Errorf("asked again with:\n%s", again)
		}
		// Not judged after two times is told: silence would hide it.
		if (x.Verdict == Aside) != (failed == 0) || (x.NotifiedAt == nil) != (failed == 0) {
			t.Errorf("%d times left out: %+v", skips, x)
		}
	}
}

func TestLogOfLoginSessionsAndWhenItWas(t *testing.T) {
	f := newFixture(t)
	f.lines("journal:1", "cron.service", "started", 3*day)
	f.lines("journal:1", "session-71.scope", "VM 100 command failed: timeout", 5*time.Hour, 5*time.Hour)
	f.lines("journal:1", "session-72.scope", "VM 100 command failed: timeout", 3*time.Hour, 3*time.Hour)
	f.review()
	if x := f.open(); len(x) != 1 || !strings.Contains(x["log_errors unit:1:"].Detail, "4 times") {
		t.Fatalf("%+v", x)
	}
	if u := f.model.calls[0].User; !strings.Contains(u, "Last seen 3h0m0s before this review") {
		t.Errorf("%s", u)
	}
}

func TestInfoLineIsNotAnError(t *testing.T) {
	f := newFixture(t)
	line := `INFO:     127.0.0.1:33256 - "GET /mcp HTTP/1.1" 406 Not Acceptable`
	f.lines("1:web", "", line, time.Hour, 2*time.Hour)
	f.model.also = []also{{Kind: LogErrors, Container: "1:web", Quote: line, Why: "x"}}
	if run := f.review(); run.Discarded != 1 || len(f.open()) != 0 {
		t.Fatalf("%+v %v", run, f.open())
	}
	for _, l := range []string{`INFO:     192.0.2.4:33256 - "POST /api HTTP/1.1" 500 Internal Server Error`, "Trace: Error: connect ECONNREFUSED", "debug server failed: fatal error"} {
		if notError.MatchString(l) {
			t.Errorf("not an error: %s", l)
		}
	}
}

// What was asked for in the first answer is not asked for again, nor forgotten.
func TestActionOfALeftOutFinding(t *testing.T) {
	f := newFixture(t)
	f.lines("1:web", "", "started", 3*day)
	f.lines("1:web", "", "fatal: the database connection hangs", time.Hour, time.Hour, time.Hour)
	f.model.skip, f.model.skips = LogErrors, 1
	f.model.act = func(c perfiles.Call) (pilotgate.Request, error) {
		if len(f.model.calls) > 1 {
			f.model.act = nil
			if _, err := c.Act("run_runbook", map[string]any{"runbookId": "restart", "target": "1:web"}); err == nil {
				t.Error("asked for twice")
			}
			return pilotgate.Request{}, errors.New("no")
		}
		return c.Act("run_runbook", map[string]any{"runbookId": "restart", "target": "1:web"})
	}
	f.review()
	x := f.open()["log_errors container:1:web"]
	if len(f.model.calls) != 2 || !strings.Contains(f.model.calls[1].User, "You already asked for") || x.ActionID != 7 {
		t.Fatalf("%d calls, %+v", len(f.model.calls), x)
	}
}
