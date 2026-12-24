package pilot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

type fakeDoer struct {
	mu    sync.Mutex
	calls []string
	fail  map[string]int      // "METHOD path" → status
	resp  map[string]string   // "METHOD path" → JSON body (default {})
	scope map[string][]string // "METHOD path" → scopes of the last call
}

func (d *fakeDoer) Do(_ context.Context, c caller.Caller, method, path string, _ any, _ map[string]string) (int, json.RawMessage, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, method+" "+path)
	if d.scope == nil {
		d.scope = map[string][]string{}
	}
	d.scope[method+" "+path] = c.Scopes
	if st := d.fail[method+" "+path]; st != 0 {
		return st, json.RawMessage(`{"message":"no"}`), nil
	}
	if b, ok := d.resp[method+" "+path]; ok {
		return 200, json.RawMessage(b), nil
	}
	return 200, json.RawMessage(`{}`), nil
}

func (d *fakeDoer) called(s string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.calls {
		if c == s {
			return true
		}
	}
	return false
}

type world struct {
	p        *Pilot
	doer     *fakeDoer
	set      settings.Pilot
	notified []notify.Notification
	now      time.Time
}

func newWorld(t *testing.T) *world {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	hub := events.NewHub()
	w := &world{doer: &fakeDoer{fail: map[string]int{}}, set: running(), now: time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)}
	w.p = &Pilot{DB: st.DB, Doer: w.doer, Review: review.New(st.DB, hub), Audit: audit.New(st.DB, hub),
		Settings: func() settings.Pilot { return w.set },
		Notify:   func(n notify.Notification) { w.notified = append(w.notified, n) },
		Now:      func() time.Time { return w.now }}
	w.p.Init()
	w.p.Register(&Handler{ID: "test.act", Title: "Prueba", Reversible: true,
		Apply: func(ctx context.Context, p *Pilot, a *Action) (any, string, error) {
			return map[string]string{"target": a.Target}, "/x", p.call(ctx, []string{"admin"}, "POST", "/apply/"+a.Target, nil, nil, nil)
		},
		Undo: func(ctx context.Context, p *Pilot, a *Action) error {
			return p.call(ctx, []string{"admin"}, "POST", "/undo/"+a.Target, nil, nil, nil)
		},
		VerifyAfter: time.Minute,
		Verify: func(ctx context.Context, p *Pilot, a *Action) (bool, string, error) {
			if strings.HasPrefix(a.Target, "bad") {
				return false, "", errors.New("it did not work")
			}
			if strings.HasPrefix(a.Target, "skip") {
				return false, "", fmt.Errorf("%w: nothing to do", pilotgate.ErrSkipped)
			}
			return false, "bien", nil
		}})
	return w
}

func req(target string) pilotgate.Request {
	return pilotgate.Request{Action: "test.act", Target: target, Title: "Try " + target, Reason: "because"}
}

func TestDecideModesPauseAndCap(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.set.Policies["test.act"] = "never"
	if d := w.p.Decide(ctx, req("a")); d.Mode != pilotgate.Never || d.ID != 0 {
		t.Fatalf("never: %+v", d)
	}
	w.set.Policies["test.act"] = "ask"
	d := w.p.Decide(ctx, req("a"))
	if d.Mode != pilotgate.Ask || d.ID == 0 {
		t.Fatalf("ask: %+v", d)
	}
	if again := w.p.Decide(ctx, req("a")); again.ID != d.ID {
		t.Fatalf("an open proposal must not be repeated: %+v", again)
	}
	w.set.Policies["test.act"] = "auto"
	w.set.Paused = true
	if d := w.p.Decide(ctx, req("b")); d.Mode != pilotgate.Ask || d.Note != "pilot paused" {
		t.Fatalf("paused: %+v", d)
	}
	w.set.Paused = false
	w.set.MaxPerHour = 2
	for _, tg := range []string{"c", "d"} {
		if d := w.p.Submit(ctx, req(tg)); d.Mode != pilotgate.Auto {
			t.Fatalf("auto %s: %+v", tg, d)
		}
	}
	for _, tg := range []string{"e", "f"} {
		if d := w.p.Decide(ctx, req(tg)); d.Mode != pilotgate.Never || !strings.Contains(d.Note, "limit of") {
			t.Fatalf("over the cap %s: %+v", tg, d)
		}
	}
	limits := 0
	for _, n := range w.notified {
		if n.Kind == "pilot.limit" {
			limits++
		}
	}
	if limits != 1 {
		t.Fatalf("the cap is announced once, got %d", limits)
	}
	w.now = w.now.Add(61 * time.Minute)
	if d := w.p.Decide(ctx, req("e")); d.Mode != pilotgate.Auto {
		t.Fatalf("after the hour it goes on: %+v", d)
	}
}

