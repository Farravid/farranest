package vigilante

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentloop"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilotgate"
)

// answers over the doer: what each path gives instead.
type over struct {
	*doer
	paths map[string]string
}

func (o *over) Do(ctx context.Context, c caller.Caller, method, path string, body any, h map[string]string) (int, json.RawMessage, error) {
	if s, ok := o.paths[path]; ok {
		return 200, json.RawMessage(s), nil
	}
	return o.doer.Do(ctx, c, method, path, body, h)
}

func overSetup(t *testing.T) (*Vigilante, *agent, *time.Time, map[string]string) {
	v, a, now := setup(t)
	o := &over{v.Doer.(*doer), map[string]string{}}
	v.Doer = o
	return v, a, now, o.paths
}

func edit(s string, e ...string) string {
	for i := 0; i+1 < len(e); i += 2 {
		if !strings.Contains(s, e[i]) {
			panic("no " + e[i])
		}
		s = strings.Replace(s, e[i], e[i+1], 1)
	}
	return s
}

func TestGuestToStart(t *testing.T) {
	const inv = `{"canStart":true,"nodes":[{"name":"pve1","status":"online"}],"guests":[{"ref":"qemu/101","name":"files","node":"pve1","status":"stopped","lock":"","power":"always"}]}`
	for _, c := range []struct {
		name string
		edit []string
		ok   bool
	}{
		{"stopped", nil, true},
		{"token that only reads", []string{`"canStart":true`, `"canStart":false`}, false},
		{"running", []string{`"stopped"`, `"running"`}, false},
		{"stopped now and then", []string{`"always"`, `"intermittent"`}, false},
		{"locked", []string{`"lock":""`, `"lock":"backup"`}, false},
		{"node down", []string{`"online"`, `"offline"`}, false},
		{"another guest", []string{"qemu/101", "qemu/102"}, false},
	} {
		v, _, _, paths := overSetup(t)
		ctx := context.Background()
		v.DB.Exec(`INSERT INTO monitors(id,config,created_at) VALUES(50,'{"type":"pve","target":"qemu/101"}',0)`)
		paths["/api/v1/proxmox"] = edit(inv, c.edit...)
		// The app hangs from the guest: its own incident starts it too.
		for _, in := range []*incident{{ID: 9, MonitorID: 50, MonitorName: "files"}, {ID: 9, MonitorID: 10, parents: []int64{50}}} {
			got, ok := v.guest(ctx, in)
			if ok != c.ok {
				t.Fatalf("%s: %v", c.name, ok)
			}
			if !ok {
				continue
			}
			r, err := bind("start_guest", map[string]any{"kind": "qemu", "vmid": 101.0}, []target{got}, nil)
			if err != nil || r.Action != pilotgate.GuestsStart || !strings.Contains(string(r.Params), `"guest":"qemu/101"`) {
				t.Fatalf("%+v %v", r, err)
			}
			if _, err := bind("start_guest", map[string]any{"kind": "qemu", "vmid": 102.0}, []target{got}, nil); err == nil {
				t.Fatal("another guest")
			}
		}
	}
}

func TestUpdateToGoBackFrom(t *testing.T) {
	const patch = `{"currentTag":"1.4.3","image":"example/app:1.4.3","strategy":{"kind":"semver"},"history":[{"id":7,"from":{"tag":"1.4.2"},"to":{"tag":"1.4.3"},"state":"succeeded","mode":"compose","endedAt":"ENDED","notesUrl":"https://example.com/notes","assessment":{"risk":"low","breaking":[],"migrations":[]}},{"id":3}]}`
	for _, c := range []struct {
		name string
		edit []string
		ok   bool
	}{
		{"patch", nil, true},
		{"minor", []string{"1.4.2", "1.3.9"}, false},
		{"migrates data", []string{`"migrations":[]`, `"migrations":["rebuilds the index"]`}, false},
		{"breaks", []string{`"breaking":[]`, `"breaking":["config"]`}, false},
		{"high risk", []string{`"low"`, `"high"`}, false},
		{"a database", []string{"example/app", "postgres"}, false},
		{"pinned", []string{"semver", "pinned"}, false},
		{"it failed", []string{"succeeded", "failed"}, false},
		{"it was a way back", []string{`"id":7`, `"id":7,"revertOf":6`}, false},
		{"it runs another version", []string{`"currentTag":"1.4.3"`, `"currentTag":"1.4.4"`}, false},
		{"by hand", []string{"compose", "manual"}, false},
		{"nobody read its notes", []string{`"https://example.com/notes"`, `null`}, false},
		{"not assessed", []string{`{"risk":"low","breaking":[],"migrations":[]}`, `null`}, false},
		{"the same tag", []string{`{"tag":"1.4.2"}`, `{"tag":"1.4.3","digest":"sha256:a"}`, `{"tag":"1.4.3"}`, `{"tag":"1.4.3","digest":"sha256:b"}`}, false},
		{"it went back from it before", []string{`{"id":3}`, `{"id":3,"revertOf":2,"state":"succeeded","from":{"tag":"1.4.3"},"to":{"tag":"1.4.2"}}`}, false},
		{"long ago", []string{"ENDED", "2020-01-01T00:00:00Z"}, false},
	} {
		v, _, now, paths := overSetup(t)
		in := &incident{ID: 1, MonitorID: 10, MonitorName: "app", StartedAt: *now, container: &ctr{ID: "1:app", Name: "app"}}
		body := edit(patch, c.edit...)
		paths["/api/v1/updates/1:app"] = strings.Replace(body, "ENDED", now.Add(-time.Hour).Format(time.RFC3339), 1)
		got, ok := v.revertible(context.Background(), in)
		if ok != c.ok {
			t.Fatalf("%s: %v", c.name, ok)
		}
		if !ok {
			continue
		}
		r, err := bind("revert_update", map[string]any{"runId": 7.0}, []target{got}, nil)
		if err != nil || r.Action != pilotgate.UpdatesRevert || !strings.Contains(r.Title, "back to 1.4.2") {
			t.Fatalf("%+v %v", r, err)
		}
		if _, err := bind("revert_update", map[string]any{"runId": 3.0}, []target{got}, nil); err == nil {
			t.Fatal("an older one")
		}
	}
}

