package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/auth"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/pilotgate"
)

// proposal leaves a command as the pilot has it while its approval runs, and
// returns the header the pilot sends.
func (h *shellHouse) proposal(mode, state, by string, age time.Duration) map[string]string {
	params, _ := json.Marshal(map[string]any{"machineId": h.a, "command": h.cmd, "sha256": h.sha, "why": "it is stuck", "seen": h.seen})
	at := time.Now().Add(-age).UnixMilli()
	item := h.exec(`INSERT INTO review_items(kind,resource,resource_id,title,created_at,state,decided_at,decided_by) VALUES('approval','pilot','x','Run a command on nas-0',0,'open',?,?)`, at, by)
	id := h.exec(`INSERT INTO pilot_actions(action,target,title,source,mode,state,params,created_at,review_id) VALUES('command.run','incident:1','Run a command on nas-0','agent:watchdog',?,?,?,0,?)`, mode, state, string(params), item)
	return map[string]string{"X-Farranest-Pilot-Action": fmt.Sprint(id)}
}

func (h *shellHouse) rename() {
	h.t.Helper()
	if r, out := h.do("PATCH", fmt.Sprintf("/api/v1/machines/%d", h.a), map[string]any{"name": "nas-9"}, true); r.StatusCode != 200 {
		h.t.Fatal(out)
	}
}

var pilotCaller = caller.System("read", "logs", "admin")