func TestLabelOffAndRejectedAreLeftAlone(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.p.Labels = func(id string) map[string]string { return map[string]string{"farranest.pilot": "off"} }
	r := req("container:1:sonarr")
	if d := w.p.Decide(ctx, r); d.Mode != pilotgate.Never {
		t.Fatalf("farranest.pilot=off: %+v", d)
	}
	w.p.Labels = nil
	w.set.Policies["test.act"] = "ask"
	d := w.p.Decide(ctx, req("x"))
	var rid int64
	w.p.DB.QueryRow(`SELECT review_id FROM pilot_actions WHERE id=?`, d.ID).Scan(&rid)
	if _, err := w.p.Review.Decide(ctx, rid, "reject", "sam"); err != nil {
		t.Fatal(err)
	}
	if d := w.p.Decide(ctx, req("x")); d.Mode != pilotgate.Never {
		t.Fatalf("a rejected proposal is not made again: %+v", d)
	}
}

func TestApprovalApplies(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.set.Policies["test.act"] = "ask"
	d := w.p.Decide(ctx, req("ok1"))
	var rid int64
	w.p.DB.QueryRow(`SELECT review_id FROM pilot_actions WHERE id=?`, d.ID).Scan(&rid)
	if _, err := w.p.Review.Decide(ctx, rid, "approve", "sam"); err != nil {
		t.Fatal(err)
	}
	if !w.doer.called("POST /apply/ok1") {
		t.Fatalf("approved action not applied: %v", w.doer.calls)
	}
	a, _ := w.p.get(ctx, d.ID)
	if a.State != "verifying" {
		t.Fatalf("state %s", a.State)
	}
}

// S45: two approvals of the same proposal at once apply it once.
func TestPilotApproveRunsOnce(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.set.Policies["test.act"] = "ask"
	d := w.p.Decide(ctx, req("once1"))
	var wg sync.WaitGroup
	gate := make(chan struct{})
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			w.p.approve(ctx, d.ID, "sam")
		}()
	}
	close(gate)
	wg.Wait()
	w.doer.mu.Lock()
	defer w.doer.mu.Unlock()
	n := 0
	for _, c := range w.doer.calls {
		if c == "POST /apply/once1" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("applied %d times", n)
	}
}

func TestFailedVerificationUndoesAndSurvivesRestart(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	d := w.p.Submit(ctx, req("bad1"))
	good := w.p.Submit(ctx, req("good1"))
	// A new engine over the same database picks up pending verifications.
	p2 := &Pilot{DB: w.p.DB, Doer: w.doer, Audit: w.p.Audit, Settings: w.p.Settings, Now: func() time.Time { return w.now.Add(2 * time.Minute) },
		Notify: func(n notify.Notification) { w.notified = append(w.notified, n) }}
	for _, h := range builtins() {
		p2.Register(h)
	}
	p2.Register(w.p.handler("test.act"))
	p2.verifyDue(ctx)
	a, _ := p2.get(ctx, d.ID)
	if a.State != "undone" || !w.doer.called("POST /undo/bad1") {
		t.Fatalf("failed verification must undo: %s %v", a.State, w.doer.calls)
	}
	g, _ := p2.get(ctx, good.ID)
	if g.State != "done" || g.Result == nil || *g.Result != "bien" {
		t.Fatalf("good: %+v", g)
	}
	if !g.Undoable {
		t.Fatal("a done reversible action can be undone by a person")
	}
}

func TestPutIsPersonOnly(t *testing.T) {
	w := newWorld(t)
	var saved settings.Pilot
	w.p.Update = func(ctx context.Context, fn func(*settings.Pilot) error) (any, error) {
		c := w.set.Clone()
		if err := fn(&c); err != nil {
			return nil, err
		}
		saved = c
		return nil, nil
	}
	body := `{"paused":true,"policies":{"devices.name":"ask"}}`
	rec := httptest.NewRecorder()
	w.p.hPut(rec, httptest.NewRequest("PUT", "/api/v1/pilot", strings.NewReader(body)), caller.Caller{Kind: "apikey", Actor: "key:hermes", Scopes: []string{"admin"}})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a key must not change the pilot: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	w.p.hPut(rec, httptest.NewRequest("PUT", "/api/v1/pilot", strings.NewReader(body)), caller.Caller{Kind: "user", Actor: "sam", Scopes: []string{"admin"}})
	if rec.Code != 200 || !saved.Paused || saved.Mode("devices.name") != "ask" {
		t.Fatalf("person: %d %+v", rec.Code, saved)
	}
	rec = httptest.NewRecorder()
	w.p.hPut(rec, httptest.NewRequest("PUT", "/api/v1/pilot", strings.NewReader(`{"policies":{"nuke.all":"auto"}}`)), caller.Caller{Kind: "user", Actor: "sam", Scopes: []string{"admin"}})
	if rec.Code != 400 {
		t.Fatalf("unknown action: %d", rec.Code)
	}
}

