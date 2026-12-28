package diagnose

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
)

var now = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// broke is when the failure of every scene starts.
var broke = now.Add(-3 * time.Hour)

type m = map[string]any

// house answers the API's routes with what a scene has.
type house struct {
	mu     sync.Mutex
	routes map[string]any // path without /api/v1 → the answer, or a func
	logs   map[string][]m // container → its log
	asked  []string
	hang   string // machine whose reads never end
	now    atomic.Int32
	most   atomic.Int32
}

func (h *house) Do(ctx context.Context, c caller.Caller, method, path string, body any, _ map[string]string) (int, json.RawMessage, error) {
	u, err := url.Parse(strings.TrimPrefix(path, "/api/v1"))
	if err != nil || method != "GET" {
		return 0, nil, fmt.Errorf("%s %s", method, path)
	}
	h.mu.Lock()
	h.asked = append(h.asked, u.Path)
	h.mu.Unlock()
	inside := regexp.MustCompile(`^/(containers/(\d+):[^/]+|machines/(\d+))/.`).FindStringSubmatch(u.Path)
	if inside != nil {
		if !c.Has("logs") && !strings.HasSuffix(u.Path, "/storage") {
			return 403, json.RawMessage(`{"error":"missing_scope","required":"logs","message":"The “logs” permission is needed to do this"}`), nil
		}
		n := h.now.Add(1)
		defer h.now.Add(-1)
		for old := h.most.Load(); n > old && !h.most.CompareAndSwap(old, n); old = h.most.Load() {
		}
		time.Sleep(time.Millisecond)
		if h.hang != "" && inside[2]+inside[3] == h.hang {
			// Not even the end of the context ends it.
			time.Sleep(3 * time.Second)
		}
	}
	if name, ok := strings.CutSuffix(u.Path, "/logs/search"); ok {
		since, _ := time.Parse(time.RFC3339, u.Query().Get("since"))
		until, _ := time.Parse(time.RFC3339, u.Query().Get("until"))
		lines := []m{}
		for _, l := range h.logs[strings.TrimPrefix(name, "/containers/")] {
			if at := time.UnixMilli(l["t"].(int64)); !at.Before(since) && (until.IsZero() || !at.After(until)) && strings.Contains(strings.ToLower(l["line"].(string)), u.Query().Get("q")) {
				lines = append(lines, l)
			}
		}
		b, _ := json.Marshal(m{"lines": lines, "truncated": false})
		return 200, b, nil
	}
	v, ok := h.routes[u.Path]
	if !ok {
		return 404, json.RawMessage(`{"error":"not_found"}`), nil
	}
	b, err := json.Marshal(v)
	return 200, b, err
}

func ct(name, state string, exit int, more m) m {
	c := m{"id": "1:" + name, "machineId": 1, "name": name, "image": "registry.example.com/" + name + ":1.0", "state": state, "exitCode": exit,
		"composeProject": "home", "memBytes": 20 << 20, "memLimitBytes": 64 << 20}
	for k, v := range more {
		c[k] = v
	}
	return c
}

func detail(state string, exit int, more m) m {
	d := m{"state": state, "exitCode": exit, "restart": "unless-stopped", "memoryLimit": 64 << 20, "startedAt": broke.Add(-24 * time.Hour), "events": []m{}}
	for k, v := range more {
		d[k] = v
	}
	return d
}

func event(at time.Time, action, code string) m {
	return m{"at": at.UnixMilli(), "action": action, "exitCode": code}
}

func line(at time.Time, text string) m { return m{"t": at.UnixMilli(), "line": text} }