func TestProposedCommandNeedsAPersonsApproval(t *testing.T) {
	h := newShellHouse(t)
	refused := func(what string, st int, body string) {
		t.Helper()
		if st != 403 || !strings.Contains(body, "approval_required") {
			t.Errorf("%s: %d %s", what, st, body)
		}
		h.nothingRan()
	}
	for what, hd := range map[string]map[string]string{
		"nobody decided":              h.proposal("ask", "awaiting", "", 0),
		"applying, but nobody signed": h.proposal("ask", "applying", "", 0),
		"approved 16 minutes ago":     h.proposal("ask", "applying", "sam", 16*time.Minute),
		"the pilot on its own":        h.proposal("auto", "applying", "sam", 0),
		"already done":                h.proposal("ask", "done", "sam", 0),
		"rejected":                    h.proposal("ask", "rejected", "sam", 0),
		"one that does not exist":     {"X-Farranest-Pilot-Action": "999"},
		"not a number":                {"X-Farranest-Pilot-Action": "1 OR 1=1"},
	} {
		st, b := h.as(pilotCaller, h.path, h.in(), hd)
		refused(what, st, b)
	}

	good := h.proposal("ask", "applying", "sam", 0)
	st, b := h.as(pilotCaller, h.of(h.b), h.in(), good)
	refused("another machine", st, b)
	for k, v := range map[string]string{"command": "id", "sha256": strings.Repeat("0", 64), "seen": "other"} {
		in := h.in()
		in[k] = v
		st, b := h.as(pilotCaller, h.path, in, good)
		refused("another "+k, st, b)
	}
	// The header is worth nothing in other hands.
	for what, who := range map[string]caller.Caller{
		"the assistant":  h.sam,
		"an agent":       caller.Agent("watchdog", "read", "logs", "admin"),
		"a person's web": {Kind: "user", Name: "sam", Actor: "sam", UserID: 1, Scopes: []string{"read", "logs", "admin"}},
	} {
		st, b := h.as(who, h.path, h.in(), good)
		refused(what, st, b)
	}

	req, _ := http.NewRequest("POST", h.base+h.path, nil)
	body, _ := json.Marshal(h.in())
	req.Body = io.NopCloser(strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.newKey("root", []string{"read", "logs", "admin"}, false))
	req.Header.Set("X-Farranest-Pilot-Action", good["X-Farranest-Pilot-Action"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	refused("a key with the header", resp.StatusCode, string(raw))

	if st, b := h.as(pilotCaller, h.path, h.in(), good); st != 200 || h.pa.count() != 1 {
		t.Fatalf("approved: %d %s", st, b)
	}
	if st, b := h.as(pilotCaller, h.path, h.in(), good); st != 409 || !strings.Contains(b, "used") || h.pa.count() != 1 {
		t.Errorf("twice: %d %s, ran %d times", st, b, h.pa.count())
	}
}

func TestProposedCommandOnAChangedMachine(t *testing.T) {
	for name, change := range map[string]func(*shellHouse){
		"another name": func(h *shellHouse) { h.rename() },
		"hands off": func(h *shellHouse) {
			if err := h.srv.HandsOff.Set(t.Context(), "machine", fmt.Sprint(h.a), "sam"); err != nil {
				t.Fatal(err)
			}
		},
		"another machine behind it": func(*shellHouse) {},
	} {
		h := newShellHouse(t)
		if name == "another machine behind it" {
			h.sha = agentproto.CommandDigest("fp-9", h.cmd)
		}
		hd := h.proposal("ask", "applying", "sam", 0)
		change(h)
		if st, b := h.as(pilotCaller, h.path, h.in(), hd); st != 409 || !strings.Contains(b, "machine_changed") {
			t.Errorf("%s: %d %s", name, st, b)
		}
		h.nothingRan()
	}
}

// pilotHouse is a house whose pilot has every policy on automatic.
type pilotHouse struct {
	*shellHouse
	p *pilot.Pilot
}

func newPilotHouse(t *testing.T) *pilotHouse {
	var p *pilot.Pilot
	h := newShellHouse(t, func(s *Server) {
		p = &pilot.Pilot{DB: s.Store.DB, Doer: s, Review: s.Review, Audit: s.Audit, Log: s.Log, Settings: runningPilot}
		p.Init()
		for _, r := range p.Routes() {
			s.AddRoutes(Route{Method: r.Method, Path: r.Path, Scopes: []string{r.Scope}, PersonOnly: r.PersonOnly, OperationID: r.OperationID, Handle: r.Handler})
		}
	})
	h.exec(`INSERT INTO monitors(id,config,created_at) VALUES(70,'{"name":"Notes"}',0)`)
	h.exec(`INSERT INTO incidents(id,monitor_id,status,started_at,cause) VALUES(8,70,'down',0,'x')`)
	p.HandsOff = h.srv.HandsOff
	return &pilotHouse{h, p}
}

// propose leaves the command as an agent does, and returns the paths to
// approve it and to open it.
func (h *pilotHouse) propose(machine int64) (id int64, approve, open string) {
	h.t.Helper()
	params, _ := json.Marshal(map[string]any{"incidentId": 8, "machineId": machine, "command": h.cmd, "sha256": h.sha, "why": "it is stuck", "seen": h.seen})
	d := h.p.Submit(h.t.Context(), pilotgate.Request{Action: pilotgate.CommandRun, Target: "incident:8", Title: "Run a command on nas-0", Source: "agent:watchdog", Params: params, Escalate: true})
	var item int64
	if err := h.srv.Store.DB.QueryRow(`SELECT review_id FROM pilot_actions WHERE id=?`, d.ID).Scan(&item); err != nil || d.Mode != pilotgate.Ask {
		h.t.Fatalf("%+v %v", d, err)
	}
	return d.ID, fmt.Sprintf("/api/v1/review/%d/approve", item), fmt.Sprintf("/api/v1/pilot/actions/%d/command", d.ID)
}

// seenCard is what the web sends with a yes: which card was in view.
func (h *pilotHouse) seenCard() map[string]any {
	return map[string]any{"sha256": h.sha, "seen": h.seen}
}

func (h *pilotHouse) state(id int64) (s string) {
	h.t.Helper()
	if err := h.srv.Store.DB.QueryRow(`SELECT state FROM pilot_actions WHERE id=?`, id).Scan(&s); err != nil {
		h.t.Fatal(err)
	}
	return s
}

func TestOnlyAPersonApprovesAProposedCommand(t *testing.T) {
	h := newPilotHouse(t)
	id, approve, open := h.propose(h.a)
	admin := h.newKey("root", []string{"read", "logs", "admin"}, false)
	reader := h.newKey("reader", []string{"read"}, false)
	for name, k := range map[string]string{"admin key": admin, "reader": reader} {
		for _, path := range []string{approve, open} {
			if st, out := h.bearer(k, "POST", path, nil); st != 403 {
				t.Errorf("%s on %s: %d %v", name, path, st, out)
			}
		}
	}
	for name, who := range map[string]caller.Caller{"the system": pilotCaller, "an agent": caller.Agent("watchdog", "read", "admin"), "the assistant": h.sam} {
		if st, b := h.as(who, approve, nil, nil); st != 403 {
			t.Errorf("%s: %d %s", name, st, b)
		}
	}
	h.nothingRan()
	if s := h.state(id); s != "awaiting" {
		t.Fatalf("after the refusals: %s", s)
	}

	r, out := h.do("POST", open, nil, true)
	if r.StatusCode != 200 || out["command"] != h.cmd || out["state"] != "awaiting" || out["card"] == nil {
		t.Fatalf("%d %v", r.StatusCode, out)
	}
	if r, out := h.do("POST", approve, h.seenCard(), true); r.StatusCode != 200 || h.pa.count() != 1 {
		t.Fatalf("%d %v, ran %d times", r.StatusCode, out, h.pa.count())
	}
	if r, _ := h.do("POST", approve, h.seenCard(), true); r.StatusCode < 400 || h.pa.count() != 1 {
		t.Errorf("twice: %d, ran %d times", r.StatusCode, h.pa.count())
	}
}

// Turned off on the machine after it was proposed, it does not run, says why
// and goes on waiting: the person may turn it on again.
func TestProposedCommandWithThePermissionOff(t *testing.T) {
	h := newPilotHouse(t)
	off, err := h.srv.Fleet.PutDemoMachine(t.Context(), fleet.DemoMachine{Name: "nas-off", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "fp-off", LastSeen: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	id, approve, open := h.propose(off)
	if _, out := h.do("POST", open, nil, true); out["card"] != nil || out["refused"] == "" || out["refusedCode"] != "commands_off" || out["command"] != h.cmd || out["state"] != "awaiting" {
		t.Errorf("%v", out)
	}
	if r, out := h.do("POST", approve, h.seenCard(), true); r.StatusCode != 409 || out["error"] != "not_now" {
		t.Errorf("%d %v", r.StatusCode, out)
	}
	if s := h.state(id); s != "awaiting" {
		t.Error(s)
	}
	h.nothingRan()
}

// What was run for an incident is told in it: who approved it, how it ended and
// whether the problem went away. Only an administrator reads the command.
func TestApprovedCommandIsToldInTheIncident(t *testing.T) {
	h := newPilotHouse(t)
	h.pa.answer = agentproto.CommandResult{Exit: 3, Printed: "only for whoever approved it"}
	_, approve, open := h.propose(h.a)
	reader := h.newKey("reader", []string{"read"}, false)
	if r, out := h.do("POST", approve, h.seenCard(), true); r.StatusCode != 200 {
		t.Fatalf("%d %v", r.StatusCode, out)
	}
	tried := func(raw any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(raw)
		var in struct{ Remediations []map[string]any }
		json.Unmarshal(b, &in)
		if len(in.Remediations) != 1 {
			t.Fatalf("remediations: %s", b)
		}
		return in.Remediations[0]
	}
	_, out := h.do("GET", "/api/v1/incidents/8", nil, true)
	r := tried(out)
	c, _ := r["command"].(map[string]any)
	if r["actor"] != "sam" || r["outcome"] != "pending" || c["text"] != h.cmd || c["machine"] != "nas-0" || c["state"] != "done" || c["exitCode"] != 3.0 {
		t.Errorf("to an administrator: %v", r)
	}
	_, out = h.bearer(reader, "GET", "/api/v1/incidents/8", nil)
	if b, _ := json.Marshal(tried(out)); strings.Contains(string(b), h.cmd) || !strings.Contains(string(b), `"exitCode":3`) {
		t.Errorf("to a reader: %s", b)
	}
	if b, _ := json.Marshal(h.srv.remediations(t.Context(), 8)); strings.Contains(string(b), h.cmd) {
		t.Errorf("in a notice: %s", b)
	}

	// Whoever approved it reads the output, which is written nowhere.
	_, out = h.do("POST", open, nil, true)
	end, _ := out["end"].(map[string]any)
	if end["output"] != "only for whoever approved it" || end["exitCode"] != 3.0 || end["state"] != "done" {
		t.Errorf("how it ended: %v", out)
	}
	var n int
	h.srv.Store.DB.QueryRow(`SELECT (SELECT count(*) FROM pilot_actions WHERE coalesce(result,'')||coalesce(note,'')||params LIKE '%only for whoever%')
		+ (SELECT count(*) FROM audit WHERE summary LIKE '%only for whoever%')`).Scan(&n)
	if n != 0 {
		t.Error("the output is kept")
	}
}

func TestProposedCommandAfterHandsOff(t *testing.T) {
	h := newPilotHouse(t)
	_, approve, open := h.propose(h.a)
	time.Sleep(2 * time.Millisecond) // the mark is later than the proposal
	if err := h.srv.HandsOff.Set(t.Context(), "machine", fmt.Sprint(h.a), "alex"); err != nil {
		t.Fatal(err)
	}
	want := "nas-0 was marked as hands off after the command was proposed, so it was not run"
	if r, out := h.do("POST", approve, h.seenCard(), true); r.StatusCode != 409 || out["message"] != want {
		t.Errorf("%d %v", r.StatusCode, out)
	}
	if _, out := h.do("POST", open, nil, true); out["state"] != "skipped" || out["result"] != want {
		t.Errorf("opened: %v", out)
	}
	if r, out := h.do("POST", approve, h.seenCard(), true); r.StatusCode != 409 || out["message"] != want {
		t.Errorf("again: %d %v", r.StatusCode, out)
	}
	h.nothingRan()
}

func TestProposedCommandNoLongerNeeded(t *testing.T) {
	for name, change := range map[string]func(*pilotHouse){
		"it ended by itself": func(h *pilotHouse) { h.exec(`UPDATE incidents SET ended_at=1 WHERE id=8`) },
		"another name":       func(h *pilotHouse) { h.rename() },
	} {
		for _, opened := range []bool{true, false} {
			h := newPilotHouse(t)
			id, approve, open := h.propose(h.a)
			change(h)
			if opened {
				if _, out := h.do("POST", open, nil, true); out["state"] != "skipped" || out["result"] == nil {
					t.Errorf("%s: opened, %v", name, out)
				}
			}
			if r, _ := h.do("POST", approve, h.seenCard(), true); r.StatusCode < 400 {
				t.Errorf("%s: approved", name)
			}
			if s := h.state(id); s != "skipped" {
				t.Errorf("%s: %s", name, s)
			}
			h.nothingRan()
		}
	}
}

// An old page, or one whose list is late, shows no command: its yes is worth
// nothing.
func TestProposedCommandIsNotApprovedUnseen(t *testing.T) {
	h := newPilotHouse(t)
	id, approve, _ := h.propose(h.a)
	for name, body := range map[string]map[string]any{
		"no body":         nil,
		"no card":         {},
		"only its hash":   {"sha256": h.sha},
		"another command": {"sha256": strings.Repeat("0", 64), "seen": h.seen},
		"another machine": {"sha256": h.sha, "seen": strings.Repeat("0", 64)},
	} {
		if r, out := h.do("POST", approve, body, true); r.StatusCode != 409 || out["error"] != "not_now" {
			t.Errorf("%s: %d %v", name, r.StatusCode, out)
		}
		if s := h.state(id); s != "awaiting" {
			t.Fatalf("%s: %s", name, s)
		}
	}
	h.nothingRan()

	st, raw, err := h.srv.Do(t.Context(), pilotCaller, "GET", "/api/v1/review", nil, nil)
	var list []struct {
		Title   string
		Command bool
	}
	if json.Unmarshal(raw, &list); err != nil || st != 200 || len(list) != 2 || !list[0].Command || list[1].Command {
		t.Fatalf("the list does not say that it is a command: %d %v %s", st, err, raw)
	}
	if r, out := h.do("POST", approve, h.seenCard(), true); r.StatusCode != 200 || h.pa.count() != 1 {
		t.Fatalf("%d %v", r.StatusCode, out)
	}
}

// Another command runs there, or Farranest only looks: the proposal goes on
// waiting, and can be approved later.
func TestProposedCommandThatCouldNotStart(t *testing.T) {
	for name, c := range map[string]struct{ begin, end func(*pilotHouse) }{
		"busy": {func(h *pilotHouse) {
			h.exec(`INSERT INTO commands(ref,approval,machine_id,machine,command,sha256,why,asked_by,approved_by,started_at) VALUES('r','chat:9',?,'nas-0','id','x','x','chat','sam',?)`, h.a, time.Now().UnixMilli())
		}, func(h *pilotHouse) { h.exec(`UPDATE commands SET state='done'`) }},
		"read only": {func(h *pilotHouse) { h.srv.Cfg.ReadOnly = true }, func(h *pilotHouse) { h.srv.Cfg.ReadOnly = false }},
	} {
		h := newPilotHouse(t)
		id, approve, _ := h.propose(h.a)
		c.begin(h)
		if r, out := h.do("POST", approve, h.seenCard(), true); r.StatusCode != 409 || out["error"] != "not_now" {
			t.Errorf("%s: %d %v", name, r.StatusCode, out)
		}
		if s := h.state(id); s != "awaiting" {
			t.Fatalf("%s: %s", name, s)
		}
		h.nothingRan()
		c.end(h)
		if r, out := h.do("POST", approve, h.seenCard(), true); r.StatusCode != 200 || h.pa.count() != 1 {
			t.Errorf("%s, later: %d %v", name, r.StatusCode, out)
		}
	}
}

// The reason goes on the card, next to the command: it is there, and short.
func TestCommandSaysWhatItIsFor(t *testing.T) {
	h := newShellHouse(t)
	for name, c := range map[string]struct {
		why  string
		want int
	}{
		"none": {"", 400}, "blank": {" \n\t", 400}, "too long": {strings.Repeat("ß", agentproto.CommandWhyMax+1), 400},
		"the longest": {strings.Repeat("ß", agentproto.CommandWhyMax), 200},
	} {
		if st, b := h.as(h.sam, h.path+"/preview", map[string]any{"command": h.cmd, "why": c.why}, nil); st != c.want {
			t.Errorf("%s: %d %.200s", name, st, b)
		}
	}
}

// tried reads what the incident says of its command, or nil without one.
func (h *pilotHouse) tried() *Remediation {
	h.t.Helper()
	list := h.srv.remediationsFor(h.t.Context(), 8, &req{User: &auth.User{Role: "admin"}})
	if len(list) == 0 {
		return nil
	}
	return &list[0]
}

func TestProposedCommandThatDidNotRun(t *testing.T) {
	h := newPilotHouse(t)
	h.pa.err = &fleet.RemoteError{Msg: "this machine no longer allows it"}
	_, approve, open := h.propose(h.a)
	h.do("POST", approve, h.seenCard(), true)
	_, out := h.do("POST", open, nil, true)
	if out["state"] != "failed" || out["end"] != nil || !strings.Contains(fmt.Sprint(out["result"]), "no longer allows it") {
		t.Errorf("told as if it had run: %v", out)
	}
	if r := h.tried(); h.pa.count() != 1 || r != nil {
		t.Errorf("an attempt in the incident: %+v", r)
	}
}

// Farranest restarted while it ran: it did run, and nobody knows how it ended.
func TestProposedCommandAfterARestart(t *testing.T) {
	h := newPilotHouse(t)
	id, _, open := h.propose(h.a)
	cmd := h.exec(`INSERT INTO commands(ref,approval,machine_id,machine,command,sha256,why,asked_by,approved_by,started_at) VALUES('r',?,?,'nas-0',?,'x','x','agent:watchdog','sam',?)`,
		fmt.Sprintf("pilot:%d", id), h.a, "echo a\u202eb", time.Now().UnixMilli())
	h.exec(`INSERT INTO incident_remediations(incident_id,actor,action,at,check_at,command_id) VALUES(8,'sam','x',0,0,?)`, cmd)
	end := func(state string) any {
		h.exec(`UPDATE pilot_actions SET state=? WHERE id=?`, state, id)
		_, out := h.do("POST", open, nil, true)
		if out["state"] != state {
			t.Fatal(out)
		}
		return out["end"]
	}
	if e := end("applying"); e != nil {
		t.Errorf("while it runs: %v", e)
	}
	if e, _ := end("failed").(map[string]any); e["state"] != "unknown" {
		t.Errorf("after the restart: %v", e)
	}
	if r := h.tried(); r.Command.State != "running" || strings.Contains(r.Command.Text, "\u202e") || !strings.Contains(r.Command.Text, "U+202E") {
		t.Errorf("in the incident: %+v", r.Command)
	}
	h.exec(`UPDATE commands SET started_at=?`, time.Now().Add(-commandStale-time.Second).UnixMilli())
	if r := h.tried(); r.Command.State != "unknown" {
		t.Errorf("long after: %+v", r.Command)
	}
}

func TestApprovedCommandIsCheckedLater(t *testing.T) {
	h := newPilotHouse(t)
	var later []func()
	h.srv.after = func(d time.Duration, fn func()) {
		if d == defaultVerify {
			later = append(later, fn)
		}
	}
	_, approve, _ := h.propose(h.a)
	h.do("POST", approve, h.seenCard(), true)
	if r := h.tried(); r == nil || r.Outcome != "pending" || len(later) != 1 {
		t.Fatalf("%+v, %d checks", r, len(later))
	}
	h.exec(`UPDATE incidents SET ended_at=1 WHERE id=8`)
	later[0]()
	if r := h.tried(); r.Outcome != "resolved" {
		t.Errorf("%+v", r)
	}
}