// A monitor is corrected only when its own last edit is what broke it.
func TestMonitorToCorrect(t *testing.T) {
	const conf = `{"type":"http","target":"http://app.home.arpa","keyword":"","expectedStatus":"200"}`
	const undo = `{"data":{"config":` + `{"type":"http","target":"http://app.home.arpa","keyword":"","expectedStatus":"200,401"}` + `}}`
	const down = `{"status":"down","message":"Answers 401 (expected 200)"}`
	for _, c := range []struct {
		name              string
		conf, undo, check []string
		beats             string // before the edit, and after
		ok                bool
	}{
		{name: "expects less than before", beats: "ud", ok: true},
		{name: "it failed before too", beats: "dd"},
		{name: "it passed since", beats: "uu"},
		{name: "the address changed too", conf: []string{"app.home", "other.home"}, beats: "ud"},
		{name: "the keyword changed too", conf: []string{`"keyword":""`, `"keyword":"ok"`}, beats: "ud"},
		{name: "a server error", undo: []string{"200,401", "200,500"}, check: []string{"401", "500"}, beats: "ud"},
		{name: "not found", undo: []string{"200,401", "200,404"}, check: []string{"401", "404"}, beats: "ud"},
		{name: "it was never accepted", undo: []string{"200,401", "200,204"}, beats: "ud"},
		{name: "it does not answer", check: []string{"Answers 401 (expected 200)", "connection refused"}, beats: "ud"},
		{name: "it passes now", check: []string{"down", "up"}, beats: "ud"},
	} {
		v, _, now, paths := overSetup(t)
		ctx := context.Background()
		edited := now.Add(-10 * time.Minute)
		v.DB.Exec(`INSERT INTO monitors(id,config,created_at) VALUES(50,?,0)`, edit(conf, c.conf...))
		if _, err := v.DB.Exec(`INSERT INTO audit(at,actor,action,target,undo) VALUES(?,'alex','monitor.update','monitor:50',?)`, edited.UnixMilli(), edit(undo, c.undo...)); err != nil {
			t.Fatal(err)
		}
		for i, s := range c.beats {
			v.DB.Exec(`INSERT INTO heartbeats(monitor_id,t,status) VALUES(50,?,?)`, edited.Add(time.Duration(2*i-1)*time.Minute).UnixMilli(), map[rune]string{'u': "up", 'd': "down"}[s])
		}
		paths["/api/v1/monitors/50/check"] = edit(down, c.check...)
		in := &incident{ID: 9, MonitorID: 50, MonitorName: "app", container: &ctr{ID: "1:app", State: "running"}, mon: monitor{typ: "http", target: "http://app.home.arpa"}}
		got, ok := v.correctable(ctx, in)
		if ok != c.ok {
			t.Fatalf("%s: %v", c.name, ok)
		}
		if !ok {
			continue
		}
		for _, x := range []struct {
			args map[string]any
			ok   bool
		}{
			{map[string]any{"monitorId": 50.0, "expectedStatus": "200,401"}, true},
			{map[string]any{"monitorId": 50.0, "expectedStatus": "200,500"}, false},
			{map[string]any{"monitorId": 50.0, "expectedStatus": "401", "target": "http://other.home.arpa"}, false},
			{map[string]any{"monitorId": 50.0, "expectedStatus": "401", "enabled": false}, false},
			{map[string]any{"monitorId": 51.0, "expectedStatus": "401"}, false},
		} {
			r, err := bind("edit_monitor", x.args, []target{got}, nil)
			if (err == nil) != x.ok {
				t.Fatalf("%v: %v", x.args, err)
			}
			// What is written is what Farranest worked out, not the model's text.
			if x.ok && (r.Action != pilotgate.MonitorsFix || !strings.Contains(string(r.Params), `"fix":{"target":"http://app.home.arpa","from":"200","to":"200,401"}`)) {
				t.Fatalf("%+v", r)
			}
		}
		in.container.State = "exited"
		if _, ok := v.correctable(ctx, in); ok {
			t.Fatal("the app is down")
		}
	}
}

