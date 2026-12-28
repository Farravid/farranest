package housereview

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/containers"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/proxmox"
	"github.com/farravid/farranest/internal/uptime"
)

func (f *fixture) endedIDs() string {
	l, _ := f.Store.Ended(context.Background(), time.Time{})
	var out []string
	for _, x := range l {
		out = append(out, x.id())
	}
	return strings.Join(out, ", ")
}

// What could not be read is said on the page and to the model.
func TestUnreadIsTold(t *testing.T) {
	for name, breaks := range map[string]func(*fixture){
		"no log answers":      func(f *fixture) { f.noLogs = true },
		"agent without reads": func(f *fixture) { f.house.Machines[0].Look = "old" },
		"no metrics": func(f *fixture) {
			f.Series = func(context.Context, int64, []string) ([]fleet.Point, error) { return nil, errors.New("busy") }
		},
		"no diagnosis": func(f *fixture) {
			f.Diagnose = func(context.Context, int64) ([]string, []string, error) { return nil, nil, errors.New("timeout") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			breaks(f)
			run := f.review()
			told := ""
			if len(f.model.calls) > 0 {
				told = f.model.calls[0].User
			}
			if len(run.Unread) == 0 || !strings.Contains(told, "could not be read") {
				t.Errorf("the page or the model is not told: %+v", run)
			}
		})
	}
}

// The agent for Windows never reads logs: that is not something left unread.
func TestWindowsLogsAreNotMissed(t *testing.T) {
	f := newFixture(t)
	f.house.Machines = append(f.house.Machines, fleet.Machine{ID: 2, Name: "study", Status: "up", Look: "unsupported", MonitorID: 2, Disks: f.house.Machines[0].Disks})
	for _, u := range f.review().Unread {
		// Its disk is new and has no history yet: that one is right.
		if u.Machine == "study" && !slices.Equal(u.Kinds, []string{"disk_fills"}) {
			t.Errorf("unread: %+v", u)
		}
	}
}

// A finding doesn't end because its check stopped seeing it.
func TestOnlyWhatIsFixedEnds(t *testing.T) {
	still := func(f *fixture, id string) {
		f.t.Helper()
		if _, ok := f.open()[id]; !ok {
			f.t.Errorf("%s: closed as resolved (%s), %d notices", id, f.endedIDs(), len(f.sent))
		}
	}
	t.Run("crash loop caught while Docker waits", func(t *testing.T) {
		f := newFixture(t)
		c := &f.house.Containers[0]
		c.RestartCount, c.StartedAt = 9, p(f.now.Add(-time.Minute).Format(time.RFC3339))
		f.review()
		f.now = f.now.Add(day)
		c.State, c.RestartCount, c.StartedAt = "restarting", 900, p(f.now.Add(-time.Minute).Format(time.RFC3339))
		f.review()
		still(f, "restarts container:1:web")
	})
	t.Run("new crash loop caught while Docker waits", func(t *testing.T) {
		f := newFixture(t)
		c := &f.house.Containers[0]
		c.State, c.RestartCount, c.StartedAt = "restarting", 900, p(f.now.Add(-time.Minute).Format(time.RFC3339))
		f.review()
		still(f, "restarts container:1:web")
	})
	t.Run("disk with a gap in its history", func(t *testing.T) {
		f := newFixture(t)
		broken(f)
		f.review()
		f.now = f.now.Add(day)
		f.house.Machines[0].Disks[0].Pct = 88
		f.series[1] = nil // the hub lost or never got those days
		f.review()
		still(f, "disk_fills disk:1:/data")
	})
	t.Run("backup that stays small", func(t *testing.T) {
		f := newFixture(t)
		broken(f)
		f.review()
		runs := &f.house.Jobs[1].Runs
		for i := range 4 {
			f.now = f.now.Add(day)
			r := (*runs)[3]
			r.End = int64(10 + i)
			*runs = append(*runs, r)
			f.review()
		}
		still(f, "backup_shrunk job:6")
	})
	t.Run("certificate that expired", func(t *testing.T) {
		f := newFixture(t)
		f.house.Monitors = append(f.house.Monitors, uptime.View{ID: 20, Name: "shop.example.com", Status: "up", CertExpiresAt: p(f.now.Add(12 * time.Hour)), CertIssuedAt: p(f.now.Add(-89 * day))})
		f.review()
		f.now = f.now.Add(day)
		f.review()
		still(f, "cert_expiring monitor:20")
	})
}

