package diagnose

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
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
	if got := joined(ask(t, h, "incident", "9").Abnormal); !strings.Contains(got, broke.Local().Format(stamp)+" · container 1:app · the kernel killed a process inside it for lack of memory;") || strings.Contains(got, "killed for lack") {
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
			"it died 100 times since " + first.Local().Format(stamp) + ", and there may be more: Docker keeps few events; Docker has restarted it 980 times since it was last started by hand or Docker started", "before " + first.Local().Format(stamp)},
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

// A certificate of hours is always about to expire: it is wrong only when its
// renewal is late.
func TestShortLivedCertificate(t *testing.T) {
	const day = 24 * time.Hour
	for name, c := range map[string]struct {
		life, left time.Duration
		bad        bool
	}{
		"12 h, renewal not due": {12 * time.Hour, 5 * time.Hour, false},
		"12 h, renewal late":    {12 * time.Hour, time.Hour, true},
		"90 days, a week left":  {90 * day, 7 * day, false},
		"90 days, 2 days left":  {90 * day, 2 * day, true},
	} {
		h := newHouse("HTTP 500").works()
		h.monitor(5, m{"certIssuedAt": now.Add(c.left - c.life), "certExpiresAt": now.Add(c.left)})
		if got := strings.Contains(joined(ask(t, h, "incident", "9").Abnormal), "its certificate expires in"); got != c.bad {
			t.Errorf("%s: %v", name, got)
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

// restart is what Docker says of one that someone asked for.
func restart(at time.Time) []m {
	return []m{event(at, "kill", ""), event(at, "die", "143"), event(at, "stop", ""), event(at, "start", ""), event(at, "restart", "")}
}

// Each request and each oom explain one death at most, even in the same second.
func TestStory(t *testing.T) {
	at := func(s int) time.Time { return broke.Add(time.Duration(s) * time.Second) }
	for name, c := range map[string]struct {
		events []m
		want   string
	}{
		"a restart and then a loop":             {append(restart(at(0)), dies(at(0), 0, 2)...), "restarted on purpose, die, start, die, start"},
		"podman stops it":                       {[]m{event(at(0), "died", "0"), event(at(0), "stop", "")}, "die asked, stop"},
		"stopped while it waits to go back":     {[]m{event(at(0), "die", "1"), event(at(9), "stop", "")}, "die, stop"},
		"killed for memory, two inside":         {[]m{event(at(0), "oom", ""), event(at(0), "oom", ""), event(at(1), "die", "137"), event(at(1), "start", ""), event(at(2), "die", "137")}, "oom, oom memory, die memory, start, die"},
		"the oom is told after the death":       {[]m{event(at(0), "die", "137"), event(at(0), "oom", "")}, "die memory, oom memory"},
		"an oom of the one before":              {[]m{event(at(0), "oom", ""), event(at(1), "die", "1"), event(at(1), "start", ""), event(at(2), "die", "137")}, "oom, die, start, die"},
		"a signal that did not stop it":         {[]m{event(at(0), "kill", ""), event(at(60), "die", "1")}, "kill, die"},
		"stopped by hand after an oom":          {[]m{event(at(0), "oom", ""), event(at(5), "kill", ""), event(at(9), "die", "137"), event(at(9), "stop", "")}, "oom, kill, die asked, stop"},
		"stopped, and started an hour later":    {[]m{event(at(0), "kill", ""), event(at(0), "die", "0"), event(at(0), "stop", ""), event(at(3600), "start", "")}, "kill, die asked, stop, start"},
		"an old signal, and a restart after it": {append([]m{event(at(-600), "kill", "")}, restart(at(0))...), "kill, restarted on purpose"},
	} {
		var d agentproto.LookContainer
		for _, e := range c.events {
			d.Events = append(d.Events, agentproto.LookEvent{At: e["at"].(int64), Action: e["action"].(string), ExitCode: e["exitCode"].(string)})
		}
		var got []string
		for _, e := range story(&d) {
			if e.name == "" {
				continue
			}
			s := e.name
			if s != onPurpose {
				s += []string{"", " asked", " memory"}[e.why]
			}
			got = append(got, s)
		}
		if g := strings.Join(got, ", "); g != c.want {
			t.Errorf("%s: %s", name, g)
		}
	}
}

// Someone restarts it, it dies in a loop, and the kernel kills a process inside.
func TestRestartThenLoopThenOOMInside(t *testing.T) {
	h := newHouse("HTTP 500")
	es := append(restart(broke), dies(broke.Add(time.Second), 4*time.Second, 5)...)
	es = append(es, event(broke.Add(20*time.Second), "oom", ""))
	h.routes["/containers/1:app/detail"] = detail("running", 0, m{"oomKilled": true, "startedAt": broke.Add(18 * time.Second), "restartCount": 5, "events": es, "eventsSince": now.Add(-20 * time.Hour).UnixMilli()})
	rep := ask(t, h, "incident", "9")
	got := joined(rep.Abnormal)
	if !strings.Contains(got, "it died 5 times") || !strings.Contains(got, "app · the kernel killed a process inside it") || strings.Contains(got, "· killed for lack") {
		t.Error(text(rep))
	}
	if c := joined(rep.Changes); !strings.Contains(c, "restarted on purpose (0 s before") || !strings.Contains(c, "died with exit code 1 ×5") {
		t.Error(text(rep))
	}
}

// The database is paused a minute before the failure, and then comes back.
func TestPausedAndBack(t *testing.T) {
	month := now.Add(-30 * 24 * time.Hour)
	pause, back := event(broke.Add(-time.Minute), "pause", ""), event(broke.Add(time.Minute), "unpause", "")
	for name, c := range map[string]struct {
		state  string
		events []m
		want   string
	}{
		"in pause":           {"paused", []m{pause}, broke.Add(-time.Minute).Local().Format(stamp) + " · container 1:app-db · depends on: paused (60 s before the failure)"},
		"nobody knows since": {"paused", nil, "container 1:app-db · depends on: paused\n"},
		"back":               {"running", []m{pause, back}, ""},
	} {
		h := newHouse("timeout")
		h.container("app-db", c.state, 0, nil)
		h.routes["/containers/1:app-db/detail"] = detail(c.state, 0, m{"startedAt": month, "finishedAt": month, "events": c.events})
		rep := ask(t, h, "incident", "9")
		abn := joined(rep.Abnormal) + "\n"
		if !strings.Contains(abn, c.want) || c.want == "" && strings.Contains(abn, "app-db") || strings.Contains(rep.Working, "app-db") || strings.Contains(text(rep), "days before") {
			t.Errorf("%s:\n%s", name, text(rep))
		}
		if len(c.events) > 0 && !strings.Contains(joined(rep.Changes), "Docker, app-db · pause") {
			t.Errorf("%s, without the pause:\n%s", name, text(rep))
		}
	}
}

// A card with two containers, and one of them stopped: the monitor of the card
// is never lost, and it goes to the other only if that one broke with it.
func TestCardWithTwoContainers(t *testing.T) {
	for name, c := range map[string]struct {
		since time.Time
		pick  string
	}{"stopped a month ago": {now.Add(-30 * 24 * time.Hour), "photos-server"}, "stopped when it broke": {broke, "photos-old"}} {
		h := newHouse("").works()
		h.routes["/containers"] = []m{ct("photos-server", "running", 0, m{"monitorId": 20, "serviceId": 3}), ct("photos-old", "exited", 137, m{"monitorId": 21, "serviceId": 3})}
		h.routes["/monitors"] = []m{
			{"id": 20, "name": "photos-server", "type": "docker", "target": "photos-server", "status": "up", "serviceId": 3},
			{"id": 21, "name": "photos-old", "type": "docker", "target": "photos-old", "status": "down", "statusSince": c.since, "serviceId": 3},
			{"id": 22, "name": "Photos", "type": "http", "target": "http://atlas:2283/", "status": "down", "statusSince": broke, "lastMessage": "HTTP 500", "serviceId": 3}}
		h.routes["/containers/1:photos-server/detail"] = detail("running", 0, nil)
		h.routes["/containers/1:photos-old/detail"] = detail("exited", 137, m{"finishedAt": c.since})
		if rep := ask(t, h, "container", "1:photos-server"); !strings.Contains(joined(rep.Abnormal), "monitor 22") || !strings.Contains(joined(rep.About), "or it is 1:photos-old") {
			t.Errorf("%s, by the container:\n%s", name, text(rep))
		}
		if rep := ask(t, h, "monitor", "22"); !strings.Contains(joined(rep.About), "container 1:"+c.pick+" · Farranest can't tell") {
			t.Errorf("%s, by the monitor:\n%s", name, text(rep))
		}
	}
}