// A person undid the correction, which is one more edit of what the monitor
// accepts: the next incident does not offer it again, nor the pilot take it.
func TestACorrectionAPersonUndidIsNotOffered(t *testing.T) {
	const loose = `{"type":"http","target":"http://app.home.arpa","expectedStatus":"200,401"}`
	const tight = `{"type":"http","target":"http://app.home.arpa","expectedStatus":"200"}`
	for note, ok := range map[string]bool{"Undone by alex": false, pilotgate.UndoneByPilot: true} {
		v, _, now, paths := overSetup(t)
		ctx := context.Background()
		edited := now.Add(-10 * time.Minute)
		v.DB.Exec(`INSERT INTO monitors(id,config,created_at) VALUES(50,?,0)`, tight)
		v.DB.Exec(`INSERT INTO audit(at,actor,action,target,undo) VALUES(?,'system','monitor.update','monitor:50',?)`, edited.UnixMilli(), `{"data":{"config":`+loose+`}}`)
		v.DB.Exec(`INSERT INTO heartbeats(monitor_id,t,status) VALUES(50,?,'up'),(50,?,'down')`, edited.Add(-time.Minute).UnixMilli(), edited.Add(time.Minute).UnixMilli())
		paths["/api/v1/monitors/50/check"] = `{"status":"down","message":"Answers 401 (expected 200)"}`
		in := &incident{ID: 9, MonitorID: 50, MonitorName: "app", StartedAt: *now, container: &ctr{ID: "1:app", State: "running"}, mon: monitor{typ: "http", target: "http://app.home.arpa"}}
		got, offered := v.correctable(ctx, in)
		if !offered {
			t.Fatal("offered while nobody has said no")
		}
		r, err := bind("edit_monitor", map[string]any{"monitorId": 50.0, "expectedStatus": "200,401"}, []target{got}, nil)
		if err != nil {
			t.Fatal(err)
		}
		v.DB.Exec(`INSERT INTO pilot_actions(id,action,target,title,source,mode,state,note,created_at,params) VALUES(9,?,'incident:1','x','agent:watchdog','auto','undone',?,?,
			'{"incidentId":1,"monitorId":50,"fix":{"target":"http://app.home.arpa","from":"200","to":"200,401"}}')`, pilotgate.MonitorsFix, note, edited.UnixMilli())
		if _, offered := v.correctable(ctx, in); offered != ok {
			t.Errorf("%s: offered %v", note, offered)
		}
		if _, err := v.place(ctx, r); !ok && !errors.Is(err, errRefused) {
			t.Errorf("%s: %v", note, err)
		}
		// A check inside a window says nothing of whether it passed.
		v.DB.Exec(`INSERT INTO heartbeats(monitor_id,t,status) VALUES(50,?,'maintenance')`, edited.Add(2*time.Minute).UnixMilli())
		if _, offered := v.correctable(ctx, in); offered {
			t.Error("it may have passed inside the window")
		}
	}
}

// A person said no to going back from an update: neither from it nor, if the
// same version comes again, from that.
func TestGoingBackAPersonRefusedIsNotOffered(t *testing.T) {
	const upd = `{"currentTag":"1.4.3","image":"example/app:1.4.3","strategy":{"kind":"semver"},"history":[{"id":ID,"from":{"tag":"1.4.2"},"to":{"tag":"1.4.3"},"state":"succeeded","mode":"compose","endedAt":"ENDED","notesUrl":"https://example.com/notes","assessment":{"risk":"low","breaking":[],"migrations":[]}}]}`
	v, _, now, paths := overSetup(t)
	ctx := context.Background()
	in := &incident{ID: 1, MonitorID: 10, MonitorName: "app", StartedAt: *now, container: &ctr{ID: "1:app", Name: "app"}}
	offered := func(id string) (target, bool) {
		paths["/api/v1/updates/1:app"] = strings.NewReplacer("ID", id, "ENDED", now.Add(-time.Hour).Format(time.RFC3339)).Replace(upd)
		return v.revertible(ctx, in)
	}
	got, ok := offered("7")
	if !ok {
		t.Fatal("offered while nobody has said no")
	}
	r, err := bind("revert_update", map[string]any{"runId": 7.0}, []target{got}, nil)
	if err != nil {
		t.Fatal(err)
	}
	v.DB.Exec(`INSERT INTO pilot_actions(action,target,title,source,mode,state,created_at,params) VALUES(?,'incident:1','x','agent:watchdog','ask','rejected',0,?)`, r.Action, string(r.Params))
	for _, id := range []string{"7", "12"} {
		if _, ok := offered(id); ok {
			t.Errorf("offered from run %s", id)
		}
	}
}