// A disk that wavers around the 14 days is told once.
func TestDiskAroundTheHorizonIsToldOnce(t *testing.T) {
	f := newFixture(t)
	f.house.Machines[0].Disks = []agentproto.Disk{{Mount: "/data", Pct: 86, TotalBytes: 100e9, UsedBytes: 86e9}}
	for i := range 8 {
		f.now = f.now.Add(day)
		slope := 1.02 // full in 13.7 days
		if i%2 == 1 {
			slope = 0.98 // 14.3
		}
		f.grows("/data", 86, slope)
		f.review()
	}
	if len(f.sent) > 1 {
		t.Errorf("the same disk was told %d times in 8 days", len(f.sent))
	}
}

const caddy = `{"level":"%s","ts":%d.123,"logger":"http.log.access.log0","msg":"handled request","request":{"remote_ip":"192.0.2.10","proto":"HTTP/2.0","method":"GET","host":"photos.example.com","uri":"/api/server/ping","headers":{"Accept":["application/json"],"User-Agent":["ExampleApp"]}},"duration":0.0012,"size":0,"status":%d}`

// What every line of a JSON log has in common doesn't make two of them the same.
func TestProbeOfAJSONLog(t *testing.T) {
	bad := func(ts int) string { return fmt.Sprintf(caddy, "error", ts, 502) }
	ok := func(ts int) string { return fmt.Sprintf(caddy, "info", ts, 200) }
	t.Run("new errors taken for old", func(t *testing.T) {
		f := newFixture(t)
		f.lines("1:web", "", ok(1764000000), 5*day, 4*day, 3*day)
		for i := range 200 {
			f.lines("1:web", "", bad(1764550000+i), time.Duration(i+1)*time.Minute)
		}
		f.review()
		if _, found := f.open()["log_errors container:1:web"]; !found {
			t.Errorf("200 errors that began today are not found")
		}
	})
	t.Run("fixed but kept with a harmless line as proof", func(t *testing.T) {
		f := newFixture(t)
		f.lines("1:web", "", "server started", 5*day)
		f.lines("1:web", "", bad(1764550000), time.Hour, 2*time.Hour, 3*time.Hour)
		f.review()
		f.now = f.now.Add(2 * day)
		f.lines("1:web", "", ok(1764720000), time.Hour, 2*time.Hour)
		f.review()
		if x, open := f.open()["log_errors container:1:web"]; open {
			t.Errorf("%s | %s | proof %s", x.Title, x.Detail, x.Proof)
		}
	})
}

// A search that did not get to the older lines doesn't say that an error is new.
func TestTruncatedWeekIsNotNew(t *testing.T) {
	f := newFixture(t)
	f.lines("1:web", "", "GET / 200", 25*time.Hour)
	f.lines("1:web", "", "ERROR could not write the session to the database", 3*day, time.Hour, 2*time.Hour, 3*time.Hour)
	read := f.Logs
	f.Logs = func(ctx context.Context, m int64, c string, q agentproto.LookLogsArgs) (agentproto.LookLogs, error) {
		if q.Until > 0 { // busy container: 50,000 lines reach back two days only
			q.Since = max(q.Since, f.now.Add(-2*day).UnixMilli())
			l, err := read(ctx, m, c, q)
			l.Truncated, l.Note = true, "Looked through the last 50000 lines of the log"
			return l, err
		}
		return read(ctx, m, c, q)
	}
	f.review()
	if x, open := f.open()["log_errors container:1:web"]; open {
		t.Errorf("an error of three days ago is told as new: %s", x.Title)
	}
}

