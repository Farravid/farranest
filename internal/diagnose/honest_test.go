package diagnose

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/fleet"
)

// The report never says what it has not checked: "I don't know" and "it is
// fine" are different answers.

// newest answers a search as the real one does: the newest lines of the
// stretch, of the last tail lines of the log if it is not 0, saying so.
type newest struct {
	*house
	tail int
}

func (n newest) Do(ctx context.Context, c caller.Caller, method, path string, body any, hd map[string]string) (int, json.RawMessage, error) {
	st, b, err := n.house.Do(ctx, c, method, path, body, hd)
	if err != nil || st != 200 || !strings.Contains(path, "/logs/search") {
		return st, b, err
	}
	u, _ := url.Parse(path)
	var out struct {
		Lines []m `json:"lines"`
	}
	json.Unmarshal(b, &out)
	ans := m{"truncated": false, "note": "Looked through the last 50000 lines of the log"}
	if n.tail > 0 {
		all := n.logs[strings.TrimSuffix(strings.TrimPrefix(u.Path, "/api/v1/containers/"), "/logs/search")]
		from := all[max(0, len(all)-n.tail)]["t"].(int64)
		kept := []m{}
		for _, l := range out.Lines {
			if int64(l["t"].(float64)) >= from {
				kept = append(kept, l)
			}
		}
		out.Lines = kept
		ans["truncated"], ans["note"] = true, fmt.Sprintf("Looked through the last %d lines of the log", n.tail)
	}
	if most, _ := strconv.Atoi(u.Query().Get("lines")); len(out.Lines) > most {
		out.Lines, ans["truncated"] = out.Lines[len(out.Lines)-most:], true
	}
	ans["lines"] = out.Lines
	b, _ = json.Marshal(ans)
	return 200, b, nil
}

