package diagnose

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
)

func dies(from time.Time, every time.Duration, n int) (es []m) {
	for i := range n {
		at := from.Add(time.Duration(i) * every)
		es = append(es, event(at, "die", "1"), event(at.Add(time.Second), "start", ""))
	}
	return es
}

// One that dies all the time is running almost whenever it is looked at.
func TestDependencyInALoop(t *testing.T) {
	h := newHouse("connection refused")
	h.routes["/containers/1:app-db/detail"] = detail("running", 0, m{"startedAt": now.Add(-5 * time.Second), "restartCount": 8, "events": dies(broke, 20*time.Minute, 8)})
	h.logs["1:app-db"] = []m{line(broke, "FATAL: could not write lock file: No space left on device")}
	rep := ask(t, h, "incident", "9")
	if strings.Contains(rep.Working, "app-db") || !strings.Contains(joined(rep.Abnormal), "container 1:app-db · it died 8 times") || !strings.Contains(joined(rep.Logs), "container 1:app-db · FATAL") {
		t.Error(text(rep))
	}
}

func TestDependencyRestartedJustBefore(t *testing.T) {
	at := broke.Add(-time.Minute)
	for want, more := range map[string]m{
		"Docker, app-db · restarted on purpose (60 s before the failure)": {"startedAt": at, "events": []m{event(at, "kill", ""), event(at, "die", "0"), event(at, "stop", ""), event(at, "start", ""), event(at, "restart", "")}},
		"Docker, app-db · started (60 s before the failure)":              {"startedAt": at},
	} {
		h := newHouse("HTTP 500")
		h.routes["/containers/1:app-db/detail"] = detail("running", 0, more)
		rep := ask(t, h, "incident", "9")
		if strings.Contains(rep.Working, "app-db") || strings.Contains(joined(rep.Abnormal), "app-db") || !strings.Contains(joined(rep.Changes), want) || !strings.Contains(joined(rep.Depends), "container 1:app-db · depends on: running") {
			t.Errorf("%s:\n%s", want, text(rep))
		}
	}
}

// One beside the app that stops when it breaks is a suspect whatever its exit
// code, but a job that did its work is not.
func TestNeighbourThatEndsWell(t *testing.T) {
	at := broke.Add(-time.Minute)
	for name, c := range map[string]struct {
		more m
		want bool
	}{
		"a service":       {m{"finishedAt": at}, true},
		"someone stopped": {m{"finishedAt": at, "restart": "no", "events": []m{event(at, "kill", ""), event(at, "die", "0")}}, true},
		"a job":           {m{"finishedAt": at, "restart": "no", "events": []m{event(at, "die", "0")}}, false},
	} {
		h := newHouse("HTTP 500")
		delete(h.routes, "/homelab/nodes/ctr:1:app")
		h.container("app-db", "exited", 0, nil)
		h.routes["/containers/1:app-db/detail"] = detail("exited", 0, c.more)
		if rep := ask(t, h, "incident", "9"); strings.Contains(joined(rep.Abnormal), "app-db") != c.want || strings.Contains(rep.Working, "app-db") {
			t.Errorf("%s:\n%s", name, text(rep))
		}
	}
}

// Docker marks a container also when the kernel kills only a process inside it.
func TestKilledInside(t *testing.T) {
	days := now.Add(-20 * 24 * time.Hour)
	h := newHouse("HTTP 500")
	h.routes["/containers/1:app/detail"] = detail("running", 0, m{"oomKilled": true, "finishedAt": days, "startedAt": days, "events": []m{event(broke, "oom", "")}})
	if got := joined(ask(t, h, "incident", "9").Abnormal); !strings.Contains(got, broke.Local().Format(stamp)+" · container 1:app · the kernel killed a process inside it for lack of memory, and the container went on") || strings.Contains(got, "killed for lack") {
		t.Error(got)
	}
	h.routes["/containers/1:app/detail"] = detail("running", 0, m{"oomKilled": true, "finishedAt": days, "startedAt": days})
	if rep := ask(t, h, "incident", "9"); !slices.ContainsFunc(rep.Abnormal, func(l string) bool {
		return strings.HasPrefix(l, "container 1:app · the kernel killed a process inside it")
	}) {
		t.Error(text(rep))
	}
	h.works()
	if rep := ask(t, h, "monitor", "5"); len(rep.Abnormal) > 0 || !strings.Contains(joined(rep.About), "the kernel killed a process inside it") {
		t.Error(text(rep))
	}
	// The container itself died of it, and runs again.
	h = newHouse("HTTP 500")
	h.routes["/containers/1:app/detail"] = detail("running", 0, m{"events": []m{event(broke, "oom", ""), event(broke, "die", "137"), event(broke, "start", "")}})
	if got := joined(ask(t, h, "incident", "9").Abnormal); !strings.Contains(got, "killed for lack of memory; its") {
		t.Error(got)
	}
}