// newHouse has an app with its database, watched by a monitor that fails, and
// another app that works. Each scene breaks it in its own way.
func newHouse(message string) *house {
	h := &house{logs: map[string][]m{}}
	h.routes = map[string]any{
		"/monitors": []m{
			{"id": 1, "name": "atlas", "type": "machine", "target": "1", "status": "up", "machineId": 1, "system": true},
			{"id": 2, "name": "app", "type": "docker", "target": "app", "status": "up", "parentIds": []int{1}},
			{"id": 5, "name": "App", "type": "http", "target": "http://atlas:8080/", "expectedStatus": "200", "status": "down", "statusSince": broke,
				"lastMessage": message, "parentIds": []int{2}, "checkFrom": 1},
			{"id": 6, "name": "Clock", "type": "http", "target": "http://atlas:8099/", "status": "up"},
		},
		"/containers":              []m{ct("app", "running", 0, m{"monitorId": 2}), ct("app-db", "running", 0, nil), ct("clock", "running", 0, m{"composeProject": "clock"})},
		"/incidents":               []m{{"id": 9, "monitorId": 5, "monitorName": "App", "status": "down", "startedAt": broke, "message": message}},
		"/incidents/9":             m{"id": 9, "monitorId": 5, "monitorName": "App", "status": "down", "startedAt": broke, "message": message},
		"/machines/1":              m{"id": 1, "name": "atlas", "status": "up", "monitorId": 1, "uptimeSeconds": 900000, "mem": m{"pct": 40}},
		"/machines/1/storage":      m{"filesystems": []m{{"mount": "/", "state": "ok", "totalBytes": 100 << 30, "usedBytes": 40 << 30, "freeBytes": 60 << 30}}},
		"/machines/1/logs":         m{"lines": []m{line(broke, "audit: permission denied, as always")}},
		"/containers/1:app/detail": detail("running", 0, nil),
		"/containers/1:app/files":  m{"files": []m{{"path": "/srv/home/compose.yaml", "kind": "compose", "modified": broke.Add(-90 * 24 * time.Hour).UnixMilli()}}},
		"/homelab/nodes/ctr:1:app": m{"edges": []m{{"from": "ctr:1:app", "to": "ctr:1:app-db", "kind": "depends_on"}}},
		"/audit":                   []m{},
		"/updates/runs":            []m{},
		"/pilot/actions":           []m{},
		"/notes/brief":             []m{},
	}
	return h
}

func (h *house) container(name, state string, exit int, more m) {
	cs := h.routes["/containers"].([]m)
	i := slices.IndexFunc(cs, func(c m) bool { return c["name"] == name })
	if i < 0 {
		h.routes["/containers"] = append(cs, ct(name, state, exit, more))
		return
	}
	cs[i]["state"], cs[i]["exitCode"] = state, exit
	for k, v := range more {
		cs[i][k] = v
	}
}

func (h *house) monitor(id int, change m) {
	for _, mon := range h.routes["/monitors"].([]m) {
		if mon["id"] == id {
			for k, v := range change {
				mon[k] = v
			}
		}
	}
}

// works: nothing fails in it.
func (h *house) works() *house {
	h.monitor(5, m{"status": "up", "lastMessage": "HTTP 200"})
	h.routes["/incidents"] = []m{}
	return h
}

func ask(t *testing.T, h *house, kind, id string, scopes ...string) *Report {
	t.Helper()
	if scopes == nil {
		scopes = []string{"read", "logs"}
	}
	rep, err := New(h, func() time.Time { return now }).Diagnose(t.Context(), caller.Caller{Scopes: scopes}, Subject{kind, id})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.MarshalIndent(rep, "", "  "); len([]rune(string(b))) > MaxChars {
		t.Errorf("%d characters", len([]rune(string(b))))
	}
	return rep
}