// Another problem of the same container is another finding, told on its own.
func TestAnotherErrorIsAnotherFinding(t *testing.T) {
	for _, known := range []bool{false, true} {
		f := newFixture(t)
		f.lines("1:web", "", "started", 5*day)
		f.lines("1:web", "", "ERROR could not send the weekly newsletter", time.Hour, 2*time.Hour, 3*time.Hour)
		f.review()
		if known {
			f.Store.Know(context.Background(), f.open()["log_errors container:1:web"].ID, "ana", true, f.now)
		}
		f.now = f.now.Add(3 * day)
		f.lines("1:web", "", "FATAL database corrupted: invalid page in block 7", time.Hour, 2*time.Hour, 3*time.Hour)
		f.review()
		x := f.open()["log_errors container:1:web"]
		if len(f.sent) != 2 {
			t.Errorf("known %v: nobody is told of %q (known by %q); why still says %q; %d notices", known, x.Proof, x.KnownBy, x.Why, len(f.sent))
		}
	}
	// Also while the first one lasts.
	f := newFixture(t)
	f.lines("1:web", "", "started", 5*day)
	f.lines("1:web", "", "ERROR could not send the weekly newsletter", time.Hour, 2*time.Hour, 3*time.Hour)
	f.review()
	f.Store.Know(context.Background(), f.open()["log_errors container:1:web"].ID, "ana", true, f.now)
	f.now = f.now.Add(day)
	f.lines("1:web", "", "ERROR could not send the weekly newsletter", time.Hour)
	f.lines("1:web", "", "FATAL database corrupted: invalid page in block 7", time.Hour, 2*time.Hour, 3*time.Hour)
	f.review()
	if len(f.sent) != 2 || !strings.Contains(f.model.calls[1].User, "database corrupted") {
		t.Errorf("the second error is not told: %d notices", len(f.sent))
	}
}

func TestNoFalseFindings(t *testing.T) {
	t.Run("backed up by Proxmox, which does not answer", func(t *testing.T) {
		f := newFixture(t)
		f.house.Machines = append(f.house.Machines, fleet.Machine{ID: 2, Name: "media", Status: "up", Look: "ready", MonitorID: 2})
		f.house.Monitors = append(f.house.Monitors, uptime.View{ID: 2, Name: "media", Status: "up", MachineID: 2})
		f.house.Jobs = append(f.house.Jobs, fleet.JobView{ID: 9, MachineID: 1, Title: "vzdump", Status: "up", Tool: "vzdump"})
		f.house.Proxmox, f.house.Guests = "ok", []proxmox.Guest{{VMID: 101, Name: "media", MachineID: 2}}
		if f.review(); len(f.open()) != 0 {
			t.Fatalf("%v", f.open())
		}
		f.now = f.now.Add(day)
		f.house.Proxmox, f.house.Guests = "error", nil // what Inventory gives after a restart with Proxmox off, or with its token refused
		if f.review(); len(f.sent) != 0 {
			t.Errorf("%s", f.sent[0].Message)
		}
	})
	t.Run("the sender of the mail", func(t *testing.T) {
		f := newFixture(t)
		f.house.Containers[0].EnvHints = containers.EnvHints([]string{"SMTP_HOST=mail.example.com", "MAIL_FROM_ADDRESS=noreply", "MAIL_DOMAIN=example.com"})
		if f.review(); len(f.open()) != 0 {
			t.Errorf("%s", f.open()["broken_connection container:1:web"].Detail)
		}
	})
}