func TestRules(t *testing.T) {
	for in, want := range map[string]string{"Sonos-Kitchen.local": "Sonos Kitchen", "shellyplug-s-1230.local": "Shellyplug S 1230", "nas.fritz.box": "Nas", "TOWER": "TOWER"} {
		if got := PrettyName(in); got != want {
			t.Errorf("PrettyName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := VendorName("Espressif Inc.", "192.168.1.48"); got != "Espressif 48" {
		t.Errorf("VendorName = %q", got)
	}
	if icon, group, ok := Classify("Jellyfin", "media/jellyfin"); !ok || icon != "jellyfin" || group != "Media" {
		t.Errorf("Classify jellyfin: %s %s %v", icon, group, ok)
	}
	if icon, _, _ := Classify("Paperless-ngx", ""); icon != "paperless-ngx" {
		t.Errorf("the longest slug wins: %s", icon)
	}
	if _, _, ok := Classify("My odd app", "x/y"); ok {
		t.Error("unknown services get nothing from the rules")
	}
	if tu, ok := TuneFor("threshold", "cpu", 85, 5, 0); !ok || tu.Field != "above" || tu.To != 90 {
		t.Errorf("cpu: %+v", tu)
	}
	if _, ok := TuneFor("threshold", "cpu", 95, 5, 0); ok {
		t.Error("95 % is the cap")
	}
	if tu, _ := TuneFor("threshold", "cpuTemp", 80, 10, 0); tu.Field != "window" || tu.To != 20 {
		t.Errorf("temperature: %+v", tu)
	}
	if tu, _ := TuneFor("http", "", 0, 0, 2); tu.Field != "retries" || tu.To != 3 {
		t.Errorf("http: %+v", tu)
	}
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	end := func(d time.Duration) *time.Time { t := now.Add(-48*time.Hour + d); return &t }
	list := []Incident{
		{MonitorID: 1, StartedAt: now.Add(-48 * time.Hour), EndedAt: end(3 * time.Minute)},
		{MonitorID: 1, StartedAt: now.Add(-48 * time.Hour), EndedAt: end(30 * time.Minute)}, // a real outage
		{MonitorID: 1, StartedAt: now.Add(-48 * time.Hour), EndedAt: nil},                   // still open
		{MonitorID: 2, StartedAt: now.Add(-48 * time.Hour), EndedAt: end(time.Minute)},
	}
	if n := FalseAlarms(list, 1, now.Add(-7*24*time.Hour)); n != 1 {
		t.Errorf("false alarms %d", n)
	}
	if Gone(now.Add(-GoneAfter+time.Second), now) || !Gone(now.Add(-GoneAfter), now) {
		t.Error("GoneAfter before archiving what left")
	}
}

func TestDigest(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if w.p.SendDigest(ctx, "day", false) {
		t.Fatal("an empty digest is not sent")
	}
	w.p.Submit(ctx, req("good2"))
	w.p.Changes = func(ctx context.Context, since time.Time) []DigestChange {
		return []DigestChange{{At: w.now, Summary: "New: container gluetun"}}
	}
	d := w.p.BuildDigest(ctx, "day", "en")
	if d.Empty || !strings.Contains(d.Text, "Today: 1 change in the homelab") || !strings.Contains(d.Text, "Try good2") {
		t.Fatalf("digest: %q", d.Text)
	}
	if es := w.p.BuildDigest(ctx, "day", "es"); !strings.HasPrefix(es.Text, "Hoy: 1 cambio en el homelab, 0 avisos y 1 acción hecha del piloto.") { // spanish:ok expected Spanish translation
		t.Fatalf("Spanish digest: %q", es.Text)
	}
	if !w.p.SendDigest(ctx, "day", false) || w.notified[len(w.notified)-1].Kind != "pilot.digest" {
		t.Fatal("digest not sent")
	}
}

func TestReadOnlyNeverActsOnTheHomelab(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.p.ReadOnly = true
	for _, a := range []string{pilotgate.UpdatesPatch, pilotgate.RunbooksOnAlert} {
		w.set.Policies[a] = "auto"
		if d := w.p.Decide(ctx, pilotgate.Request{Action: a, Target: "update:1:sonarr", Title: "x"}); d.Mode != pilotgate.Never || !strings.Contains(d.Note, "read-only") {
			t.Fatalf("%s in read-only mode: %+v", a, d)
		}
	}
	// What only changes Farranest itself still runs.
	if d := w.p.Decide(ctx, req("a")); d.Mode != pilotgate.Auto {
		t.Fatalf("Farranest's own changes: %+v", d)
	}
	if d := w.p.Decide(ctx, pilotgate.Request{Action: pilotgate.MonitorsArchive, Target: "service:1", Title: "x"}); d.Mode != pilotgate.Auto {
		t.Fatalf("archiving is one of them: %+v", d)
	}
}

// Running a runbook needs "read" besides what its steps need: the route and
// Runner.Run both ask for it. With "restart" alone every on_alert failed 403
// once.
func TestApplyRunbookCarriesReadAndRestart(t *testing.T) {
	w := newWorld(t)
	w.doer.resp = map[string]string{"POST /api/v1/runbooks/restart/run": `{"id":9}`}
	a := &Action{ID: 1, Params: json.RawMessage(`{"runbookId":"restart","target":"1:jellyfin","incidentId":3,"monitorId":5}`)}
	if _, link, err := applyRunbook(context.Background(), w.p, a); err != nil || link != "/runbooks/runs/9" {
		t.Fatalf("apply: %q %v", link, err)
	}
	got := w.doer.scope["POST /api/v1/runbooks/restart/run"]
	for _, want := range []string{"read", "restart"} {
		if !slices.Contains(got, want) {
			t.Fatalf("scopes %v: missing %q", got, want)
		}
	}
}

// An alert restarts its container with the built-in restart runbook.
func TestDetectRunbooks(t *testing.T) {
	w := newWorld(t)
	started := w.now.Add(-5 * time.Minute).Format(time.RFC3339)
	w.doer.resp = map[string]string{
		"GET /api/v1/incidents": `[{"id":3,"monitorId":5,"monitorName":"Jellyfin","startedAt":"` + started + `"},
			{"id":4,"monitorId":7,"monitorName":"Immich","startedAt":"` + started + `"}]`,
		"GET /api/v1/containers": `[{"id":"1:jellyfin","machineId":1,"name":"jellyfin","monitorId":5},
			{"id":"1:immich-server","machineId":1,"name":"immich-server","monitorId":7}]`,
	}
	got := map[string]runbookParams{}
	for _, r := range w.p.detectRunbooks(context.Background()) {
		var in runbookParams
		json.Unmarshal(r.Params, &in)
		got[r.Target] = in
	}
	if in := got["incident:3"]; in.RunbookID != "restart" || in.Target != "1:jellyfin" {
		t.Errorf("jellyfin: %+v", in)
	}
	if in := got["incident:4"]; in.RunbookID != "restart" || in.Target != "1:immich-server" {
		t.Errorf("immich: %+v", in)
	}
}

// farranest.pilot=off on a container keeps the pilot's hands off it, also when
// an alert would restart it.
func TestLabelOffStopsRunbookOnAlert(t *testing.T) {
	w := newWorld(t)
	started := w.now.Add(-5 * time.Minute).Format(time.RFC3339)
	w.doer.resp = map[string]string{
		"GET /api/v1/incidents": `[{"id":3,"monitorId":5,"monitorName":"Jellyfin","startedAt":"` + started + `"},
			{"id":4,"monitorId":7,"monitorName":"Immich","startedAt":"` + started + `"}]`,
		"GET /api/v1/containers": `[{"id":"1:jellyfin","machineId":1,"name":"jellyfin","monitorId":5},
			{"id":"1:immich-server","machineId":1,"name":"immich-server","monitorId":7}]`,
	}
	var asked []string
	w.p.Labels = func(id string) map[string]string {
		asked = append(asked, id)
		return map[string]string{"farranest.pilot": "off"}
	}
	reqs := w.p.detectRunbooks(context.Background())
	if len(reqs) != 2 {
		t.Fatalf("setup: %d proposals", len(reqs))
	}
	for _, r := range reqs {
		if d := w.p.Decide(context.Background(), r); d.Mode != pilotgate.Never {
			t.Errorf("%s with farranest.pilot=off: %+v", r.Target, d)
		}
	}
	if !slices.Contains(asked, "1:jellyfin") || !slices.Contains(asked, "1:immich-server") {
		t.Errorf("labels asked for %v", asked)
	}
}

// acceptDoer answers the monitor list as it is before and after the accept.
type acceptDoer struct {
	fakeDoer
	accepted bool
	before   string
	after    string
}

func (d *acceptDoer) Do(ctx context.Context, c caller.Caller, method, path string, body any, h map[string]string) (int, json.RawMessage, error) {
	if method == "POST" && strings.HasSuffix(path, "/accept") {
		d.accepted = true
		d.fakeDoer.Do(ctx, c, method, path, body, h)
		return 201, json.RawMessage(`{"id":40}`), nil
	}
	if path == allMonitors {
		d.fakeDoer.Do(ctx, c, method, path, body, h)
		if d.accepted {
			return 200, json.RawMessage(d.after), nil
		}
		return 200, json.RawMessage(d.before), nil
	}
	return d.fakeDoer.Do(ctx, c, method, path, body, h)
}

// Accepting a service reuses the container monitor Farranest already had: undoing
// it must give that monitor back, not delete it (with its history).
func TestUndoAcceptKeepsTheAdoptedContainerMonitor(t *testing.T) {
	w := newWorld(t)
	d := &acceptDoer{fakeDoer: fakeDoer{fail: map[string]int{}},
		before: `[{"id":7,"type":"docker","name":"sonarr (container)"}]`,
		after:  `[{"id":7,"type":"docker","serviceId":40},{"id":8,"type":"http","serviceId":40}]`}
	w.p.Doer = d
	ctx := context.Background()
	a := &Action{ID: 1, Action: pilotgate.ServicesAccept, Params: json.RawMessage(`{"discoveredId":3}`)}
	undo, _, err := applyAccept(ctx, w.p, a)
	if err != nil {
		t.Fatal(err)
	}
	a.undo, _ = json.Marshal(undo)
	if err := undoAccept(ctx, w.p, a); err != nil {
		t.Fatal(err)
	}
	if d.called("DELETE /api/v1/monitors/7") {
		t.Fatal("undo deleted the container monitor that existed before the accept")
	}
	if !d.called("PATCH /api/v1/monitors/7") || !d.called("DELETE /api/v1/monitors/8") || !d.called("DELETE /api/v1/services/40") {
		t.Fatalf("undo calls: %v", d.calls)
	}
}

func TestSkippedDoneIsNotAFailureNorCounted(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.set.Policies["test.act"] = "auto"
	w.set.MaxPerHour = 1
	d := w.p.Decide(ctx, req("a"))
	if d.Mode != pilotgate.Auto {
		t.Fatalf("auto: %+v", d)
	}
	w.p.Done(ctx, d.ID, fmt.Errorf("%w: the tag already points to another image", pilotgate.ErrSkipped))
	var state string
	w.p.DB.QueryRow(`SELECT state FROM pilot_actions WHERE id=?`, d.ID).Scan(&state)
	if state != "skipped" {
		t.Fatalf("state %q, want skipped", state)
	}
	for _, n := range w.notified {
		if n.Kind == "pilot.failed" {
			t.Fatalf("a skipped action sent %+v", n)
		}
	}
	if d := w.p.Decide(ctx, req("b")); d.Mode != pilotgate.Auto {
		t.Fatalf("a skipped action used up the hourly limit: %+v", d)
	}
}

// A skipped action changed nothing: "Undo" on its audit entry must not
// run the handler's undo.
func TestSkippedActionCannotBeUndone(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	d := w.p.Submit(ctx, req("skip1"))
	w.now = w.now.Add(2 * time.Minute)
	w.p.verifyDue(ctx)
	a, _ := w.p.get(ctx, d.ID)
	if a.State != "skipped" || a.Undoable {
		t.Fatalf("%s undoable=%v", a.State, a.Undoable)
	}
	for _, n := range w.notified {
		if n.Kind == "pilot.failed" || n.Kind == "pilot.undone" {
			t.Fatalf("a skipped action sent %+v", n)
		}
	}
	if err := w.p.undo(ctx, d.ID, "a person from the audit page", false); !errors.Is(err, ErrNotUndoable) {
		t.Fatalf("undo of a skipped action: %v", err)
	}
	if w.doer.called("POST /undo/skip1") {
		t.Fatal("the handler's undo ran for an action that changed nothing")
	}
}

// A remedy runs its task and counts as done when its run ends with code 0,
// whatever the incident does; it fails if the run ends badly or never.
func TestRemedyRunsAndIsVerifiedByItsRun(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	a := &Action{ID: 1, Params: json.RawMessage(`{"taskId":3,"task":"remedy-dpkg","machineId":4,"incidentId":3,"monitorId":5}`)}
	if _, _, err := applyRunbook(ctx, w.p, a); err != nil || !w.doer.called("POST /api/v1/tasks/3/run") {
		t.Fatalf("apply: %v %v", err, w.doer.calls)
	}
	if got := w.doer.scope["POST /api/v1/tasks/3/run"]; !slices.Contains(got, "restart") {
		t.Fatalf("scopes %v", got)
	}
	start := w.now
	a.AppliedAt = &start
	a.undo = []byte(string(a.Params))
	w.doer.resp = map[string]string{"GET /api/v1/tasks?machine=4": `[{"id":3,"jobId":8}]`}
	run := func(result string, at time.Time) {
		w.doer.resp["GET /api/v1/jobs/8"] = fmt.Sprintf(`{"runs":[{"start":%d,"result":"ok"},{"start":%d,"result":%q,"message":"dpkg: error"}]}`, start.Add(-time.Hour).UnixMilli(), at.UnixMilli(), result)
	}
	// Nothing yet, an old run only, or still running: wait.
	if pending, _, err := verifyRunbook(ctx, w.p, a); !pending || err != nil {
		t.Fatalf("no run yet: %v %v", pending, err)
	}
	run("running", start.Add(time.Second))
	if pending, _, err := verifyRunbook(ctx, w.p, a); !pending || err != nil {
		t.Fatalf("running: %v %v", pending, err)
	}
	// The incident being still open says nothing about a remedy.
	w.doer.resp["GET /api/v1/incidents?monitorId=5"] = `[{"id":3}]`
	w.doer.resp["GET /api/v1/monitors/5"] = `{"type":"job"}`
	run("ok", start.Add(time.Second))
	if pending, res, err := verifyRunbook(ctx, w.p, a); pending || err != nil || !strings.Contains(res, "code 0") {
		t.Fatalf("ok: %v %q %v", pending, res, err)
	}
	run("failed", start.Add(time.Second))
	if _, _, err := verifyRunbook(ctx, w.p, a); err == nil || !strings.Contains(err.Error(), "dpkg: error") {
		t.Fatalf("failed: %v", err)
	}
	w.doer.resp["GET /api/v1/jobs/8"] = `{"runs":[]}`
	w.now = start.Add(remedyDeadline + time.Minute)
	if _, _, err := verifyRunbook(ctx, w.p, a); err == nil {
		t.Fatal("never ended: failed")
	}
}

// An agent's action that waits for a person is told by ntfy with buttons
// whose tokens are kept hashed; a rule's proposal sends nothing.
func TestAskFromAnAgentNotifiesWithButtons(t *testing.T) {
	w := newWorld(t)
	w.p.PublicURL = func() string { return "https://farranest.home.arpa/" }
	w.set.Policies = map[string]string{"test.act": "ask"}
	ctx := context.Background()
	r := req("agent1")
	r.Source, r.Reason = "agent:watchdog", "gluetun down"
	d := w.p.Submit(ctx, r)
	if d.Mode != pilotgate.Ask || len(w.notified) != 1 {
		t.Fatalf("%+v %d", d, len(w.notified))
	}
	n := w.notified[0]
	if !strings.Contains(n.Title, "watchdog") || len(n.Actions) != 2 || !strings.HasPrefix(n.Actions[0].URL, fmt.Sprintf("https://farranest.home.arpa/api/v1/approvals/pilot/%d/approve?t=", d.ID)) {
		t.Fatalf("%+v", n)
	}
	var okHash []byte
	w.p.DB.QueryRow(`SELECT approve_token FROM pilot_actions WHERE id=?`, d.ID).Scan(&okHash)
	tok := n.Actions[0].URL[strings.Index(n.Actions[0].URL, "t=")+2:]
	if h := sha256.Sum256([]byte(tok)); !bytes.Equal(h[:], okHash) {
		t.Fatal("only the hash is kept")
	}
	w.p.Submit(ctx, req("rule1"))
	if len(w.notified) != 1 {
		t.Fatal("a rule's proposal sends no notice")
	}
}

// What does not fit in the notice can't be approved from it.
func TestAskTooLongForANotice(t *testing.T) {
	w := newWorld(t)
	w.p.PublicURL = func() string { return "https://farranest.home.arpa/" }
	w.set.Policies = map[string]string{"test.act": "ask"}
	r := req("agent1")
	r.Source, r.Detail = "agent:watchdog", strings.Repeat("+ # a comment\n", 100)+"+ privileged: true"
	d := w.p.Submit(context.Background(), r)
	if d.Mode != pilotgate.Ask || len(w.notified) != 1 {
		t.Fatalf("%+v %d", d, len(w.notified))
	}
	n := w.notified[0]
	if len(n.Actions) != 1 || n.Actions[0].Action != "view" || !strings.Contains(n.Message, "does not fit") {
		t.Errorf("%+v", n)
	}
	var tokens int
	var reason string
	w.p.DB.QueryRow(`SELECT (approve_token IS NOT NULL) + (reject_token IS NOT NULL), reason FROM pilot_actions WHERE id=?`, d.ID).Scan(&tokens, &reason)
	if tokens != 0 || !strings.HasSuffix(reason, "privileged: true") {
		t.Errorf("%d %q", tokens, reason)
	}
}

// The hub died while applying an approved action: at start the review item
// is reopened (decided_at cleared) and the pilot ends the action failed and
// closes the item, instead of an item no one can approve and whose «reject»
// would rewrite an action that may have run.
func TestApprovedActionInterruptedByARestart(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.set.Policies["test.act"] = "ask"
	d := w.p.Decide(ctx, req("crash1"))
	var rid int64
	w.p.DB.QueryRow(`SELECT review_id FROM pilot_actions WHERE id=?`, d.ID).Scan(&rid)
	// What approve leaves behind when the hub stops inside it.
	w.p.DB.Exec(`UPDATE review_items SET decided_at=1, decided_by='sam' WHERE id=?`, rid)
	w.p.DB.Exec(`UPDATE pilot_actions SET state='applying', note='Approved by sam' WHERE id=?`, d.ID)
	w.p.Review.Reopen(ctx)
	w.p.recoverInterrupted(ctx)
	a, _ := w.p.get(ctx, d.ID)
	if a.State != "failed" || a.Result == nil || !strings.Contains(*a.Result, "restarted") {
		t.Fatalf("action: %+v", a)
	}
	if it, _, _ := w.p.Review.Get(ctx, rid); it.State != "approved" {
		t.Fatalf("review item: %+v", it)
	}
	if _, err := w.p.Review.Decide(ctx, rid, "reject", "kim"); !errors.Is(err, review.ErrDecided) {
		t.Fatalf("reject after recovery: %v", err)
	}
}

// «Reject» on a proposal that is no longer waiting leaves the action as it is.
func TestRejectDoesNotRewriteAnAppliedAction(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.set.Policies["test.act"] = "ask"
	d := w.p.Decide(ctx, req("done1"))
	var rid int64
	w.p.DB.QueryRow(`SELECT review_id FROM pilot_actions WHERE id=?`, d.ID).Scan(&rid)
	w.p.DB.Exec(`UPDATE pilot_actions SET state='done' WHERE id=?`, d.ID)
	if _, err := w.p.Review.Decide(ctx, rid, "reject", "kim"); err != nil {
		t.Fatal(err)
	}
	if a, _ := w.p.get(ctx, d.ID); a.State != "done" {
		t.Fatalf("rewritten as %s", a.State)
	}
}

// An approved action whose apply fails stays failed and its item closed: the
// failure is in the action, and a reopened item could only be rejected.
func TestApprovedActionThatFailsClosesItsItem(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.set.Policies["test.act"] = "ask"
	w.doer.fail["POST /apply/bad2"] = 500
	d := w.p.Decide(ctx, req("bad2"))
	var rid int64
	w.p.DB.QueryRow(`SELECT review_id FROM pilot_actions WHERE id=?`, d.ID).Scan(&rid)
	if _, err := w.p.Review.Decide(ctx, rid, "approve", "sam"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if it, _, _ := w.p.Review.Get(ctx, rid); it.State != "approved" {
		t.Fatalf("review item: %+v", it)
	}
	if a, _ := w.p.get(ctx, d.ID); a.State != "failed" {
		t.Fatalf("action: %s", a.State)
	}
	if n := w.notified[len(w.notified)-1]; n.Kind != "pilot.failed" || !strings.Contains(n.Message, "Approved by sam") {
		t.Fatalf("whoever approved is not told it failed: %+v", n)
	}
}

// The hub died after the action ran (verifying) or was rejected, before the
// review item was closed: at start the item closes with what happened, and
// with who decided.
func TestRestartClosesItemsWhoseActionNoLongerWaits(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.set.Policies["test.act"] = "ask"
	item := func(target, state string) int64 {
		d := w.p.Decide(ctx, req(target))
		var rid int64
		w.p.DB.QueryRow(`SELECT review_id FROM pilot_actions WHERE id=?`, d.ID).Scan(&rid)
		w.p.DB.Exec(`UPDATE review_items SET decided_at=1, decided_by='sam' WHERE id=?`, rid)
		w.p.DB.Exec(`UPDATE pilot_actions SET state=? WHERE id=?`, state, d.ID)
		return rid
	}
	ran, no, waits := item("ran1", "verifying"), item("no1", "rejected"), item("wait1", "awaiting")
	w.p.DB.Exec(`UPDATE review_items SET decided_at=NULL, decided_by=NULL WHERE id=?`, waits)
	w.p.recoverInterrupted(ctx)
	w.p.Review.Reopen(ctx)
	for rid, want := range map[int64]string{ran: "approved", no: "rejected", waits: "open"} {
		it, _, _ := w.p.Review.Get(ctx, rid)
		if it.State != want || want != "open" && it.DecidedBy != "sam" {
			t.Errorf("item %d: %s by %q, want %s by sam", rid, it.State, it.DecidedBy, want)
		}
	}
}

// An automatic action (no review item) caught applying by a restart ends
// failed, so its target can be acted on again; if its flow resumes and
// reports, the real outcome replaces the restart's.
func TestAutomaticActionInterruptedByARestart(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	d := w.p.Decide(ctx, req("auto1"))
	if d.Mode != pilotgate.Auto {
		t.Fatalf("%+v", d)
	}
	w.p.recoverInterrupted(ctx)
	if a, _ := w.p.get(ctx, d.ID); a.State != "failed" {
		t.Fatalf("still %s", a.State)
	}
	if d2 := w.p.Decide(ctx, req("auto1")); d2.ID == d.ID || d2.Mode != pilotgate.Auto {
		t.Fatalf("the target stays «in progress»: %+v", d2)
	}
	w.p.Done(ctx, d.ID, nil)
	if a, _ := w.p.get(ctx, d.ID); a.State == "failed" {
		t.Fatal("the flow's own outcome was ignored")
	}
}

// An action whose flow is still going (an update waiting for its PR to be
// merged) is not taken for interrupted at start, nor audited or notified.
func TestRestartLeavesActionsWhoseFlowIsAlive(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	d := w.p.Decide(ctx, req("pr1"))
	gone := w.p.Decide(ctx, req("gone1"))
	w.p.Running = func(_ context.Context, id int64) bool { return id == d.ID }
	n := len(w.notified)
	w.p.recoverInterrupted(ctx)
	if a, _ := w.p.get(ctx, d.ID); a.State != "applying" {
		t.Fatalf("a live flow's action became %s", a.State)
	}
	if a, _ := w.p.get(ctx, gone.ID); a.State != "failed" {
		t.Fatalf("an interrupted one stays %s", a.State)
	}
	if len(w.notified) != n+1 || w.notified[n].Kind != "pilot.failed" {
		t.Fatalf("notices: %+v", w.notified[n:])
	}
	var audits int
	w.p.DB.QueryRow(`SELECT count(*) FROM audit WHERE summary LIKE '%restarted while applying%'`).Scan(&audits)
	// Again: nothing new was interrupted, nothing new is audited.
	w.p.recoverInterrupted(ctx)
	var again int
	w.p.DB.QueryRow(`SELECT count(*) FROM audit WHERE summary LIKE '%restarted while applying%'`).Scan(&again)
	if audits != 1 || again != 1 || len(w.notified) != n+1 {
		t.Fatalf("audits %d then %d, notices %d", audits, again, len(w.notified)-n)
	}
}

// The digest doesn't list as waiting an approval being carried out.
func TestDigestSkipsItemsBeingDecided(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.set.Policies["test.act"] = "ask"
	d := w.p.Decide(ctx, req("dig1"))
	var rid int64
	w.p.DB.QueryRow(`SELECT review_id FROM pilot_actions WHERE id=?`, d.ID).Scan(&rid)
	w.p.DB.Exec(`UPDATE review_items SET decided_at=1, decided_by='sam' WHERE id=?`, rid)
	for _, a := range w.p.BuildDigest(ctx, "day", "en").Awaiting {
		if a.ID == rid {
			t.Fatal("an item in progress counted as waiting")
		}
	}
}

// A proposal approved after its incident closed is not run, and whoever
// approved it hears it.
func TestApproveSkipsAClosedIncident(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.p.DB.Exec(`INSERT INTO monitors(id,config,created_at) VALUES(5,'{}',0)`)
	w.p.DB.Exec(`INSERT INTO incidents(id,monitor_id,status,started_at,ended_at,cause) VALUES(3,5,'down',0,NULL,'x')`)
	w.set.Policies["runbooks.on_alert"] = "ask"
	d := w.p.Decide(ctx, pilotgate.Request{Action: pilotgate.RunbooksOnAlert, Target: "incident:3", Title: "Restart x", Source: "agent:watchdog",
		Params: json.RawMessage(`{"runbookId":"restart","target":"1:x","incidentId":3,"monitorId":5}`)})
	var rid int64
	w.p.DB.QueryRow(`SELECT review_id FROM pilot_actions WHERE id=?`, d.ID).Scan(&rid)
	w.p.DB.Exec(`UPDATE incidents SET ended_at=1 WHERE id=3`)
	if _, err := w.p.Review.Decide(ctx, rid, "approve", "sam"); !errors.Is(err, review.ErrDecided) {
		t.Fatalf("approved: %v", err)
	}
	a, _ := w.p.get(ctx, d.ID)
	if a.State != "skipped" || a.Result == nil || !strings.Contains(*a.Result, "the alert already closed") || w.doer.called("POST /api/v1/runbooks/restart/run") {
		t.Fatalf("%+v %v", a, w.doer.calls)
	}
}

// running is a pilot a person turned on, every rule automatic (a new
// install starts paused, every rule asking).
func running() settings.Pilot {
	p := settings.DefaultPilot()
	p.Paused = false
	for k := range p.Policies {
		p.Policies[k] = "auto"
	}
	return p
}