func TestStoppedContainersOfAMachine(t *testing.T) {
	for name, c := range map[string]struct {
		code int
		more m
		want bool
	}{
		"a month ago, asked":      {143, m{"finishedAt": now.Add(-30 * 24 * time.Hour)}, false},
		"a month ago, by force":   {137, m{"finishedAt": now.Add(-30 * 24 * time.Hour)}, false},
		"a month ago, on its own": {1, m{"finishedAt": now.Add(-30 * 24 * time.Hour)}, false},
		"today, on its own":       {1, m{"finishedAt": now.Add(-5 * time.Hour)}, true},
		"today, by force":         {137, m{"finishedAt": now.Add(-5 * time.Hour), "events": []m{event(now.Add(-5*time.Hour), "kill", "")}}, false},
	} {
		h := newHouse("").works()
		h.routes["/machines/1/systemd"] = m{"units": []m{}}
		h.container("old", "exited", c.code, m{"composeProject": "old"})
		h.routes["/containers/1:old/detail"] = detail("exited", c.code, c.more)
		rep := ask(t, h, "machine", "1")
		if (len(rep.Abnormal) > 0) != c.want || !c.want && !strings.Contains(joined(rep.Depends), "container old: exited") {
			t.Errorf("%s:\n%s", name, text(rep))
		}
	}
}

func TestCreatedAndNeverStarted(t *testing.T) {
	h := newHouse("").works()
	h.container("clock", "created", 128, nil)
	if rep := ask(t, h, "container", "1:clock", "read"); !strings.Contains(joined(rep.Abnormal), "created, exit code 128") {
		t.Error(text(rep))
	}
	h.routes["/containers/1:clock/detail"] = detail("created", 128, m{"error": "address already in use"})
	if got := joined(ask(t, h, "container", "1:clock").Abnormal); !strings.Contains(got, "could not start, exit code 128") || !strings.Contains(got, "Docker: address already in use") {
		t.Error(got)
	}
}

func TestRestartedOnPurposeWhileFailing(t *testing.T) {
	h := newHouse("HTTP 500")
	var es []m
	for i := range 2 {
		at := broke.Add(time.Duration(5+i*10) * time.Minute)
		es = append(es, event(at, "kill", ""), event(at.Add(time.Second), "die", "0"), event(at.Add(time.Second), "stop", ""), event(at.Add(2*time.Second), "start", ""), event(at.Add(2*time.Second), "restart", ""))
	}
	h.routes["/containers/1:app/detail"] = detail("running", 0, m{"events": es})
	rep := ask(t, h, "incident", "9")
	if strings.Contains(text(rep), "died") || !strings.Contains(joined(rep.Changes), "restarted on purpose ×2") {
		t.Error(text(rep))
	}
}

// What is known of the events is said with the time it is known from.
func TestEventsThatRanOut(t *testing.T) {
	first := now.Add(-20 * time.Minute)
	for name, c := range map[string]struct {
		more   m
		want   string
		unread string
	}{
		"more than the agent sends": {m{"restartCount": 980, "events": dies(first, 11*time.Second, 100)},
			"it died 100 times since " + first.Local().Format(stamp) + ", and there may be more: Docker keeps few events; Docker has restarted it 980 times since it was last started by hand", "before " + first.Local().Format(stamp)},
		"an agent that does not say": {m{"startedAt": now.Add(-2 * time.Minute), "restartCount": 40, "events": dies(now.Add(-2*time.Minute), 0, 1)},
			"Docker has restarted it 40 times", "it is not known since when"},
		"Docker kept them for a while": {m{"events": dies(first, time.Minute, 3), "eventsSince": first.Add(-time.Minute).UnixMilli()},
			"it died 3 times since " + first.Add(-time.Minute).Local().Format(stamp) + ", and there may be more", "before " + first.Add(-time.Minute).Local().Format(stamp)},
		"nothing is missing": {m{"events": dies(broke, time.Minute, 3), "eventsSince": broke.Add(-2 * time.Hour).UnixMilli()},
			"it died 3 times since " + broke.Add(-recent).Local().Format(stamp) + "; ", ""},
	} {
		h := newHouse("connection refused")
		h.routes["/containers/1:app/detail"] = detail("running", 0, c.more)
		rep := ask(t, h, "incident", "9")
		got := ""
		for _, l := range rep.Unread {
			if strings.Contains(l, "events of container 1:app") {
				got = l
			}
		}
		if !strings.Contains(joined(rep.Abnormal), c.want) || (got == "") != (c.unread == "") || !strings.Contains(got, c.unread) {
			t.Errorf("%s:\n%s", name, text(rep))
		}
	}
}