// Farranest is told of itself, and never asks to restart itself, what it needs
// or the Docker it runs in.
func TestDoesNotTouchItself(t *testing.T) {
	f := newFixture(t)
	c := ctr(1, "farranest")
	c.Self, c.MemBytes, c.MemLimitBytes = true, p(uint64(970)), p(uint64(1000))
	f.house.Containers = append(f.house.Containers, c)
	var err error
	f.model.act = func(c perfiles.Call) (r pilotgate.Request, _ error) {
		r, err = c.Act("run_runbook", map[string]any{"runbookId": "restart", "target": "1:farranest"})
		return r, nil
	}
	if f.review(); err == nil {
		t.Errorf("it asks the pilot for: %s %s", f.model.req.Title, f.model.req.Params)
	}
	if _, ok := f.open()["memory_limit container:1:farranest"]; !ok {
		t.Error("the person is not told")
	}
	for _, a := range []ask{{Candidate: Candidate{Container: "1:farranest"}}, {Candidate: Candidate{Unit: "docker.service", MachineID: 1}}} {
		pt := &part{asks: []ask{a}, house: f.house.Containers}
		if _, _, err := f.bind(context.Background(), pt, "run_runbook", map[string]any{"runbookId": "restart", "target": a.Container}); a.Container != "" && err == nil {
			t.Error("bind lets it restart itself")
		}
		if _, _, err := f.bind(context.Background(), pt, "restart_unit", map[string]any{"unit": a.Unit, "machineId": 1.0}); a.Unit != "" && err == nil {
			t.Error("bind lets it restart its Docker")
		}
	}
}

// Set aside, it is told if it gets serious, also with the model off.
func TestAsideThatGetsSeriousIsTold(t *testing.T) {
	f := newFixture(t)
	f.house.Monitors = append(f.house.Monitors, uptime.View{ID: 20, Name: "shop.example.com", Status: "up", CertExpiresAt: p(f.now.Add(6 * day)), CertIssuedAt: p(f.now.Add(-84 * day))})
	f.model.aside = CertExpiring
	f.review()
	f.model.err = func(int) error { return errors.New("down") }
	f.now = f.now.Add(4 * day)
	for range 4 {
		f.Review(context.Background(), "schedule")
		f.now = f.now.Add(6 * time.Hour)
	}
	if x := f.open()["cert_expiring monitor:20"]; len(f.sent) == 0 {
		t.Errorf("level %d, verdict %q, and nobody is told", x.Level, x.Verdict)
	}
}

// With the model off, the house is not read all the time.
func TestModelOffSeldomReadsTheHouse(t *testing.T) {
	f := newFixture(t)
	n := 0
	gather := f.Gather
	f.Gather = func(ctx context.Context) House { n++; return gather(ctx) }
	f.model.err = func(int) error { return perfiles.ErrOff }
	f.Step(context.Background())
	for range 48 * 60 {
		f.now = f.now.Add(time.Minute)
		f.Step(context.Background())
	}
	if n < 3 || n > 24 {
		t.Errorf("%d reads of the whole house in two days with the model off", n)
	}
}

// The notice survives a stop before it goes out.
func TestStopBeforeTheNotice(t *testing.T) {
	f := newFixture(t)
	broken(f)
	ctx, stop := context.WithCancel(context.Background())
	f.model.err = func(int) error { stop(); return context.Canceled }
	if err := f.Review(ctx, "schedule"); err == nil || len(f.sent) != 0 {
		t.Fatal(err, len(f.sent))
	}
	f.model.err = nil
	if f.review(); len(f.sent) != 1 || f.sent[0].Severity != notify.SeverityWarning {
		t.Fatalf("%+v", f.sent)
	}
}