func askOf(t *testing.T, d caller.Doer, kind, id string) *Report {
	t.Helper()
	rep, err := New(d, func() time.Time { return now }).Diagnose(t.Context(), caller.Caller{Scopes: []string{"read", "logs"}}, Subject{kind, id})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func joined(s []string) string { return strings.Join(s, "\n") }

func TestLogOfAnAppThatWritesALot(t *testing.T) {
	h := newHouse("HTTP 500")
	for i := -100; i < 3000; i++ {
		at := broke.Add(time.Duration(i) * 100 * time.Millisecond)
		h.logs["1:app"] = append(h.logs["1:app"], line(at, "GET /page/"+strings.Repeat("a", 1+(i+100)%7)))
		if i == 0 {
			h.logs["1:app"] = append(h.logs["1:app"], line(at, "FATAL: no space left on device"))
		}
	}
	rep := askOf(t, newest{h, 0}, "incident", "9")
	if !strings.Contains(joined(rep.Logs), "no space left") {
		t.Error(text(rep))
	}
	// What did not fit of the minutes that follow is said, with its times.
	if got := joined(rep.Unread); !strings.Contains(got, "log of container 1:app, "+broke.Add(time.Second).Local().Format(stamp)+" to ") || !strings.Contains(got, "too many lines") {
		t.Errorf("%q", rep.Unread)
	}
}

// Docker's answer always has a note, also when nothing is missing.
func TestNoteOfASearchThatWasEnough(t *testing.T) {
	h := newHouse("HTTP 500")
	h.logs["1:app"] = []m{line(broke, "error: x")}
	if rep := askOf(t, newest{h, 0}, "incident", "9"); strings.Contains(joined(rep.Unread), "log of") {
		t.Errorf("%q", rep.Unread)
	}
}

// The log does not reach back to the failure: a new container, or too many
// lines since then.
func TestLogThatDoesNotReachTheFailure(t *testing.T) {
	h := newHouse("HTTP 500")
	h.logs["1:app"] = []m{line(broke.Add(20*time.Minute), "starting"), line(now.Add(-time.Minute), "FATAL: no space left on device")}
	for name, d := range map[string]caller.Doer{"new container": h, "long log": newest{h, 1}} {
		rep := askOf(t, d, "incident", "9")
		got := joined(rep.Logs)
		if !strings.Contains(got, "no lines found of the moment of the failure") || !strings.Contains(got, now.Add(-time.Minute).Local().Format(stamp)+" · container 1:app · latest lines: FATAL: no space left") {
			t.Errorf("%s:\n%s", name, text(rep))
		}
		if name == "long log" && !strings.Contains(joined(rep.Unread), "Looked through the last 1 lines") {
			t.Errorf("%s: %q", name, rep.Unread)
		}
	}
}

func TestLinesThatDifferInANumber(t *testing.T) {
	h := newHouse("HTTP 502")
	for i := range 60 {
		at := broke.Add(time.Duration(i-60) * 10 * time.Second)
		h.logs["1:app"] = append(h.logs["1:app"], line(at, at.Format(time.RFC3339)+" GET /api/items 200 in 12ms request 9f86d081884c7d65"+fmt.Sprintf("%04x", i)))
	}
	h.logs["1:app"] = append(h.logs["1:app"], line(broke, "GET /api/items 502 in 30001ms"),
		line(broke.Add(-time.Minute), "backup finished with status 0"), line(broke, "backup finished with status 28"))
	got := joined(ask(t, h, "incident", "9").Logs)
	for _, w := range []string{" 502 ", "status 0", "status 28", "(×60) "} {
		if !strings.Contains(got, w) {
			t.Errorf("without %q:\n%s", w, got)
		}
	}

	// Of a progress, how far it got; and it hides no other error.
	h = newHouse("HTTP 500")
	for i := range 23 {
		h.logs["1:app"] = append(h.logs["1:app"], line(broke.Add(time.Duration(i-40)*time.Second), fmt.Sprintf("loading the index into memory: %d of 40 MB", i)),
			line(broke.Add(time.Duration(i-30)*time.Second), fmt.Sprintf("error: try %d", i)))
	}
	h.logs["1:app"] = append(h.logs["1:app"], line(broke.Add(-10*time.Minute), "error: the index is not valid"))
	got = joined(ask(t, h, "incident", "9").Logs)
	for _, w := range []string{": 0 of 40", "(and 21 more with other numbers) loading the index into memory: 22 of 40", "try 22", "the index is not valid"} {
		if !strings.Contains(got, w) {
			t.Errorf("without %q:\n%s", w, got)
		}
	}
	if strings.Contains(got, ": 11 of 40") {
		t.Error(got)
	}
}

func TestRepeatedLineHasTheTimeOfTheFailure(t *testing.T) {
	h := newHouse("HTTP 500")
	h.logs["1:app"] = []m{line(broke.Add(-14*time.Minute), "error: no space left on device"), line(broke, "error: no space left on device")}
	if got := joined(ask(t, h, "incident", "9").Logs); !strings.Contains(got, broke.Local().Format(stamp)+" · container 1:app · (×2) error") {
		t.Error(got)
	}
}

// What its machine last said of a container counts when nobody can look inside.
func TestBrokenContainerThatCanNotBeRead(t *testing.T) {
	for name, c := range map[string]struct {
		state  string
		exit   int
		more   m
		scopes []string
		want   string
	}{
		"stopped":          {"exited", 137, nil, []string{"read"}, "exited, exit code 137"},
		"unhealthy":        {"running", 0, m{"health": "unhealthy"}, []string{"read"}, "running, unhealthy"},
		"looking is off":   {"exited", 137, nil, []string{"read", "logs"}, "exited, exit code 137"},
		"nothing is wrong": {"running", 0, nil, []string{"read"}, ""},
	} {
		h := newHouse("").works()
		h.container("clock", c.state, c.exit, c.more)
		rep := ask(t, h, "container", "1:clock", c.scopes...)
		if len(rep.Unread) == 0 || (c.want == "") != (len(rep.Abnormal) == 0) || !strings.Contains(joined(rep.Abnormal), c.want) {
			t.Errorf("%s:\n%s", name, text(rep))
		}
		// Nobody knows since when, so nothing is before nor after it.
		if strings.Contains(text(rep), "the failure") {
			t.Errorf("%s:\n%s", name, text(rep))
		}
	}
}

func TestDisksItCouldNotSee(t *testing.T) {
	h := newHouse("HTTP 500")
	seen := m{"mount": "/", "state": "ok", "totalBytes": 100 << 30, "usedBytes": 40 << 30, "freeBytes": 60 << 30}
	closed := m{"mount": "/srv/data", "state": "error", "error": "permission denied"}
	h.routes["/machines/1/storage"] = m{"filesystems": []m{seen, closed}}
	rep := ask(t, h, "incident", "9")
	if !strings.Contains(rep.Working, "room in the disk at /;") && !strings.HasSuffix(rep.Working, "room in the disk at /") || !strings.Contains(joined(rep.Unread), "1 mounts of atlas") {
		t.Error(text(rep))
	}
	h.routes["/machines/1/storage"] = m{"filesystems": []m{closed}}
	if rep := ask(t, h, "incident", "9"); strings.Contains(rep.Working, "disk") {
		t.Error(rep.Working)
	}
}

// radarr goes through gluetun's network, so its monitor depends on gluetun's.
func TestTheContainerOfWhatItDependsOn(t *testing.T) {
	for _, project := range []string{"home", "vpn"} {
		h := newHouse("").works()
		h.routes["/containers"] = []m{ct("gluetun", "running", 0, m{"composeProject": project, "monitorId": 21, "serviceId": 4}), ct("radarr", "restarting", 1, m{"monitorId": 20, "serviceId": 3})}
		h.routes["/monitors"] = []m{
			{"id": 20, "name": "radarr", "type": "docker", "target": "radarr", "status": "down", "statusSince": broke, "lastMessage": "restarting", "parentIds": []int{1, 21}},
			{"id": 21, "name": "gluetun", "type": "docker", "target": "gluetun", "status": "up", "parentIds": []int{1}},
			{"id": 22, "name": "Radarr", "type": "http", "target": "http://atlas:7878/", "status": "up", "parentIds": []int{20, 21}},
			{"id": 23, "name": "Films", "type": "http", "target": "http://atlas:7878/films", "status": "up", "serviceId": 3, "parentIds": []int{21}}}
		h.routes["/containers/1:gluetun/detail"] = detail("running", 0, nil)
		h.routes["/containers/1:radarr/detail"] = detail("restarting", 1, nil)
		h.logs["1:radarr"] = []m{line(broke, "FATAL: database is locked")}
		for _, id := range []string{"20", "22", "23"} {
			if rep := ask(t, h, "monitor", id); !strings.Contains(joined(rep.About), "container 1:radarr") || !strings.Contains(joined(rep.Logs), "database is locked") {
				t.Errorf("monitor %s, gluetun in %s:\n%s", id, project, text(rep))
			}
		}
		if rep := ask(t, h, "container", "1:gluetun"); !strings.Contains(joined(rep.About), "monitor 21") || len(rep.Abnormal) > 0 {
			t.Errorf("gluetun in %s:\n%s", project, text(rep))
		}
	}
}

func TestStoppedNeighbour(t *testing.T) {
	for name, c := range map[string]struct {
		works    bool
		stopped  time.Time
		abnormal bool
	}{
		"of an app that works":         {true, now.Add(-30 * 24 * time.Hour), false},
		"long before the failure":      {false, now.Add(-30 * 24 * time.Hour), false},
		"at the moment of the failure": {false, broke.Add(-time.Minute), true},
		"nobody knows when":            {false, time.Time{}, false},
	} {
		h := newHouse("HTTP 500")
		if c.works {
			h.works()
		}
		h.container("app-old", "exited", 143, nil)
		if !c.stopped.IsZero() {
			h.routes["/containers/1:app-old/detail"] = detail("exited", 143, m{"finishedAt": c.stopped})
		}
		rep := ask(t, h, "monitor", "5")
		if got := strings.Contains(joined(rep.Abnormal), "app-old"); got != c.abnormal {
			t.Errorf("%s:\n%s", name, text(rep))
		}
		if !c.abnormal && !strings.Contains(joined(rep.Depends), "container 1:app-old · same project: exited, exit code 143") {
			t.Errorf("%s:\n%s", name, text(rep))
		}
	}
	// Nor is it a failure of its machine.
	h := newHouse("").works()
	h.routes["/machines/1/systemd"] = m{"units": []m{}}
	h.container("app-old", "exited", 143, nil)
	if rep := ask(t, h, "machine", "1"); len(rep.Abnormal) > 0 || !strings.Contains(joined(rep.Depends), "app-old") {
		t.Error(text(rep))
	}
}

func TestDeathsOfAnAppThatWorks(t *testing.T) {
	h := newHouse("").works()
	var asked, alone []m
	for i := range 3 {
		at := now.Add(time.Duration(i*10-40) * time.Minute)
		asked = append(asked, event(at, "kill", ""), event(at, "die", "0"), event(at, "restart", ""))
		alone = append(alone, event(at, "die", "1"))
	}
	h.routes["/containers/1:app/detail"] = detail("running", 0, m{"events": asked, "restartCount": 7})
	if rep := ask(t, h, "monitor", "5"); len(rep.Abnormal) > 0 || !strings.Contains(joined(rep.About), "restarted it 7 times") {
		t.Error(text(rep))
	}
	h.routes["/containers/1:app/detail"] = detail("running", 0, m{"events": alone, "eventsSince": now.Add(-20 * time.Hour).UnixMilli()})
	if rep := ask(t, h, "monitor", "5"); !strings.Contains(joined(rep.Abnormal), "it died 3 times since "+now.Add(-recent).Local().Format(stamp)) {
		t.Error(text(rep))
	}
}

// What happens today is no cause of an incident that ended days ago.
func TestIncidentThatIsOver(t *testing.T) {
	h := newHouse("").works()
	old := now.Add(-5 * 24 * time.Hour)
	h.routes["/incidents/9"] = m{"id": 9, "monitorId": 5, "monitorName": "App", "status": "down", "startedAt": old, "endedAt": old.Add(10 * time.Minute), "message": "HTTP 500"}
	var es []m
	for i := range 4 {
		es = append(es, event(now.Add(time.Duration(i-10)*time.Minute), "die", "1"))
	}
	h.routes["/containers/1:app/detail"] = detail("running", 0, m{"events": es})
	rep := ask(t, h, "incident", "9")
	if len(rep.Abnormal) > 0 || !strings.Contains(joined(rep.Unread), "events of container 1:app before") {
		t.Error(text(rep))
	}

	h.routes["/containers/1:app/detail"] = detail("exited", 1, m{"finishedAt": now.Add(-time.Minute)})
	for _, l := range ask(t, h, "incident", "9").Abnormal {
		if !strings.Contains(l, "now, not during the incident: ") {
			t.Error(l)
		}
	}

	ended := now.Add(-2 * time.Hour)
	h.routes["/incidents/9"] = m{"id": 9, "monitorId": 5, "startedAt": broke, "endedAt": ended, "message": "HTTP 500"}
	es = append([]m{event(broke, "die", "1"), event(broke.Add(time.Minute), "die", "1"), event(broke.Add(2*time.Minute), "die", "1")}, es...)
	h.routes["/containers/1:app/detail"] = detail("running", 0, m{"events": es, "eventsSince": now.Add(-20 * time.Hour).UnixMilli()})
	if rep := ask(t, h, "incident", "9"); !strings.Contains(joined(rep.Abnormal), "it died 3 times between "+broke.Add(-recent).Local().Format(stamp)+" and ") {
		t.Error(text(rep))
	}
}

func TestEventsThatCouldNotBeRead(t *testing.T) {
	h := newHouse("HTTP 500")
	h.routes["/containers/1:app/detail"] = detail("running", 0, m{"note": "The Docker socket proxy does not let Farranest read events: it needs EVENTS=1"})
	if rep := ask(t, h, "incident", "9"); !strings.Contains(joined(rep.Unread), "events of container 1:app · The Docker socket proxy") {
		t.Errorf("%q", rep.Unread)
	}
}

func TestNames(t *testing.T) {
	for in, want := range map[string]bool{"Container db restarted": true, "“db” edited": true, "It stopped db.": true, "1:db": true,
		"Container app-db restarted": false, "dbs": false, "image library/db pulled": false, "my.db": false, "db_old": false} {
		if names(in, "db") != want {
			t.Errorf("%q: %v", in, !want)
		}
	}
	r := &run{subject: subject{container: &fleet.ContainerView{ID: "1:app", Name: "app"}}}
	if r.mine("container:2:app", "Restarted app") || !r.mine("container:1:app", "") || !r.mine("runbook:3", "Restarted app") {
		t.Error("the container of another machine is not this one")
	}
}

// slow takes a while for each read inside a machine.
type slow struct {
	*house
	each time.Duration
}

func (s slow) Do(ctx context.Context, c caller.Caller, method, path string, body any, hd map[string]string) (int, json.RawMessage, error) {
	if strings.Contains(path, "/detail") || strings.Contains(path, "/logs") || strings.Contains(path, "/files") || strings.Contains(path, "/storage") {
		time.Sleep(s.each)
	}
	return s.house.Do(ctx, c, method, path, body, hd)
}

// The subject goes first, and waiting for a turn is not a machine that does
// not answer.
func TestSlowMachineWithManyContainers(t *testing.T) {
	h := newHouse("HTTP 500")
	h.logs["1:app"] = []m{line(broke, "no space left on device")}
	for i := range 8 {
		name := fmt.Sprintf("app-w%d", i)
		h.container(name, "running", 0, nil)
		h.routes["/containers/1:"+name+"/detail"] = detail("running", 0, nil)
	}
	c := New(slow{h, 100 * time.Millisecond}, func() time.Time { return now })
	c.read, c.all = 400*time.Millisecond, 600*time.Millisecond
	rep, err := c.Diagnose(t.Context(), caller.Caller{Scopes: []string{"read", "logs"}}, Subject{"incident", "9"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(joined(rep.Logs), "no space left") || !strings.Contains(joined(rep.Unread), "there was no turn to read it") {
		t.Error(text(rep))
	}
}

func TestOneKeyDoesNotTakeEveryTurn(t *testing.T) {
	h := newHouse("HTTP 500")
	h.routes["/machines/1/systemd"] = m{"units": []m{}}
	h.logs["1:app"] = []m{line(broke, "no space left on device")}
	c := New(slow{h, 50 * time.Millisecond}, func() time.Time { return now })
	c.read, c.all = 500*time.Millisecond, 1250*time.Millisecond
	var stop, refused atomic.Bool
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			for !stop.Load() {
				_, err := c.Diagnose(context.Background(), caller.Caller{KeyID: 1, Scopes: []string{"read"}}, Subject{"machine", "1"})
				if e, ok := err.(*Error); ok && e.Status == 429 {
					refused.Store(true)
				}
			}
		})
	}
	time.Sleep(200 * time.Millisecond)
	rep, err := c.Diagnose(t.Context(), caller.Caller{KeyID: 2, Scopes: []string{"read", "logs"}}, Subject{"incident", "9"})
	time.Sleep(c.all)
	stop.Store(true)
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(joined(rep.Logs), "no space left") {
		t.Error(text(rep))
	}
	if !refused.Load() {
		t.Error("40 at once and none was told to wait")
	}
}

// Asked between two deaths, a container that dies all the time is running, and
// podman may keep no events: only its counter tells.
func TestLoopWithoutEvents(t *testing.T) {
	h := newHouse("connection refused")
	h.routes["/containers/1:app/detail"] = detail("running", 0, m{"startedAt": now, "restartCount": 60})
	if rep := ask(t, h, "incident", "9"); !strings.Contains(joined(rep.Abnormal), "container 1:app · it started again then (3 h after the failure); Docker has restarted it 60 times") {
		t.Error(text(rep))
	}
	// The same number in one that has not started since long before is history.
	h.routes["/containers/1:app/detail"] = detail("running", 0, m{"restartCount": 60})
	if rep := ask(t, h, "incident", "9"); strings.Contains(joined(rep.Abnormal), "60 times") {
		t.Error(text(rep))
	}
}