// A follow-up leaves alone an incident that is silent because its parent is down.
func TestFollowUpOfASuppressedIncident(t *testing.T) {
	v, a, now, paths := overSetup(t)
	ctx := context.Background()
	v.Opened(ctx, 1)
	v.Flush(ctx)
	paths["/api/v1/incidents/34?lines=100"] = `{"id":34,"monitorId":10,"monitorName":"sonarr","startedAt":"` + now.Format(time.RFC3339) + `"}`
	v.DB.Exec(`INSERT INTO pilot_actions(id,action,target,title,source,mode,state,created_at,params) VALUES(9,?,'incident:1','Restart','agent:watchdog','auto','failed',?,'{"incidentId":1,"monitorId":10,"runbookId":"restart","target":"1:gluetun"}')`,
		pilotgate.RunbooksOnAlert, now.UnixMilli())
	v.DB.Exec(`UPDATE incident_diagnoses SET action_id=9`)
	v.DB.Exec(`UPDATE incidents SET ended_at=? WHERE id=1`, now.UnixMilli())
	v.DB.Exec(`INSERT INTO incidents(id,monitor_id,status,started_at,cause,suppressed_by) VALUES(34,10,'down',?,'dependency',11)`, now.UnixMilli())
	if v.FollowUp(ctx, 9); len(a.calls) != 1 {
		t.Fatalf("%d calls", len(a.calls))
	}
	v.DB.Exec(`UPDATE incidents SET suppressed_by=NULL WHERE id=34`)
	if v.FollowUp(ctx, 9); len(a.calls) != 2 {
		t.Fatalf("its own failure: %d calls", len(a.calls))
	}
}