// What each check says when it can't tell: the finding stays and the page says why.
func TestEveryCheckSaysWhatItCouldNotTell(t *testing.T) {
	web := "container:1:web"
	for name, c := range map[string]struct {
		id     string // the open finding that must stay; empty, none was there
		breaks func(*fixture)
		kind   string
		why    string
	}{
		"memory without figures":      {"memory_limit container:1:cache", func(f *fixture) { f.house.Containers[2].MemBytes = nil }, MemoryLimit, noDetails},
		"memory while it restarts":    {"memory_limit container:1:cache", func(f *fixture) { f.house.Containers[2].State = "restarting" }, MemoryLimit, restarting},
		"stopped container":           {"memory_limit container:1:cache", func(f *fixture) { f.house.Containers[2].State = "exited" }, MemoryLimit, notRunning},
		"restarts without details":    {"restarts container:1:worker", func(f *fixture) { f.house.Containers[1].StartedAt = nil }, Restarts, noDetails},
		"steady for some hours":       {"restarts container:1:worker", func(f *fixture) { f.house.Containers[1].RestartCount = 0 }, Restarts, "It started less than a day ago"},
		"list of containers cut":      {"restarts container:1:worker", func(f *fixture) { cut(f, "containers", 1) }, Restarts, cutShort},
		"other names cut":             {"broken_connection container:1:blog", func(f *fixture) { cut(f, "containers", 0) }, BrokenConnection, cutShort},
		"container with an alert":     {"memory_limit container:1:cache", func(f *fixture) { alert(f, 2) }, MemoryLimit, alerted},
		"agent that says no names":    {"broken_connection container:1:blog", func(f *fixture) { f.house.Containers[0].Created = "" }, BrokenConnection, "Not every container of atlas says its names: update its agent"},
		"devices not read":            {"broken_connection container:1:blog", func(f *fixture) { f.house.NamesUnread = "x" }, BrokenConnection, "x"},
		"guests not read":             {"broken_connection container:1:blog", func(f *fixture) { f.house.Proxmox = "error" }, BrokenConnection, pxSilent},
		"network of the machine":      {"broken_connection container:1:blog", func(f *fixture) { f.house.Containers[3].NetworkMode = "host" }, BrokenConnection, "It uses the network of its machine, which finds names in its own way"},
		"routes not read":             {"broken_connection route:wiki.example.com", func(f *fixture) { f.house.Routes, f.house.RoutesUnread = nil, "x" }, BrokenConnection, "x"},
		"repositories not read":       {"backup_untested repo:3", func(f *fixture) { f.house.Repos, f.house.ReposUnread = nil, "x" }, BackupUntested, "x"},
		"repository never read":       {"backup_untested repo:3", func(f *fixture) { f.house.Repos[0].ReadAt = nil }, BackupUntested, repoNotRead},
		"repository without copies":   {"backup_untested repo:3", func(f *fixture) { f.house.Repos[0].Snapshots = 0 }, BackupUntested, noCopies},
		"copies without figures":      {"backup_shrunk job:6", func(f *fixture) { noStats(f) }, BackupShrunk, noFigures},
		"backup that fails":           {"backup_shrunk job:6", func(f *fixture) { f.house.Jobs[1].Status = "down" }, BackupShrunk, alerted},
		"backup new to Farranest":     {"", func(f *fixture) { f.house.Jobs[0].Runs = copies(5) }, BackupShrunk, fewCopies},
		"jobs not read whole":         {"backup_shrunk job:6", func(f *fixture) { f.house.Jobs = f.house.Jobs[:1]; bad(f) }, BackupShrunk, "The backups of atlas could not be read whole"},
		"backups of another not read": {"no_backup machine:2", bad, NoBackup, "The backups of atlas could not be read whole"},
		"certificate no longer read":  {"cert_expiring monitor:20", func(f *fixture) { f.house.Monitors[1].CertExpiresAt = nil }, CertExpiring, "Its monitor no longer reads the certificate"},
		"certificate of a paused one": {"cert_expiring monitor:20", func(f *fixture) { f.house.Monitors[1].Paused = true }, CertExpiring, "Its monitor is paused"},
		"guests nobody sees":          {"", func(f *fixture) { f.house.Proxmox = "refused" }, NoMonitor, pxRefused},
		"guest that does not say": {"", func(f *fixture) {
			f.house.Proxmox, f.house.Guests = "ok", []proxmox.Guest{{VMID: 7, Name: "nas", Power: "always", Status: "unknown"}}
		}, NoMonitor, "Proxmox does not say whether it runs"},
		"disk with an alert": {"disk_fills disk:1:/data", func(f *fixture) {
			f.house.Machines[0].Thresholds = []fleet.Threshold{{Metric: "disk", Target: p("/data"), Status: "down"}}
		}, DiskFills, alerted},
		"metrics that stopped": {"disk_fills disk:1:/data", func(f *fixture) {
			for i := range f.series[1] {
				f.series[1][i].T -= (3 * day).Milliseconds()
			}
		}, DiskFills, oldMetrics},
		"machine that says no disks": {"disk_fills disk:1:/data", func(f *fixture) { f.house.Machines[0].Disks = nil }, DiskFills, "It does not say its disks"},
		"journal not read":           {"log_errors unit:1:nfs.service", func(f *fixture) { noJournalOf(f) }, LogErrors, "Its journal could not be read: refused"},
		"diagnosis that reads by half": {"", func(f *fixture) {
			f.Diagnose = func(context.Context, int64) (a, u []string, err error) { return nil, []string{"the packages"}, nil }
		}, diagnosis, "Its diagnosis could not read: the packages"},
		"log that began today": {"", func(f *fixture) {
			f.logs[strings.TrimPrefix(web, "container:")] = nil
			f.lines("1:web", "", "ERROR brand new", time.Hour, 2*time.Hour, 3*time.Hour)
		}, LogErrors, logBegins},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			broken(f)
			f.review()
			if _, ok := f.open()[c.id]; !ok && c.id != "" {
				t.Fatalf("it was not there: %v", f.open())
			}
			c.breaks(f)
			run := f.review()
			if _, ok := f.open()[c.id]; !ok && c.id != "" {
				t.Errorf("closed as resolved: %s", f.endedIDs())
			}
			if !slices.ContainsFunc(run.Unread, func(u Unread) bool { return u.Why == c.why && (len(u.Kinds) == 0 || slices.Contains(u.Kinds, c.kind)) }) {
				t.Errorf("not said: %+v", run.Unread)
			}
			if c.why != "x" && l10n.Translate("es", c.why) == c.why {
				t.Errorf("no Spanish for %q", c.why)
			}
			if got := f.model.calls[len(f.model.calls)-1].User; !strings.Contains(got, c.why) {
				t.Error("the model is not told")
			}
		})
	}
}