func TestEdgeOfTheWindow(t *testing.T) {
	for off, want := range map[time.Duration]bool{0: true, -time.Second: false} {
		h := newHouse("HTTP 500")
		h.routes["/containers/1:app/detail"] = detail("running", 0, m{"events": []m{event(broke.Add(-recent+off), "die", "1"), event(broke, "die", "1")}})
		if got := strings.Contains(joined(ask(t, h, "incident", "9").Abnormal), "it died 2 times"); got != want {
			t.Errorf("%s: %v", off, got)
		}
	}
}

// Of an incident that is over, all that is so today says so.
func TestTodaysSignsOfAnOldIncident(t *testing.T) {
	old := now.Add(-5 * 24 * time.Hour)
	app := newHouse("").works()
	app.monitor(5, m{"flapping": true, "statusSince": now.Add(-time.Minute), "certExpiresAt": now.Add(-time.Hour)})
	app.routes["/containers/1:app/detail"] = detail("running", 0, m{"mounts": []m{{"type": "bind", "hostPath": "/nas/x", "source": "/nas/x", "target": "/data"}}})
	app.routes["/machines/1/storage"] = m{"filesystems": []m{{"mount": "/nas", "state": "unmounted"}}}
	machine := newHouse("").works()
	machine.routes["/machines/1/systemd"] = m{"units": []m{{"name": "nfs.service", "description": "Files"}}}
	for h, c := range map[*house]struct{ monitor, signs int }{app: {5, 3}, machine: {1, 1}} {
		h.routes["/incidents/9"] = m{"id": 9, "monitorId": c.monitor, "startedAt": old, "endedAt": old.Add(10 * time.Minute), "message": "HTTP 500"}
		rep := ask(t, h, "incident", "9")
		if len(rep.Abnormal) != c.signs {
			t.Errorf("not the %d signs: %q", c.signs, rep.Abnormal)
		}
		for _, l := range rep.Abnormal {
			if !strings.Contains(l, "now, not during the incident: ") {
				t.Error(l)
			}
		}
	}
}

// A monitor made by hand that depends on two containers and has the name of none.
func TestMonitorOfTwoContainers(t *testing.T) {
	for name, c := range map[string]struct {
		state string
		tie   bool
	}{"one is wrong": {"restarting", false}, "both seem well": {"running", true}} {
		h := newHouse("").works()
		status := map[string]string{"running": "up"}[c.state]
		h.routes["/containers"] = []m{ct("gluetun", "running", 0, m{"composeProject": "vpn", "monitorId": 21}), ct("radarr", c.state, 0, m{"monitorId": 20})}
		h.routes["/monitors"] = []m{
			{"id": 20, "name": "radarr", "type": "docker", "target": "radarr", "status": status, "parentIds": []int{1, 21}},
			{"id": 21, "name": "gluetun", "type": "docker", "target": "gluetun", "status": "up", "parentIds": []int{1}},
			{"id": 22, "name": "Films", "type": "http", "target": "http://atlas:7878/", "status": "down", "statusSince": broke, "lastMessage": "connection refused", "parentIds": []int{20, 21}}}
		h.routes["/containers/1:gluetun/detail"] = detail("running", 0, nil)
		h.routes["/containers/1:radarr/detail"] = detail(c.state, 0, nil)
		rep := ask(t, h, "monitor", "22")
		if c.tie != strings.Contains(joined(rep.About), "can't tell if this is the container of the monitor or it is 1:radarr") || !c.tie && !strings.Contains(joined(rep.About), "container 1:radarr") {
			t.Errorf("%s:\n%s", name, text(rep))
		}
		rep = ask(t, h, "container", "1:gluetun")
		if c.tie != strings.Contains(joined(rep.About), "or it is 1:radarr") || !c.tie && len(rep.Abnormal) > 0 {
			t.Errorf("%s, gluetun:\n%s", name, text(rep))
		}
	}
}