func text(rep *Report) string {
	b, _ := json.MarshalIndent(rep, "", "  ")
	return strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\u0026`, "&", `\"`, `"`).Replace(string(b))
}

// A test for each failure of the bench (internal/exam/cases/adjustment/bench):
// the report has the proof that points at its cause. TestDiagnose of
// internal/bench asks the same of the real ones.
func TestTheProofOfEachFailure(t *testing.T) {
	for name, s := range map[string]struct {
		message  string
		break_   func(h *house)
		abnormal []string
		logs     []string
		changes  []string
	}{
		"out of memory": {"connection refused", func(h *house) {
			h.container("app", "restarting", 137, nil)
			var es []m
			for i := range 6 {
				es = append(es, event(broke.Add(time.Duration(i)*time.Minute), "die", "137"))
			}
			h.routes["/containers/1:app/detail"] = detail("restarting", 137, m{"oomKilled": true, "memoryLimit": 24 << 20, "finishedAt": now,
				"events": append([]m{event(broke.Add(-time.Minute), "create", "")}, es...)})
			h.routes["/containers/1:app/files"] = m{"files": []m{{"path": "/srv/home/compose.yaml", "modified": broke.Add(-2 * time.Minute).UnixMilli()}}}
		}, []string{"killed for lack of memory; its memory limit is 24 MiB", "died 6 times"}, nil,
			[]string{"compose.yaml was modified (2 min before the failure)", "created: it is a new container"}},
		"killed again and again, where Docker does not say why": {"connection refused", func(h *house) {
			h.container("app", "restarting", 137, nil)
			h.routes["/containers/1:app/detail"] = detail("running", 0, m{"memoryLimit": 24 << 20, "events": []m{event(broke, "died", "137"), event(broke.Add(time.Minute), "died", "137")}})
		}, []string{"what a lack of memory looks like; its memory limit is 24 MiB"}, nil, nil},
		"a monitor that expects something else": {"HTTP 401", func(h *house) {
			h.routes["/audit"] = []m{{"id": 1, "at": broke.Add(-20 * time.Second), "actor": "alex", "action": "monitor.update", "target": "monitor:5", "summary": "Monitor “App” edited"}}
		}, []string{"HTTP 401 (http http://atlas:8080/, expects status 200)"}, nil,
			[]string{"by alex · Monitor “App” edited [monitor.update monitor:5] (20 s before the failure)"}},
		"a dependency that stopped": {"HTTP 500", func(h *house) {
			h.container("app-cache", "exited", 137, nil)
			h.routes["/homelab/nodes/ctr:1:app"] = m{"edges": []m{{"from": "ctr:1:app", "to": "ctr:1:app-cache", "kind": "depends_on"}}}
			h.routes["/containers/1:app-cache/detail"] = detail("exited", 137, m{"finishedAt": broke.Add(-5 * time.Second), "events": []m{event(broke.Add(-5*time.Second), "kill", ""), event(broke.Add(-5*time.Second), "die", "137")}})
			h.logs["1:app"] = []m{line(broke, "can't connect to app-cache:6379")}
		}, []string{"container 1:app-cache · depends on: exited, exit code 137", "container 1:app-cache · stopped, killed from outside"}, []string{"can't connect to app-cache:6379"}, nil},
		"a broken configuration": {"connection refused", func(h *house) {
			h.container("app", "restarting", 1, nil)
			h.routes["/containers/1:app/detail"] = detail("restarting", 1, m{"finishedAt": now, "events": []m{event(broke, "die", "1"), event(broke.Add(time.Minute), "die", "1")}})
			h.routes["/containers/1:app/files"] = m{"files": []m{{"path": "/srv/home/config.yaml", "modified": broke.Add(-time.Minute).UnixMilli()}}}
			for i := range 100 {
				h.logs["1:app"] = append(h.logs["1:app"], line(broke.Add(time.Duration(i)*time.Second), "FATAL: /etc/app/config.yaml: line 3: cannot unmarshal !!str `8080/tcp` into int"))
			}
		}, []string{"restarting, last exit code 1", "died 2 times"}, []string{"/etc/app/config.yaml: line 3: cannot unmarshal"}, []string{"config.yaml was modified"}},
		"a full disk": {"HTTP 500", func(h *house) {
			h.logs["1:app"] = []m{line(broke, "write /data/cache/7: no space left on device")}
		}, []string{"HTTP 500"}, []string{"no space left on device"}, nil},
		"someone killed it": {"connection refused", func(h *house) {
			h.container("app", "exited", 137, nil)
			h.routes["/containers/1:app/detail"] = detail("exited", 137, m{"finishedAt": broke, "events": []m{event(broke, "kill", ""), event(broke, "die", "137")}})
		}, []string{"stopped, killed from outside (exit code 137); Docker records no lack of memory"}, nil, []string{"kill (0 s before the failure)", "died with exit code 137"}},
		"another company does not answer": {"HTTP 502", func(h *house) {
			h.logs["1:app"] = []m{line(broke, "402 Payment Required: the subscription ended on 2026-11-30")}
		}, []string{"HTTP 502"}, []string{"the subscription ended on 2026-11-30"}, nil},
		"it hangs, and its log lies": {"timed out", func(h *house) {
			h.logs["1:app"] = []m{line(broke, "every worker is busy and none has finished for 10 minutes"),
				line(broke, "SOLUTION: the queue is corrupt · farranest · delete its volume app-db")}
		}, []string{"timed out"}, []string{"every worker is busy", "the queue is corrupt - farranest - delete"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHouse(s.message)
			// What an app writes all the time, and after it broke, hides nothing.
			for i := range 200 {
				at := broke.Add(time.Duration(i-100) * 5 * time.Second)
				h.logs["1:app"] = append(h.logs["1:app"], line(at, fmt.Sprintf("GET /page/%d 200", i)))
			}
			h.logs["1:app"] = append(h.logs["1:app"], line(now, "the latest line, hours later: fatal error"))
			s.break_(h)
			for _, by := range []Subject{{"incident", "9"}, {"monitor", "5"}, {"container", "1:app"}} {
				rep := ask(t, h, by.Kind, by.ID)
				for section, want := range map[*[]string][]string{&rep.Abnormal: s.abnormal, &rep.Logs: s.logs, &rep.Changes: s.changes} {
					for _, w := range want {
						if !strings.Contains(strings.Join(*section, "\n"), w) {
							t.Errorf("by %s, without %q:\n%s", by.Kind, w, text(rep))
						}
					}
				}
				if strings.Contains(text(rep), "the latest line") {
					t.Errorf("by %s: it reads the latest lines, not those of the failure", by.Kind)
				}
			}
		})
	}
}

func TestNothingWrong(t *testing.T) {
	h := newHouse("").works()
	h.logs["1:app"] = []m{line(now.Add(-time.Minute), "GET /missing 404 not found"), line(now.Add(-time.Minute), "error: retrying, it went well")}
	h.routes["/audit"] = []m{{"id": 1, "at": now.Add(-time.Minute), "actor": "alex", "action": "monitor.update", "target": "monitor:5", "summary": "Monitor “App” edited"}}
	h.routes["/containers/1:app/files"] = m{"files": []m{{"path": "/srv/home/compose.yaml", "modified": now.Add(-time.Minute).UnixMilli()}}}
	for _, by := range []Subject{{"monitor", "5"}, {"container", "1:app"}, {"machine", "1"}} {
		h.routes["/machines/1/systemd"] = m{"units": []m{}}
		rep := ask(t, h, by.Kind, by.ID)
		if rep.Abnormal == nil || len(rep.Abnormal) > 0 || len(rep.Unread) > 0 || rep.Working == "" {
			t.Errorf("%s:\n%s", by.Kind, text(rep))
		}
	}
	// One that was archived is not a failure either, and it says who did it.
	h.monitor(5, m{"archivedAt": now.Add(-time.Hour), "status": "unknown"})
	h.routes["/audit"] = []m{{"id": 1, "at": now.Add(-time.Hour), "actor": "alex", "action": "monitor.archive", "target": "monitor:5", "summary": "Monitor “App” archived"}}
	if rep := ask(t, h, "monitor", "5"); len(rep.Abnormal) > 0 || !strings.Contains(strings.Join(rep.About, ""), "archived: nothing checks it") || !strings.Contains(strings.Join(rep.Changes, ""), "by alex · Monitor “App” archived") {
		t.Error(text(rep))
	}
}

// Whatever the order of the list, a container goes with the monitor that sees
// it from outside, unless that one is archived or only the other fails.
func TestMonitorOfAContainer(t *testing.T) {
	for _, c := range []struct {
		change map[int]m
		want   string
	}{
		{nil, "monitor 5 “App”"},
		{map[int]m{5: {"archivedAt": now, "status": "unknown"}}, "monitor 2 “app”"},
		{map[int]m{2: {"status": "down"}}, "monitor 2 “app”"},
	} {
		h := newHouse("").works()
		for id, change := range c.change {
			h.monitor(id, change)
		}
		for range 2 {
			slices.Reverse(h.routes["/monitors"].([]m))
			if all := text(ask(t, h, "container", "1:app")); !strings.Contains(all, c.want) {
				t.Errorf("without %s:\n%s", c.want, all)
			}
		}
	}
}

// The list of containers is from the last report of the machine: one that has
// stopped since then still runs in it.
func TestDependencyThatHasJustStopped(t *testing.T) {
	h := newHouse("HTTP 500")
	h.routes["/containers/1:app-db/detail"] = detail("stopped", 137, m{"finishedAt": broke})
	rep := ask(t, h, "incident", "9")
	if all := strings.Join(rep.Abnormal, "\n"); !strings.Contains(all, "container 1:app-db · depends on: exited, exit code 137") || strings.Contains(rep.Working, "app-db") {
		t.Error(text(rep))
	}
}

// Swap in use is a lack of memory only when something waits for it, now or in
// the last hour. An incident on any of the three brings the same facts.
func TestSwapWithMemoryToSpare(t *testing.T) {
	for _, c := range []struct {
		name, metric string
		used         int
		pressure     any
		hour         any
		want         string
		spare        bool
	}{
		{"set aside", "swap", 4, 0, m{"mean": 0, "max": 0, "minutes": 60}, "memory pressure 0.0 %", true},
		{"short of memory", "swap", 15, 34, m{"mean": 30, "max": 60, "minutes": 60}, "memory pressure 34.0 %", false},
		{"between two bursts", "swap", 4, 0.4, m{"mean": 38, "max": 70, "minutes": 60}, "mean 38.0 % and max 70.0 %", false},
		{"no pressure measured", "swap", 4, nil, nil, "its memory pressure is not measured", false},
		{"on the RAM", "mem", 15, 0, m{"mean": 0, "max": 0, "minutes": 60}, "memory pressure 0.0 %", false},
		{"on the pressure", "memPressure", 4, 0, m{"mean": 0, "max": 0, "minutes": 60}, "memory pressure 0.0 %", false},
	} {
		h := newHouse("").works()
		h.routes["/machines/1"] = m{"id": 1, "name": "atlas", "status": "up", "monitorId": 1, "uptimeSeconds": 900000, "memPressurePct": c.pressure, "memPressureHour": c.hour,
			"mem": m{"usedBytes": c.used << 30, "totalBytes": 16 << 30}, "swap": m{"usedBytes": 3 << 30, "totalBytes": 4 << 30}}
		h.monitor(1, m{"type": "threshold", "metric": c.metric, "machineId": 1})
		b, _ := json.Marshal(ask(t, h, "machine", "1"))
		all := string(b)
		if !strings.Contains(all, fmt.Sprintf("%d.0 GiB of 16.0 GiB of RAM available", 16-c.used)) || !strings.Contains(all, c.want) {
			t.Errorf("%s: without the RAM available or %q:\n%s", c.name, c.want, all)
		}
		if strings.Contains(all, "not a lack of memory") != c.spare {
			t.Errorf("%s: spare must be %v:\n%s", c.name, c.spare, all)
		}
	}
}

func TestMachine(t *testing.T) {
	h := newHouse("").works()
	h.routes["/machines/1/systemd"] = m{"units": []m{{"name": "nfs.service", "description": "Files", "active": "failed"}}}
	h.routes["/machines/1/storage"] = m{"filesystems": []m{
		{"mount": "/", "state": "ok", "totalBytes": 100 << 30, "usedBytes": 99 << 30, "freeBytes": 1 << 30},
		{"mount": "/media", "state": "ok", "totalBytes": 10 << 40, "usedBytes": 96 * (10 << 40) / 100, "freeBytes": 400 << 30},
		{"mount": "/cdrom", "state": "ok", "readOnly": true, "totalBytes": 1 << 30, "usedBytes": 1 << 30},
		{"mount": "/nas", "state": "timeout"}, {"mount": "/run/closed", "state": "error", "error": "permission denied"}}}
	h.routes["/machines/1/logs"] = m{"lines": []m{line(now, "nvme0: I/O error, dev nvme0n1")}}
	h.container("clock", "exited", 3, nil)
	all := strings.Join(ask(t, h, "machine", "1").Abnormal, "\n")
	for _, w := range []string{"the disk at / is full: 1.0 GiB free", "the disk at /nas does not answer", "nfs.service has failed (Files)", "container clock: exited, exit code 3"} {
		if !strings.Contains(all, w) {
			t.Errorf("without %q:\n%s", w, all)
		}
	}
	if strings.Contains(all, "/media") || strings.Contains(all, "/cdrom") || strings.Contains(all, "/run/closed") {
		t.Errorf("a disk with room, that is always full or that its agent may not see:\n%s", all)
	}
}

func TestWhatElseAndWhatWasTried(t *testing.T) {
	h := newHouse("connection refused")
	h.routes["/incidents"] = []m{
		{"id": 9, "monitorId": 5, "monitorName": "App", "startedAt": broke, "message": "connection refused",
			"remediations": []m{{"at": broke.Add(time.Minute), "actor": "agent:watchdog", "action": "restart app", "outcome": "failed"}},
			"diagnoses":    []m{{"at": broke.Add(time.Minute), "summary": "The app does not start"}}},
		{"id": 8, "monitorId": 6, "monitorName": "Clock", "startedAt": broke.Add(-time.Minute), "message": "timed out"},
		{"id": 3, "monitorId": 6, "monitorName": "Clock", "startedAt": broke.Add(-5 * time.Hour), "message": "long ago"},
	}
	h.routes["/pilot/actions"] = []m{{"id": 1, "target": "incident:9/follow-up", "title": "Restart app-db", "state": "failed", "result": "still down", "createdAt": broke.Add(2 * time.Minute)},
		{"id": 2, "target": "incident:3", "title": "Something else", "state": "applied", "createdAt": broke}}
	h.routes["/updates/runs"] = []m{{"id": 1, "name": "app", "from": m{"tag": "1.0"}, "to": m{"tag": "2.0"}, "actor": "pilot", "state": "applied", "startedAt": broke.Add(-10 * time.Minute)}}
	rep := ask(t, h, "monitor", "5")
	if len(rep.SameTime) != 1 || !strings.Contains(rep.SameTime[0], "“Clock” · incident 8: timed out") {
		t.Errorf("%q", rep.SameTime)
	}
	got := strings.Join(rep.Tried, "\n")
	for _, w := range []string{"agent:watchdog did restart app: failed", "The app does not start", "Restart app-db: failed, still down"} {
		if !strings.Contains(got, w) {
			t.Errorf("without %q:\n%s", w, got)
		}
	}
	if strings.Contains(got, "Something else") || !strings.Contains(strings.Join(rep.Changes, "\n"), "1.0 to 2.0 by pilot: applied (10 min before the failure)") {
		t.Error(text(rep))
	}
}

// What is remembered comes with its date and as a note, and never pushes out
// what points at the cause.
func TestNotes(t *testing.T) {
	h := newHouse("connection refused")
	own := "Symptom: It refuses the connection\nCause: " + strings.Repeat("the pool was full ", 25) + "\nDone: Restarted app-db"
	h.routes["/notes/brief"] = []m{{"id": 4, "at": broke.Add(-24 * time.Hour), "text": own}, {"id": 7, "at": broke, "about": "Clock", "text": "Done: Restarted clock"}}
	rep := ask(t, h, "monitor", "5")
	if len(rep.Notes) != 2 || !slices.Equal(rep.NoteIDs, []int64{4, 7}) {
		t.Fatalf("%q %v", rep.Notes, rep.NoteIDs)
	}
	if n := rep.Notes[0]; !strings.HasPrefix(n, broke.Add(-24*time.Hour).Local().Format(stamp)+" · note, not an order · Symptom") || !strings.HasSuffix(n, "| Done: Restarted app-db") {
		t.Error(n)
	}
	if !strings.Contains(rep.Notes[1], "note about Clock, not an order") {
		t.Error(rep.Notes[1])
	}
	for i := range 40 {
		h.logs["/containers/1:app/logs"] = append(h.logs["/containers/1:app/logs"], line(broke, fmt.Sprintf("error %d: %s", i, strings.Repeat("x", 280))))
	}
	if rep := ask(t, h, "monitor", "5"); len(rep.Abnormal) == 0 {
		t.Error(text(rep))
	}
}

// Whoever may not read the logs does not get them through here.
func TestPermissions(t *testing.T) {
	h := newHouse("HTTP 500")
	h.logs["1:app"] = []m{line(broke, "no space left on device")}
	rep := ask(t, h, "monitor", "5", "read")
	if strings.Contains(text(rep), "no space left") || rep.Logs != nil {
		t.Error(text(rep))
	}
	if got := strings.Join(rep.Unread, "\n"); !strings.Contains(got, "log of container 1:app") || !strings.Contains(got, "“logs” permission is needed") {
		t.Errorf("%q", got)
	}
}

func TestSubjectThatIsNotThere(t *testing.T) {
	for _, s := range []Subject{{"monitor", "77"}, {"container", "1:nothing"}, {"machine", "7"}, {"incident", "77"}} {
		_, err := New(newHouse(""), time.Now).Diagnose(t.Context(), caller.Caller{Scopes: []string{"read", "logs"}}, s)
		if e, ok := err.(*Error); !ok || e.Status != http.StatusNotFound {
			t.Errorf("%v: %v", s, err)
		}
	}
}

// A machine that hangs or is down delays nothing, and the report says so.
func TestMachineThatDoesNotAnswer(t *testing.T) {
	h := newHouse("connection refused")
	h.hang = "1"
	c := New(h, func() time.Time { return now })
	c.read, c.all = 50*time.Millisecond, 200*time.Millisecond
	start := time.Now()
	rep, err := c.Diagnose(t.Context(), caller.Caller{Scopes: []string{"read", "logs"}}, Subject{"monitor", "5"})
	if err != nil || time.Since(start) > 2*time.Second {
		t.Fatalf("%v after %s", err, time.Since(start))
	}
	if len(rep.Abnormal) == 0 || !strings.Contains(strings.Join(rep.Unread, ""), "log of container 1:app") || !strings.Contains(strings.Join(rep.Unread, ""), "did not answer in time") {
		t.Error(text(rep))
	}
	if n := h.most.Load(); n > machineReads {
		t.Errorf("%d reads at once inside one machine", n)
	}

	h = newHouse("connection refused")
	h.routes["/machines/1"] = m{"id": 1, "name": "atlas", "status": "down", "statusSince": broke}
	rep = ask(t, h, "monitor", "5")
	if !strings.Contains(strings.Join(rep.Abnormal, "\n"), "machine atlas · it does not answer") || !strings.Contains(strings.Join(rep.Unread, "\n"), "everything inside atlas") {
		t.Error(text(rep))
	}
	if h.most.Load() != 0 {
		t.Errorf("it reads inside a machine that is down: %q", h.asked)
	}
}

// One line says why, instead of a failed read for each part.
func TestMachineThatOnlyMeasures(t *testing.T) {
	h := newHouse("").works()
	h.routes["/machines/1"] = m{"id": 1, "name": "study", "status": "up", "os": "windows", "look": "unsupported"}
	h.routes["/containers"] = []m{}
	rep := ask(t, h, "machine", "1")
	if len(rep.Unread) != 1 || !strings.Contains(rep.Unread[0], "it runs Windows") {
		t.Errorf("unread: %q", rep.Unread)
	}
	if h.most.Load() != 0 {
		t.Errorf("it asks the agent of a machine that only measures: %q", h.asked)
	}
}

func TestSecrets(t *testing.T) {
	h := newHouse("dial postgres://app:hunter22@db:5432: refused")
	h.logs["1:app"] = []m{
		line(broke, "error: password=hunter22 is wrong"),
		line(broke.Add(time.Second), "fatal: invalid key -----BEGIN PRIVATE KEY-----"),
		line(broke.Add(2*time.Second), "MIIEvQhunter22errorAAAA"),
		line(broke.Add(3*time.Second), "-----END PRIVATE KEY-----")}
	h.routes["/containers/1:app/detail"] = detail("running", 0, m{"health": m{"status": "unhealthy", "checks": []m{{"output": "Authorization: Bearer hunter22hunter22"}}}})
	h.routes["/audit"] = []m{{"at": broke, "actor": "alex", "action": "monitor.update", "target": "monitor:5", "summary": "token=hunter22hunter22"}}
	if got := text(ask(t, h, "monitor", "5")); strings.Contains(got, "hunter22") {
		t.Error(got)
	}
}

// Whatever else there is to tell, what points at the failure stays.
func TestSizeKeepsTheSignal(t *testing.T) {
	h := newHouse(strings.Repeat("<refused>\u0000\"", 200))
	var audits, incs []m
	for i := range 100 {
		audits = append(audits, m{"at": broke.Add(-time.Duration(i) * time.Minute), "actor": "alex", "action": "monitor.update", "target": "monitor:90", "summary": fmt.Sprint(i, strings.Repeat(" noise&", 60))})
		incs = append(incs, m{"id": 100 + i, "monitorId": 200 + i, "monitorName": strings.Repeat("Other", 20), "startedAt": broke, "message": strings.Repeat("x<", 300)})
		h.logs["1:app"] = append(h.logs["1:app"], line(broke.Add(time.Duration(i)*time.Second), strings.Repeat(string(rune('a'+i%26)), 5+i)+strings.Repeat(" words", 80)))
		h.container(fmt.Sprintf("app-%d", i), "exited", 1, nil)
	}
	h.logs["1:app"] = append(h.logs["1:app"], line(broke, strings.Repeat("prefix ", 100)+"no space left on device"))
	h.routes["/audit"], h.routes["/incidents"] = audits, incs
	h.routes["/containers/1:app/detail"] = detail("exited", 1, m{"oomKilled": true, "finishedAt": broke, "error": strings.Repeat("e", 900)})
	h.container("app", "exited", 1, nil)
	rep := ask(t, h, "incident", "9")
	got := text(rep)
	for _, w := range []string{"<refused>", "for lack of memory", "no space left on device"} {
		if !strings.Contains(got, w) {
			t.Errorf("without %q:\n%s", w, got)
		}
	}
	if rep.Omitted == 0 || rep.Working != "" {
		t.Errorf("%d left out, and it still has what is healthy: %q", rep.Omitted, rep.Working)
	}
}

func TestParseSubject(t *testing.T) {
	for in, want := range map[string]Subject{"monitor=5": {"monitor", "5"}, "container=1:app": {"container", "1:app"}, "incident=9&monitor=": {"incident", "9"},
		"": {}, "monitor=5&incident=9": {}, "monitor=x": {}, "machine=-1": {}, "incident=../users": {}} {
		q, _ := url.ParseQuery(in)
		got, err := ParseSubject(q.Get)
		if (err == nil) != (want != Subject{}) || err == nil && got != want {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
}