func cut(f *fixture, list string, drop int) {
	f.house.Machines[0].Truncated = []string{list}
	f.house.Containers = slices.Delete(f.house.Containers, 1, 1+drop)
}

func alert(f *fixture, container int) {
	f.house.Monitors = append(f.house.Monitors, uptime.View{ID: 30, Name: "cache", Status: "down", MachineID: 1})
	f.house.Containers[container].MonitorID = p(int64(30))
}

func noStats(f *fixture) {
	f.house.Jobs[1].Runs = slices.Clone(f.house.Jobs[1].Runs)
	for i := range f.house.Jobs[1].Runs {
		f.house.Jobs[1].Runs[i].Restic = nil
	}
}

func bad(f *fixture) { f.house.BackupErrors = map[string][]string{"atlas": {"timers: refused"}} }

func noJournalOf(f *fixture) {
	read := f.Logs
	f.Logs = func(ctx context.Context, m int64, c string, q agentproto.LookLogsArgs) (agentproto.LookLogs, error) {
		if c == "" {
			return agentproto.LookLogs{}, errors.New("refused")
		}
		return read(ctx, m, c, q)
	}
}

// A check that forgets something it had found does not end it.
func TestAFindingNoCheckAnswersAboutStays(t *testing.T) {
	f := newFixture(t)
	was := newView(f.house, []Finding{{ID: 1, Kind: MemoryLimit, Resource: "container:1:web", MachineID: 1, Name: "web"}}, nil)
	if out := was.settle(nil); len(out.gone) != 0 || len(out.unread) != 1 || out.unread[0].why != nobodySaid {
		t.Fatalf("%+v", out)
	}
	if out := was.settle([]reading{{Candidate: Candidate{Kind: MemoryLimit, Resource: "container:1:web"}}}); len(out.gone) != 0 || len(out.unread) != 1 {
		t.Fatalf("the zero answer ends it: %+v", out)
	}
}