func TestSiblingOfTheSameService(t *testing.T) {
	h := newHouse("").works()
	h.routes["/containers"] = []m{ct("photos", "running", 0, m{"monitorId": 20, "serviceId": 3}), ct("photos-ml", "exited", 1, m{"monitorId": 21, "serviceId": 3})}
	h.routes["/monitors"] = []m{
		{"id": 20, "name": "photos", "type": "docker", "target": "photos", "status": "up", "serviceId": 3},
		{"id": 21, "name": "photos-ml", "type": "docker", "target": "photos-ml", "status": "down", "statusSince": broke, "lastMessage": "exited", "serviceId": 3}}
	h.routes["/containers/1:photos/detail"] = detail("running", 0, nil)
	h.routes["/containers/1:photos-ml/detail"] = detail("exited", 1, m{"finishedAt": broke})
	if rep := ask(t, h, "container", "1:photos"); !strings.Contains(joined(rep.About), "monitor 20") {
		t.Error(text(rep))
	}
	if rep := ask(t, h, "monitor", "21"); !strings.Contains(joined(rep.About), "container 1:photos-ml") {
		t.Error(text(rep))
	}
}

// Docker keeps the last five checks of one that has failed for hours.
func TestUnhealthyForHours(t *testing.T) {
	h := newHouse("").works()
	var checks []m
	for i := range 5 {
		checks = append(checks, m{"at": now.Add(time.Duration(i-5) * 30 * time.Second), "exitCode": 1, "output": "connection refused"})
	}
	h.container("clock", "running", 0, m{"health": "unhealthy"})
	h.routes["/containers/1:clock/files"] = m{"files": []m{{"path": "/srv/clock/config.yaml", "modified": now.Add(-time.Hour).UnixMilli()}}}
	for failing, dated := range map[int]bool{3: true, 480: false} {
		h.routes["/containers/1:clock/detail"] = detail("running", 0, m{"health": m{"status": "unhealthy", "failing": failing, "checks": checks}})
		if rep := ask(t, h, "container", "1:clock"); strings.Contains(text(rep), "the failure") != dated {
			t.Errorf("%d checks:\n%s", failing, text(rep))
		}
	}
}

// An incident opens a minute or two after the failure.
func TestLogOfBeforeTheIncidentOpened(t *testing.T) {
	h := newHouse("HTTP 500")
	for i := -3000; i < 1000; i++ {
		at := broke.Add(time.Duration(i) * 100 * time.Millisecond)
		h.logs["1:app"] = append(h.logs["1:app"], line(at, "GET /page/"+strings.Repeat("a", 1+(i+3000)%7)))
		if i == -900 {
			h.logs["1:app"] = append(h.logs["1:app"], line(at, "FATAL: no space left on device"))
		}
	}
	if rep := askOf(t, newest{h, 0}, "incident", "9"); !strings.Contains(joined(rep.Logs), "no space left") {
		t.Error(text(rep))
	}
}

func TestExitCodeAmongOthers(t *testing.T) {
	h := newHouse("HTTP 500")
	for i := range 20 {
		code := 0
		if i == 10 {
			code = 3
		}
		h.logs["1:app"] = append(h.logs["1:app"], line(broke.Add(time.Duration(i-20)*5*time.Second), fmt.Sprintf("worker pid %d exited with code %d after 12 s", 4000+i, code)))
	}
	if rep := ask(t, h, "incident", "9"); !strings.Contains(joined(rep.Logs), "code 3 ") {
		t.Errorf("%q", rep.Logs)
	}
}

// A read that starts with the time almost gone is not a machine that hangs.
func TestNoTimeLeft(t *testing.T) {
	h := newHouse("HTTP 500")
	for i := range 8 {
		name := fmt.Sprintf("app-w%d", i)
		h.container(name, "running", 0, nil)
		h.routes["/containers/1:"+name+"/detail"] = detail("running", 0, nil)
	}
	c := New(slow{h, 100 * time.Millisecond}, func() time.Time { return now })
	c.read, c.all = 400*time.Millisecond, 550*time.Millisecond
	rep, err := c.Diagnose(t.Context(), caller.Caller{Scopes: []string{"read", "logs"}}, Subject{"incident", "9"})
	if err != nil {
		t.Fatal(err)
	}
	if got := joined(rep.Unread); strings.Contains(got, "did not answer in time") || !strings.Contains(got, "the time for the whole diagnosis ended") {
		t.Errorf("%q", rep.Unread)
	}
}

func TestSecretsInNotes(t *testing.T) {
	h := newHouse("HTTP 500")
	word := "hunt" + "er22"
	note := "it failed: PASS" + "WORD=" + word + " and postgres://app:" + word + "@db/x"
	h.routes["/containers/1:app/detail"] = detail("running", 0, m{"note": note})
	h.routes["/machines/1/logs"] = m{"lines": []m{}, "truncated": true, "note": note}
	h.routes["/machines/1/storage"] = m{"filesystems": []m{{"mount": "/x", "state": "error", "error": note}}}
	if rep := ask(t, h, "incident", "9"); strings.Contains(text(rep), word) || len(rep.Unread) == 0 {
		t.Error(text(rep))
	}
}