// Retries wait for the model for minutes: they run one at a time, and the
// incidents that open meanwhile are still heard.
func TestRetriesDoNotBlockTheEvents(t *testing.T) {
	v, _, now := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	v.Every = 5 * time.Millisecond
	hold, asked := make(chan struct{}), make(chan struct{}, 100)
	defer close(hold)
	v.Agents = fnAgent(func(perfiles.Call) perfiles.Reply {
		asked <- struct{}{}
		<-hold
		return perfiles.Reply{Text: `{"summary":"s","cause":"c","confidence":"low","recommendation":"r"}`}
	})
	hub := events.NewHub()
	v.Subscribe = hub.Subscribe
	v.Start(ctx)
	v.DB.Exec(`INSERT INTO incident_diagnoses(incident_id,kind,state,at,tries,retry_at) VALUES(1,?,'failed',?,1,?)`, kindFirst, now.UnixMilli(), now.Add(-time.Second).UnixMilli())
	<-asked
	v.DB.Exec(`INSERT INTO incident_diagnoses(incident_id,kind,state,at,tries,retry_at) VALUES(3,?,'failed',?,1,?)`, kindFirst, now.UnixMilli(), now.Add(-time.Second).UnixMilli())
	for range 200 {
		hub.Publish("machine", map[string]any{"id": 0})
		time.Sleep(time.Millisecond / 4)
	}
	hub.Publish("incident", map[string]any{"id": 2})
	for i := 0; len(For(ctx, v.DB, 2)) == 0; i++ {
		if i > 400 {
			t.Fatal("incident 2 opened during the retry and nobody has taken it")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(asked) != 0 {
		t.Fatal("two retries at once")
	}
}

// An app that says its database fails, and the database works: restarting
// the database is not on offer. What gives it the network always is.
func TestADependencyThatWorksIsNotATarget(t *testing.T) {
	v, _, now, paths := overSetup(t)
	ctx := context.Background()
	const cts = `[{"id":"1:tickets","machineId":1,"name":"tickets","monitorId":10,"state":"running"},{"id":"1:tickets-db","machineId":1,"name":"tickets-db","monitorId":12,"state":"running","health":"healthy"}]`
	offered := func(containers, kind string) (bool, string) {
		paths["/api/v1/containers"] = containers
		paths["/api/v1/homelab/nodes/ctr:1:tickets"] = fmt.Sprintf(`{"edges":[{"from":"ctr:1:tickets","to":"ctr:1:tickets-db","kind":%q}]}`, kind)
		in := &incident{ID: 1, MonitorID: 10, MonitorName: "tickets"}
		ts, all := v.targets(ctx, []*incident{in})
		return slices.ContainsFunc(ts, func(x target) bool { return x.container == "1:tickets-db" }), v.facts(ctx, []*incident{in}, ts, all, nil)
	}
	v.DB.Exec(`DELETE FROM incidents WHERE monitor_id=12`)
	if yes, facts := offered(cts, "depends_on"); yes || !strings.Contains(facts, "1:tickets-db: running and with no failure of its own") {
		t.Fatalf("a database that works: %s", facts)
	}
	for _, e := range [][]string{{`"state":"running","health"`, `"state":"exited","health"`}, {`"healthy"`, `"unhealthy"`}} {
		if yes, _ := offered(edit(cts, e...), "depends_on"); !yes {
			t.Fatalf("%v is a target", e)
		}
	}
	loop := func(restarts int, up time.Duration) string {
		return edit(cts, `"state":"running","health"`, fmt.Sprintf(`"state":"running","restartCount":%d,"startedAt":%q,"health"`, restarts, now.Add(-up).Format(time.RFC3339Nano)))
	}
	if yes, facts := offered(loop(7, 20*time.Second), "depends_on"); !yes || strings.Contains(facts, "no failure of its own") {
		t.Fatalf("running between two falls: %s", facts)
	}
	if yes, _ := offered(loop(7, 3*time.Hour), "depends_on"); yes {
		t.Fatal("a loop that ended hours ago")
	}
	if yes, _ := offered(loop(1, 20*time.Second), "depends_on"); yes {
		t.Fatal("one restart is no loop")
	}
	if yes, _ := offered(cts, "network_of"); !yes {
		t.Fatal("the network's container")
	}
	v.DB.Exec(`INSERT INTO incidents(id,monitor_id,status,started_at,cause) VALUES(40,12,'down',1,'x')`)
	if yes, _ := offered(cts, "depends_on"); !yes {
		t.Fatal("it has its own incident")
	}
}

// The AI fails halfway: the diagnosis is not spent. The pilot's rule has the
// incident meanwhile, and it is asked again later and later, until it answers
// or the incident ends.
func TestAFailureOfTheAISpendsNothing(t *testing.T) {
	v, a, now := setup(t)
	ctx := context.Background()
	v.MaxPerHour = 1
	told := 0
	v.Notify = func(notify.Notification) { told++ }
	a.err = fmt.Errorf("the model: %w", &agentloop.Failure{Why: "unreachable", Err: errors.New("connection refused")})
	v.Opened(ctx, 1)
	v.Flush(ctx)
	for i, wait := range append(slices.Clone(retryAfter), time.Hour) {
		vs := For(ctx, v.DB, 1)
		if len(vs) != 1 || vs[0].State != "failed" || vs[0].RetryAt == nil || !vs[0].RetryAt.Equal(time.UnixMilli(now.Add(wait).UnixMilli())) || v.Defer(ctx, 1) {
			t.Fatalf("failure %d: %+v", i+1, vs)
		}
		*now = now.Add(wait - time.Second)
		if v.Retry(ctx); len(a.calls) != i+1 {
			t.Fatalf("failure %d: too soon", i+1)
		}
		*now = now.Add(time.Second)
		if v.Retry(ctx); len(a.calls) != i+2 {
			t.Fatalf("failure %d: not asked again, though failures take nothing from the hourly limit", i+1)
		}
	}
	if told != 1 {
		t.Fatalf("told %d times", told)
	}
	*now = now.Add(time.Hour)
	// The rule restarted it meanwhile: first its check, then the model knows.
	v.DB.Exec(`INSERT INTO pilot_actions(id,action,target,title,source,mode,state,created_at,result,params) VALUES(9,?,'incident:1','Restart sonarr','rule','auto','verifying',?,'','{"incidentId":1,"monitorId":10,"runbookId":"restart","target":"1:sonarr"}')`,
		pilotgate.RunbooksOnAlert, now.UnixMilli())
	n := len(a.calls)
	if v.Retry(ctx); len(a.calls) != n {
		t.Fatal("the rule's action is being checked")
	}
	v.DB.Exec(`UPDATE pilot_actions SET state='failed', result='still down'`)
	a.err = nil
	v.Retry(ctx)
	if vs := For(ctx, v.DB, 1); len(a.calls) != n+1 || vs[0].State != "done" || vs[0].RetryAt != nil || !strings.Contains(a.calls[n].User, `the pilot did "Restart sonarr"`) {
		t.Fatalf("%+v", vs)
	}

	// An incident that ended is left alone.
	*now = now.Add(2 * time.Hour)
	v.DB.Exec(`UPDATE incidents SET ended_at=? WHERE id=1`, now.UnixMilli())
	v.DB.Exec(`UPDATE incidents SET started_at=? WHERE id=2`, now.UnixMilli())
	a.err = &agentloop.Failure{Why: "unreachable", Err: errors.New("connection refused")}
	v.Opened(ctx, 2)
	v.Flush(ctx)
	v.DB.Exec(`UPDATE incidents SET ended_at=? WHERE id=2`, now.UnixMilli())
	*now = now.Add(time.Hour)
	n = len(a.calls)
	if v.Retry(ctx); len(a.calls) != n {
		t.Fatal("it ended")
	}
}

// The AI that thinks without answering is asked once more, in the first
// diagnosis and in the follow-up. Then the case is a person's, who is told once.
func TestAnAIThatDoesNotFinishLeavesItToAPerson(t *testing.T) {
	for _, kind := range []string{kindFirst, kindFollow} {
		v, a, now := setup(t)
		ctx := context.Background()
		var told []notify.Notification
		v.Notify = func(n notify.Notification) { told = append(told, n) }
		if kind == kindFollow {
			v.Opened(ctx, 1)
			v.Flush(ctx)
			v.DB.Exec(`INSERT INTO pilot_actions(id,action,target,title,source,mode,state,created_at,params) VALUES(9,?,'incident:1','Restart gluetun','agent:watchdog','auto','failed',?,'{"incidentId":1,"monitorId":10,"runbookId":"restart","target":"1:gluetun"}')`,
				pilotgate.RunbooksOnAlert, now.UnixMilli())
		}
		a.err = fmt.Errorf("the model: %w", &agentloop.Failure{Why: agentloop.Answer, Err: llm.ErrOnlyReasoned})
		n := len(a.calls)
		if kind == kindFollow {
			v.FollowUp(ctx, 9)
		} else {
			v.Opened(ctx, 1)
			v.Opened(ctx, 2)
			v.Flush(ctx)
		}
		if len(a.calls) != n+1 || len(told) != 0 {
			t.Fatalf("%s: %d calls, told %v", kind, len(a.calls)-n, told)
		}
		for range 3 {
			*now = now.Add(2 * time.Hour)
			v.Retry(ctx)
		}
		vs := For(ctx, v.DB, 1)
		last := vs[len(vs)-1]
		if len(a.calls) != n+2 || last.State != "failed" || last.RetryAt != nil || !strings.HasPrefix(last.Error, forPerson) || v.Defer(ctx, 1) == (kind == kindFirst) {
			t.Fatalf("%s: %d calls, %+v", kind, len(a.calls)-n, last)
		}
		if len(told) != 1 || !strings.Contains(told[0].Title, "sonarr") || !strings.Contains(told[0].Message, "still reasoning") {
			t.Errorf("%s: told %+v", kind, told)
		}
	}
}

// What the pilot undid because it did not work gets its second attempt, also
// when the monitor answered for a while and went down as a new incident. A
// person's undo does not.
func TestSecondAttemptAfterUndoing(t *testing.T) {
	for _, c := range []struct {
		name, state, note string
		again             bool // it went down again, as incident 34
		calls             int
	}{
		{"undone by the pilot", "undone", "Undone by the pilot, because the verification failed", false, 2},
		{"undone by a person", "undone", "", false, 1},
		{"went down again", "failed", "", true, 2},
	} {
		v, a, now, paths := overSetup(t)
		paths["/api/v1/incidents/34?lines=100"] = `{"id":34,"monitorId":10,"monitorName":"sonarr","startedAt":"` + now.Format(time.RFC3339) + `"}`
		ctx := context.Background()
		v.Opened(ctx, 1)
		v.Flush(ctx)
		v.DB.Exec(`INSERT INTO pilot_actions(id,action,target,title,source,mode,state,note,created_at,params) VALUES(9,?,'incident:1','Restart gluetun','agent:watchdog','auto','verifying',?,?,'{"incidentId":1,"monitorId":10,"runbookId":"restart","target":"1:gluetun"}')`,
			pilotgate.RunbooksOnAlert, c.note, now.UnixMilli())
		inc := int64(1)
		if c.again {
			inc = 34
			v.DB.Exec(`UPDATE incidents SET ended_at=? WHERE id=1`, now.UnixMilli())
			v.DB.Exec(`INSERT INTO incidents(id,monitor_id,status,started_at,cause) VALUES(34,10,'down',?,'x')`, now.UnixMilli())
			if v.Opened(ctx, 34) {
				t.Fatal("the action of the same monitor is still being checked")
			}
		}
		v.DB.Exec(`UPDATE pilot_actions SET state=?`, c.state)
		if v.FollowUp(ctx, 9); len(a.calls) != c.calls {
			t.Fatalf("%s: %d calls", c.name, len(a.calls))
		}
		if vs := For(ctx, v.DB, inc); c.calls == 2 && (vs[len(vs)-1].Kind != kindFollow || !strings.Contains(a.tried[len(a.tried)-1].Error(), "already failed")) {
			t.Fatalf("%s: %+v %v", c.name, vs, a.tried)
		}
	}
}

// Three different things at most on one incident, each with its own place in
// the pilot's journal.
func TestThreeAttempts(t *testing.T) {
	v, _, now := setup(t)
	ctx := context.Background()
	in := &incident{ID: 1, MonitorID: 10, MonitorName: "sonarr"}
	for i, want := range []string{"incident:1", "incident:1/follow-up", "incident:1/follow-up-2", ""} {
		name := fmt.Sprintf("app%d", i)
		r, err := bind("run_runbook", map[string]any{"runbookId": "restart", "target": "1:" + name}, []target{{container: "1:" + name, name: name, incident: in}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if r, err = v.place(ctx, r); want == "" {
			if err == nil || !strings.Contains(err.Error(), "3 different things") {
				t.Fatalf("fourth: %v", err)
			}
			break
		}
		if err != nil || r.Target != want {
			t.Fatalf("attempt %d: %q %v", i+1, r.Target, err)
		}
		v.DB.Exec(`INSERT INTO pilot_actions(action,target,title,source,mode,state,created_at,params) VALUES(?,?,'x','agent:watchdog','auto','failed',?,?)`, r.Action, r.Target, now.UnixMilli(), string(r.Params))
		if _, err := v.place(ctx, r); !errors.Is(err, errSame) {
			t.Fatalf("the same one again: %v", err)
		}
	}
}

// The case as a person reads it: what was looked at is Farranest's own record.
func TestTheCaseIsWritten(t *testing.T) {
	v, _, _ := setup(t)
	ctx := context.Background()
	v.Agents = fnAgent(func(perfiles.Call) perfiles.Reply {
		return perfiles.Reply{Model: "qwen", Text: `{"summary":"s","cause":"unknown","confidence":"low","ruledOut":["the disk: 40% used"],"recommendation":"look at the certificate"}`,
			Steps: []perfiles.Step{{Tool: "container_logs", Args: `{"lines":50,"container":"1:sonarr"}`}, {Tool: "container_logs", Args: `{"container":"1:sonarr","lines":50}`}, {Tool: "run_runbook", Args: `{}`}}}
	})
	v.Opened(ctx, 1)
	v.Flush(ctx)
	vs := For(ctx, v.DB, 1)
	if len(vs) != 1 || !slices.Equal(vs[0].RuledOut, []string{"the disk: 40% used"}) || !slices.Equal(vs[0].Looked, []string{"container_logs container=1:sonarr lines=50"}) {
		t.Fatalf("%+v", vs)
	}
}

// The action of a follow-up fails too, and by then the monitor is down a third
// time.
func TestThirdFallIsDiagnosed(t *testing.T) {
	v, a, now, paths := overSetup(t)
	v.MaxPerHour = 6
	ctx := context.Background()
	act := func(id, inc int64, target string) {
		if _, err := v.DB.Exec(`INSERT INTO pilot_actions(id,action,target,title,source,mode,state,created_at,params) VALUES(?,?,?,'Restart','agent:watchdog','auto','verifying',?,?)`,
			id, pilotgate.RunbooksOnAlert, target, now.UnixMilli(), fmt.Sprintf(`{"incidentId":%d,"monitorId":10,"runbookId":"restart","target":"1:gluetun"}`, inc)); err != nil {
			t.Fatal(err)
		}
	}
	falls := func(old, id int64) {
		paths[fmt.Sprintf("/api/v1/incidents/%d?lines=100", id)] = fmt.Sprintf(`{"id":%d,"monitorId":10,"monitorName":"sonarr","startedAt":"%s"}`, id, now.Format(time.RFC3339))
		v.DB.Exec(`UPDATE incidents SET ended_at=? WHERE id=?`, now.UnixMilli(), old)
		if _, err := v.DB.Exec(`INSERT INTO incidents(id,monitor_id,status,started_at,cause) VALUES(?,10,'down',?,'x')`, id, now.UnixMilli()); err != nil {
			t.Fatal(err)
		}
		if v.Opened(ctx, id) {
			t.Fatal("the action of the same monitor is still being checked")
		}
	}
	v.Opened(ctx, 1)
	v.Flush(ctx)
	act(9, 1, "incident:1")
	falls(1, 34)
	v.DB.Exec(`UPDATE pilot_actions SET state='failed' WHERE id=9`)
	v.FollowUp(ctx, 9)
	act(10, 34, "incident:34")
	if _, err := v.DB.Exec(`UPDATE incident_diagnoses SET action_id=10 WHERE incident_id=34`); err != nil {
		t.Fatal(err)
	}
	falls(34, 35)
	v.DB.Exec(`UPDATE pilot_actions SET state='failed' WHERE id=10`)
	v.FollowUp(ctx, 10)
	if vs := For(ctx, v.DB, 35); len(vs) != 1 || vs[0].State != "done" || len(a.calls) != 3 {
		t.Fatalf("%d calls, %+v", len(a.calls), vs)
	}
	// Told again, it does not repeat it.
	if v.FollowUp(ctx, 10); len(a.calls) != 3 {
		t.Fatalf("%d calls", len(a.calls))
	}
}

// What waited for its retry goes in the groups that started together, each with a
// run of its own.
func TestRetryKeepsIncidentsApart(t *testing.T) {
	v, a, now := setup(t)
	v.MaxPerHour = 1
	ctx := context.Background()
	for id, ago := range map[int64]time.Duration{1: 40 * time.Minute, 2: 40*time.Minute - 30*time.Second, 3: 5 * time.Minute} {
		v.DB.Exec(`UPDATE incidents SET started_at=? WHERE id=?`, now.Add(-ago).UnixMilli(), id)
		if _, err := v.DB.Exec(`INSERT INTO incident_diagnoses(incident_id,kind,state,at,retry_at) VALUES(?,?,'failed',0,0)`, id, kindFirst); err != nil {
			t.Fatal(err)
		}
	}
	if v.Retry(ctx); len(a.calls) != 1 || !strings.Contains(a.calls[0].User, "2 incidents started at the same time") {
		t.Fatalf("the first group: %d calls", len(a.calls))
	}
	if st := For(ctx, v.DB, 3)[0].State; st != "failed" {
		t.Fatalf("over the limit: %s", st)
	}
	*now = now.Add(61 * time.Minute)
	if v.Retry(ctx); len(a.calls) != 2 || strings.Contains(a.calls[1].User, "started at the same time") {
		t.Fatalf("the other: %d calls", len(a.calls))
	}
	// With room for both, both go in one pass.
	v.DB.Exec(`UPDATE incident_diagnoses SET state='failed', retry_at=0`)
	*now, v.MaxPerHour = now.Add(61*time.Minute), 2
	if v.Retry(ctx); len(a.calls) != 4 {
		t.Fatalf("both: %d calls", len(a.calls))
	}
}

func aiDown() error {
	return &agentloop.Failure{Why: agentloop.Server, Err: errors.New("connection refused")}
}

func restart(v *Vigilante) {
	ctx, cancel := context.WithCancel(context.Background())
	v.Subscribe = func() (<-chan events.Event, func()) { return make(chan events.Event), func() {} }
	v.Start(ctx)
	cancel()
}

// Told once, also when the hub restarts in the middle of a later attempt.
func TestToldOnceAcrossARestart(t *testing.T) {
	v, a, now := setup(t)
	ctx := context.Background()
	told := 0
	v.Notify = func(notify.Notification) { told++ }
	a.err = aiDown()
	v.Opened(ctx, 1)
	v.Flush(ctx)
	*now = now.Add(time.Hour)
	v.Retry(ctx)
	if told != 1 {
		t.Fatalf("told %d", told)
	}
	v.DB.Exec(`UPDATE incident_diagnoses SET state='pending'`) // asked again, and the hub stops
	restart(v)
	for range 3 {
		*now = now.Add(2 * time.Hour)
		v.Retry(ctx)
	}
	if told != 1 {
		t.Errorf("told %d times of one incident", told)
	}
}

// closer closes the incident while the AI thinks.
type closer struct {
	*agent
	close func()
}

func (c *closer) Run(ctx context.Context, call perfiles.Call) (perfiles.Reply, error) {
	if len(c.calls) == 1 {
		c.close()
	}
	return c.agent.Run(ctx, call)
}

// The alert closes while the second attempt is under way: nothing is left for a person.
func TestClosedMeanwhileIsNobodysCase(t *testing.T) {
	v, a, now := setup(t)
	ctx := context.Background()
	told := 0
	v.Notify = func(notify.Notification) { told++ }
	a.err = aiDown()
	v.Agents = &closer{a, func() { v.DB.Exec(`UPDATE incidents SET ended_at=1 WHERE id=1`) }}
	v.Opened(ctx, 1)
	v.Flush(ctx)
	*now = now.Add(time.Hour)
	v.Retry(ctx)
	if len(a.calls) != 2 || told != 0 {
		t.Errorf("%d calls, told %d times", len(a.calls), told)
	}
}

// The hub stops in an orderly way while the AI thinks: asked again afterwards.
func TestStoppedWhileThinkingIsAskedAgain(t *testing.T) {
	v, a, now := setup(t)
	ctx := context.Background()
	a.err = context.Canceled // what agentloop returns when its context ends
	v.Opened(ctx, 1)
	stop, cancel := context.WithCancel(ctx)
	cancel()
	v.run(stop, []int64{1}, kindFirst, nil)
	restart(v)
	a.err = nil
	*now = now.Add(time.Hour)
	v.hand = nil
	v.Retry(ctx)
	if d := For(ctx, v.DB, 1); len(d) != 1 || d[0].State != "done" {
		t.Errorf("lost: %+v", d)
	}
}

// An AI that ran out of tokens on an alert closed meanwhile is asked again if it opens again.
func TestClosedWithoutAnAnswerIsAskedAgainIfItReopens(t *testing.T) {
	v, a, now := setup(t)
	ctx := context.Background()
	told := 0
	v.Notify = func(notify.Notification) { told++ }
	a.err = &agentloop.Failure{Why: agentloop.Answer, Err: errors.New("no answer")}
	v.Agents = &closer{a, func() { v.DB.Exec(`UPDATE incidents SET ended_at=1 WHERE id=1`) }}
	v.Opened(ctx, 1)
	v.Flush(ctx)
	*now = now.Add(time.Hour)
	v.Retry(ctx)
	v.DB.Exec(`UPDATE incidents SET ended_at=NULL WHERE id=1`)
	*now = now.Add(time.Hour)
	v.Retry(ctx)
	if len(a.calls) != 3 || told != 1 {
		t.Errorf("%d calls, told %d times", len(a.calls), told)
	}
}

// placed is stopped after its action was placed.
type placed struct{ *agent }

func (placed) Run(context.Context, perfiles.Call) (perfiles.Reply, error) {
	return perfiles.Reply{Action: "Restart gluetun", ActionID: 9}, context.Canceled
}

func TestStoppedAfterActingKeepsTheAction(t *testing.T) {
	v, a, _ := setup(t)
	v.Agents = placed{a}
	v.DB.Exec(`INSERT INTO incident_diagnoses(incident_id,kind,state,at) VALUES(1,?,'pending',0)`, kindFirst)
	stop, cancel := context.WithCancel(context.Background())
	cancel()
	v.run(stop, []int64{1}, kindFirst, nil)
	if d := For(context.Background(), v.DB, 1); len(d) != 1 || d[0].State != "failed" || d[0].ActionID == nil || *d[0].ActionID != 9 {
		t.Errorf("%+v", d)
	}
}