// Only a variable that says it is the address of a connection is one.
func TestConnectionHost(t *testing.T) {
	for kv, want := range map[string]string{
		"DB_HOST=blog-db": "blog-db", "REDIS_URL=redis://cache:6379": "cache", "PGHOST=pg": "pg", "MESSAGES=amqp://queue:5672": "queue",
		"DOCKER_HOST=tcp://socket-proxy:2375": "socket-proxy",
		"MAIL_FROM_ADDRESS=noreply":           "", "SMTP_FROM_ADDRESS=noreply": "", "POSTGRES_DB=app": "", "SERVER_NAME=home": "", "S3_ENDPOINT=auto": "",
		"DB_HOST=db.example.com": "", "REDIS_HOST=192.0.2.4": "", "HOSTNAME=web": "", "LISTEN_ADDRESS=lan": "",
	} {
		k, v, _ := strings.Cut(kv, "=")
		if got := connectionHost(k, v); got != want {
			t.Errorf("%s: %q", kv, got)
		}
	}
}

// The names of extra_hosts, its own or those of whose network it uses, exist.
func TestExtraHosts(t *testing.T) {
	f := newFixture(t)
	c, vpn := ctr(1, "app"), ctr(1, "vpn")
	c.EnvHints = []agentproto.EnvHint{{Key: "DB_HOST", Value: "own"}, {Key: "REDIS_HOST", Value: "theirs"}}
	c.ExtraHosts, c.NetworkMode, vpn.ExtraHosts = []string{"own"}, "container:vpn", []string{"theirs"}
	f.house.Containers = append(f.house.Containers, c, vpn)
	if f.review(); len(f.open()) != 0 {
		t.Fatalf("%v", f.open())
	}
}

// A noisy log gives a few findings and says that there are more.
func TestNoisyLogDoesNotFillThePage(t *testing.T) {
	f := newFixture(t)
	f.lines("1:web", "", "started", 5*day)
	for _, w := range strings.Fields("alpha bravo charlie delta echo") {
		f.lines("1:web", "", "ERROR the worker "+w+" could not start", time.Hour, 2*time.Hour, 3*time.Hour)
	}
	for range 2 {
		f.review()
		open, _ := f.Store.Open(context.Background())
		more := 0
		for _, x := range open {
			if strings.Contains(x.Detail, "This log has 2 more repeated errors") {
				more++
			}
		}
		if len(open) != maxErrors || more != 1 {
			t.Fatalf("%d findings, %d say there are more: %+v", len(open), more, open)
		}
	}
}

// A container made again with as many restarts as before has restarted that much.
func TestRestartsOfAContainerMadeAgain(t *testing.T) {
	f := newFixture(t)
	c := &f.house.Containers[0]
	c.RestartCount = 5
	f.review()
	f.now = f.now.Add(day)
	c.Created, c.StartedAt = f.now.Add(-2*time.Hour).Format(time.RFC3339), p(f.now.Add(-time.Hour).Format(time.RFC3339))
	if f.review(); len(f.open()) != 1 {
		t.Fatalf("%v", f.open())
	}
}

func TestOldFindingsAreDeleted(t *testing.T) {
	f := newFixture(t)
	f.house.Monitors = append(f.house.Monitors, uptime.View{ID: 21, Name: "old", Status: "retired"})
	f.review()
	f.house.Monitors = f.house.Monitors[:1]
	f.now = f.now.Add(day)
	if f.review(); f.endedIDs() == "" {
		t.Fatal("it did not end")
	}
	f.now = f.now.Add(91 * day)
	if f.review(); f.endedIDs() != "" {
		t.Fatal("it is kept for ever")
	}
}
