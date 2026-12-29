package runbooks

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/store"
)

// fakeDoer records calls and answers from a handler.
type fakeDoer struct {
	mu     sync.Mutex
	calls  []doneCall
	handle func(method, path string, body any) (int, any)
}

type doneCall struct {
	Method, Path string
	Body         any
	Headers      map[string]string
	Actor        string
}

func (f *fakeDoer) Do(ctx context.Context, c caller.Caller, method, path string, body any, headers map[string]string) (int, json.RawMessage, error) {
	f.mu.Lock()
	f.calls = append(f.calls, doneCall{method, path, body, headers, c.Actor})
	f.mu.Unlock()
	st, out := f.handle(method, path, body)
	b, _ := json.Marshal(out)
	return st, b, nil
}

func (f *fakeDoer) effectful() []doneCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []doneCall
	for _, c := range f.calls {
		if c.Method != "GET" && !strings.HasSuffix(c.Path, "/check") {
			out = append(out, c)
		}
	}
	return out
}

func newRunner(t *testing.T, d *fakeDoer) *Runner {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &Runner{DB: st.DB, Doer: d, Sleep: func(context.Context, time.Duration) error { return nil }}
}

var operator = caller.Caller{Kind: "apikey", Name: "hermes", Actor: "key:hermes", Scopes: []string{"read", "logs", "restart"}}
var reader = caller.Caller{Kind: "apikey", Name: "n8n", Actor: "key:n8n", Scopes: []string{"read"}}

func cannedFleet(method, path string, body any) (int, any) {
	switch {
	case method == "GET" && path == "/api/v1/machines":
		return 200, []map[string]any{{"id": 1, "name": "atlas", "hostname": "atlas", "local": true}}
	case method == "GET" && path == "/api/v1/containers":
		return 200, []map[string]any{
			{"id": "1:jellyfin", "machineId": 1, "name": "jellyfin", "state": "running", "monitorId": 5},
			{"id": "1:speedtest", "machineId": 1, "name": "speedtest", "state": "exited"},
			{"id": "1:immich-server", "machineId": 1, "name": "immich-server", "state": "running", "monitorId": 7},
			{"id": "1:gluetun", "machineId": 1, "name": "gluetun", "state": "running", "monitorId": 8},
			{"id": "1:qbittorrent", "machineId": 1, "name": "qbittorrent", "state": "running", "monitorId": 9, "networkMode": "container:gluetun"},
			{"id": "1:prowlarr", "machineId": 1, "name": "prowlarr", "state": "running", "networkMode": "container:gluetun"},
			{"id": "1:sonarr", "machineId": 1, "name": "sonarr", "state": "exited", "networkMode": "container:gluetun"},
			{"id": "2:other", "machineId": 2, "name": "other", "state": "running", "networkMode": "container:gluetun"},
		}
	case method == "GET" && strings.HasPrefix(path, "/api/v1/monitors/"):
		id := strings.TrimPrefix(path, "/api/v1/monitors/")
		name := map[string]string{"5": "Jellyfin", "7": "Immich", "8": "Gluetun", "9": "qBittorrent"}[id]
		if name == "" {
			break
		}
		n, _ := strconv.Atoi(id)
		return 200, map[string]any{"id": n, "name": name, "status": "up"}
	}
	return 404, map[string]string{"error": "not_found"}
}

func TestRestartAnyContainer(t *testing.T) {
	d := &fakeDoer{handle: func(method, path string, body any) (int, any) {
		switch {
		case method == "POST" && path == "/api/v1/maintenance":
			return 201, map[string]any{"id": 9}
		case method == "POST" && strings.HasSuffix(path, "/restart"):
			return 200, map[string]any{"verified": true, "message": "running"}
		case method == "GET" && (path == "/api/v1/containers/1:jellyfin" || path == "/api/v1/containers/1:speedtest"):
			return 200, map[string]any{"state": "running"}
		case method == "DELETE" && path == "/api/v1/maintenance/9":
			return 200, map[string]any{}
		case method == "POST" && path == "/api/v1/monitors/5/check":
			return 200, map[string]any{"status": "up"}
		}
		return cannedFleet(method, path, body)
	}}
	r := newRunner(t, d)
	ctx := context.Background()
	if all := r.Views(ctx); len(all) != 1 || all[0].ID != RestartID || all[0].Target != "container" || all[0].Scope != "restart" {
		t.Fatalf("only the built-in restart: %+v", all)
	}

	r.Now = func() time.Time { return time.Date(2026, 7, 1, 13, 50, 0, 0, time.UTC) }
	r.Location = func() *time.Location { return time.FixedZone("", 2*3600) }
	// With a monitor: maintenance and verify by the monitor's id.
	run, err := r.Run(ctx, operator, RestartID, Options{Target: "jellyfin", IncidentID: 3})
	if err != nil || run.Status != "succeeded" || run.RunbookID != RestartID || run.RunbookName != "Restart jellyfin" || len(run.Steps) != 4 {
		t.Fatalf("run %v %+v", err, run)
	}
	if out := run.Steps[0].Message; !strings.HasPrefix(out, "Window 9 open until 15:5") {
		t.Errorf("%q is not in the time zone of Settings", out)
	}
	eff := d.effectful()
	want := []string{"POST /api/v1/maintenance", "POST /api/v1/containers/1:jellyfin/restart", "DELETE /api/v1/maintenance/9"}
	if len(eff) != len(want) {
		t.Fatalf("effectful calls %v", eff)
	}
	for i, c := range eff {
		if c.Method+" "+c.Path != want[i] {
			t.Errorf("call %d = %s %s, want %s", i, c.Method, c.Path, want[i])
		}
	}
	if ids := eff[0].Body.(map[string]any)["monitorIds"]; !slices.Equal(ids.([]int64), []int64{5}) {
		t.Errorf("maintenance monitors %v", ids)
	}

	// Without a monitor (and by id): restart and wait only.
	for _, target := range []string{"1:speedtest", " 1:speedtest", " Speedtest "} {
		run, err = r.Run(ctx, operator, RestartID, Options{Target: target})
		if err != nil || run.Status != "succeeded" || len(run.Steps) != 2 {
			t.Fatalf("no monitor, %q: %v %+v", target, err, run)
		}
	}

	var te *TargetError
	for name, o := range map[string]Options{
		"no target":    {},
		"unknown":      {Target: "nadie"},
		"dry, unknown": {Target: "nadie", DryRun: true},
	} {
		if _, err := r.Run(ctx, operator, RestartID, o); !errors.As(err, &te) {
			t.Errorf("%s: want a target error, got %v", name, err)
		}
	}
	if _, err := r.Run(ctx, reader, RestartID, Options{Target: "jellyfin"}); err == nil {
		t.Error("a reader must not restart")
	}
	if _, err := r.Run(ctx, operator, "other", Options{Target: "jellyfin"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("only the restart runbook exists: %v", err)
	}
}

// TestRestartWithDependents: restarting gluetun also restarts the running
// containers that use its network on the same machine, and checks the
// monitors of all of them.
func TestRestartWithDependents(t *testing.T) {
	d := &fakeDoer{handle: func(method, path string, body any) (int, any) {
		switch {
		case method == "POST" && path == "/api/v1/maintenance":
			return 201, map[string]any{"id": 4}
		case method == "POST" && strings.HasSuffix(path, "/restart"):
			return 200, map[string]any{"verified": true}
		case method == "GET" && strings.HasPrefix(path, "/api/v1/containers/"):
			return 200, map[string]any{"state": "running"}
		case method == "DELETE":
			return 200, map[string]any{}
		case method == "POST" && strings.HasSuffix(path, "/check"):
			return 200, map[string]any{"status": "up"}
		}
		return cannedFleet(method, path, body)
	}}
	r := newRunner(t, d)
	run, err := r.Run(context.Background(), operator, RestartID, Options{Target: "gluetun"})
	if err != nil || run.Status != "succeeded" || run.RunbookName != "Restart gluetun and 2 that use its network" {
		t.Fatalf("%v %+v", err, run)
	}
	var got []string
	for _, c := range d.effectful() {
		got = append(got, c.Method+" "+c.Path)
	}
	want := []string{"POST /api/v1/maintenance", "POST /api/v1/containers/1:gluetun/restart", "POST /api/v1/containers/1:qbittorrent/restart",
		"POST /api/v1/containers/1:prowlarr/restart", "DELETE /api/v1/maintenance/4"}
	if !slices.Equal(got, want) {
		t.Fatalf("calls %v, want %v", got, want)
	}
	if ids := d.effectful()[0].Body.(map[string]any)["monitorIds"]; !slices.Equal(ids.([]int64), []int64{8, 9}) {
		t.Errorf("maintenance monitors %v", ids)
	}
	// Three containers, each allowed 120 s to come back, one after another.
	w := d.effectful()[0].Body.(map[string]any)
	if got := w["endsAt"].(time.Time).Sub(w["startsAt"].(time.Time)); got < 3*120*time.Second {
		t.Errorf("the window covers only %s", got)
	}
	if !slices.ContainsFunc(run.Steps, func(s StepResult) bool { return s.Message == "gluetun running and healthy" }) {
		t.Errorf("steps %+v", run.Steps)
	}
}

// A hub restart leaves no run waiting for an end that will never come.
func TestStartFailsInterruptedRuns(t *testing.T) {
	r := newRunner(t, &fakeDoer{})
	if _, err := r.DB.Exec(`INSERT INTO runbook_runs(runbook_id,runbook_name,actor,actor_kind,status,started_at) VALUES('restart','Restart web','key:hermes','apikey','running',1)`); err != nil {
		t.Fatal(err)
	}
	r.Start(context.Background())
	var status string
	var ended sql.NullInt64
	r.DB.QueryRow(`SELECT status, ended_at FROM runbook_runs`).Scan(&status, &ended)
	if status != "failed" || !ended.Valid {
		t.Fatalf("%s %v", status, ended)
	}
}

func TestRestartAmbiguousName(t *testing.T) {
	d := &fakeDoer{handle: func(method, path string, body any) (int, any) {
		if path == "/api/v1/containers" {
			return 200, []map[string]any{{"id": "1:web", "machineId": 1, "name": "web"}, {"id": "2:web", "machineId": 2, "name": "web"}}
		}
		return cannedFleet(method, path, body)
	}}
	r := newRunner(t, d)
	_, err := r.Run(context.Background(), operator, RestartID, Options{Target: "web"})
	if err == nil || !strings.Contains(err.Error(), "1:web, 2:web") {
		t.Fatalf("ambiguous name must list the ids: %v", err)
	}
}

var immich = Options{Target: "immich-server"}

func immichDoer(restartStatus int) *fakeDoer {
	polls := 0
	return &fakeDoer{handle: func(method, path string, body any) (int, any) {
		switch {
		case method == "POST" && path == "/api/v1/maintenance":
			return 201, map[string]any{"id": 33}
		case method == "POST" && path == "/api/v1/containers/1:immich-server/restart":
			if restartStatus != 200 {
				return restartStatus, map[string]string{"error": "docker", "message": "the proxy does not answer"}
			}
			return 200, map[string]any{"verified": true, "message": "running"}
		case method == "GET" && path == "/api/v1/containers/1:immich-server":
			polls++
			if polls == 1 {
				return 200, map[string]any{"state": "restarting"}
			}
			return 200, map[string]any{"state": "running", "health": "healthy"}
		case method == "DELETE" && path == "/api/v1/maintenance/33":
			return 200, map[string]any{}
		case method == "POST" && path == "/api/v1/monitors/7/check":
			return 200, map[string]any{"status": "up"}
		}
		return cannedFleet(method, path, body)
	}}
}

func TestRunHappyPathHeadersAndIdempotency(t *testing.T) {
	d := immichDoer(200)
	r := newRunner(t, d)
	ctx := context.Background()
	run, err := r.Run(ctx, operator, RestartID, Options{Target: "immich-server", IncidentID: 42, IdempotencyKey: "k1"})
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "succeeded" || run.Actor != "key:hermes" || *run.IncidentID != 42 {
		t.Fatalf("run: %+v", run)
	}
	for _, s := range run.Steps {
		if s.Status != "ok" {
			t.Fatalf("step %d %s: %s", s.Index, s.Status, s.Message)
		}
	}
	eff := d.effectful()
	want := []string{"POST /api/v1/maintenance", "POST /api/v1/containers/1:immich-server/restart", "DELETE /api/v1/maintenance/33"}
	if len(eff) != len(want) {
		t.Fatalf("effectful calls %v", eff)
	}
	keys := map[string]bool{}
	for i, c := range eff {
		if c.Method+" "+c.Path != want[i] {
			t.Errorf("call %d = %s %s, want %s", i, c.Method, c.Path, want[i])
		}
		if c.Headers["X-Farranest-Incident"] != "42" || c.Headers["X-Farranest-Runbook-Run"] == "" || c.Actor != "key:hermes" {
			t.Errorf("headers %v actor %s", c.Headers, c.Actor)
		}
		k := c.Headers["Idempotency-Key"]
		if k == "" || keys[k] {
			t.Errorf("per-step idempotency key missing or repeated: %q", k)
		}
		keys[k] = true
	}
	for _, c := range d.calls {
		if c.Method == "GET" && c.Headers["Idempotency-Key"] != "" {
			t.Errorf("reads must not carry an idempotency key: %v", c)
		}
	}
	// Same request again: same run, nothing done twice.
	again, err := r.Run(ctx, operator, RestartID, Options{Target: "immich-server", IncidentID: 42, IdempotencyKey: "k1"})
	if err != nil || again.ID != run.ID {
		t.Fatalf("retry must return the same run: %v %d vs %d", err, again.ID, run.ID)
	}
	if len(d.effectful()) != 3 {
		t.Error("retry acted again")
	}
	stored, _ := r.GetRun(ctx, run.ID)
	if stored.Status != "succeeded" || len(stored.Steps) != 4 || stored.EndedAt == nil {
		t.Errorf("stored run %+v", stored)
	}
}

func TestStopsAtFirstFailure(t *testing.T) {
	d := immichDoer(502)
	r := newRunner(t, d)
	run, _ := r.Run(context.Background(), operator, RestartID, immich)
	if run.Status != "failed" {
		t.Fatalf("status %s", run.Status)
	}
	got := []string{}
	for _, s := range run.Steps {
		got = append(got, s.Status)
	}
	if !slices.Equal(got, []string{"ok", "failed", "skipped", "skipped"}) {
		t.Fatalf("steps %v", got)
	}
	if !strings.Contains(run.Steps[1].Message, "the proxy does not answer") {
		t.Errorf("message %q", run.Steps[1].Message)
	}
	eff := d.effectful()
	if last := eff[len(eff)-1]; last.Method != "DELETE" || last.Path != "/api/v1/maintenance/33" {
		t.Errorf("the failed run must close its maintenance window, last call %v", last)
	}
}

func TestDryRunActsOnNothing(t *testing.T) {
	d := immichDoer(200)
	r := newRunner(t, d)
	run, err := r.Run(context.Background(), operator, RestartID, Options{Target: "immich-server", DryRun: true})
	if err != nil || run.Status != "succeeded" || !run.DryRun {
		t.Fatalf("dry run %v %+v", err, run)
	}
	if eff := d.effectful(); len(eff) != 0 {
		t.Fatalf("dry run made effectful calls: %v", eff)
	}
	if !strings.HasPrefix(run.Steps[1].Message, "Would do:") {
		t.Errorf("message %q", run.Steps[1].Message)
	}
	// A read-only caller may dry-run, and learns what it would lack.
	run, err = r.Run(context.Background(), reader, RestartID, Options{Target: "immich-server", DryRun: true})
	if err != nil || run.Status != "failed" || !strings.Contains(run.Steps[1].Message, "restart") {
		t.Fatalf("read-only dry run %v %+v", err, run.Steps[1])
	}
}

func TestPermissionRefused(t *testing.T) {
	d := immichDoer(200)
	r := newRunner(t, d)
	_, err := r.Run(context.Background(), reader, RestartID, immich)
	var fe *ForbiddenError
	if !errors.As(err, &fe) || !slices.Equal(fe.Required, []string{"restart"}) {
		t.Fatalf("err %v", err)
	}
	if len(d.calls) != 0 {
		t.Error("refused run made calls")
	}
	if runs, _ := r.Runs(context.Background(), "", 10); len(runs) != 0 {
		t.Error("refused run was stored")
	}
}

func TestReadOnlyOnlyDryRuns(t *testing.T) {
	d := immichDoer(200)
	r := newRunner(t, d)
	r.ReadOnly = true
	if _, err := r.Run(context.Background(), operator, RestartID, immich); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("real run in read-only mode: %v", err)
	}
	if len(d.calls) != 0 {
		t.Errorf("refused run made calls: %v", d.calls)
	}
	if run, err := r.Run(context.Background(), operator, RestartID, Options{Target: "immich-server", DryRun: true}); err != nil || run.Status != "succeeded" {
		t.Fatalf("dry run still works: %v %+v", err, run)
	}
}

func TestRoutesMountAndHandlers(t *testing.T) {
	d := immichDoer(200)
	r := newRunner(t, d)
	mux := http.NewServeMux()
	who := operator
	for _, rt := range r.Routes() {
		h := rt.Handler
		mux.HandleFunc(rt.Method+" "+rt.Path, func(w http.ResponseWriter, req *http.Request) { h(w, req, who) })
	}
	do := func(method, path string, body string, hdr map[string]string) (int, map[string]any, []any) {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var obj map[string]any
		var arr []any
		json.Unmarshal(rec.Body.Bytes(), &obj)
		json.Unmarshal(rec.Body.Bytes(), &arr)
		return rec.Code, obj, arr
	}
	if code, _, arr := do("GET", "/api/v1/runbooks", "", nil); code != 200 || len(arr) != 1 {
		t.Fatalf("list %d %v", code, arr)
	}
	if code, obj, _ := do("POST", "/api/v1/runbooks/restart/run", `{"dryRun":true}`, nil); code != 400 || obj["error"] != "bad_target" {
		t.Fatalf("restart without target %d %v", code, obj)
	}
	code, obj, _ := do("POST", "/api/v1/runbooks/restart/run", `{"dryRun":true,"target":"immich-server"}`, nil)
	if code != 200 || obj["dryRun"] != true || obj["status"] != "succeeded" {
		t.Fatalf("dry run %d %v", code, obj)
	}
	who = reader
	if code, obj, _ := do("POST", "/api/v1/runbooks/restart/run", `{"target":"immich-server"}`, nil); code != 403 || obj["required"] != "restart" {
		t.Fatalf("forbidden %d %v", code, obj)
	}
	if code, _, _ := do("POST", "/api/v1/runbooks/nada/run", `{}`, nil); code != 404 {
		t.Fatalf("unknown runbook %d", code)
	}
	if code, _, arr := do("GET", "/api/v1/runbooks/runs?runbook=restart", "", nil); code != 200 || len(arr) != 1 {
		t.Fatalf("runs %d %v", code, arr)
	}
	code, got, _ := do("GET", "/api/v1/runbooks/runs/1", "", nil)
	if code != 200 || got["runbookId"] != "restart" {
		t.Fatalf("run get %d %v", code, got)
	}
}

func TestRunsBeforeContinuesAfterTheCursor(t *testing.T) {
	r := newRunner(t, &fakeDoer{})
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if _, err := r.DB.Exec(`INSERT INTO runbook_runs(runbook_id,runbook_name,actor,actor_kind,status,started_at) VALUES('restart','Restart','sam','user','succeeded',?)`, 1_700_000_000_000+int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	first, _ := r.RunsBefore(ctx, "", 2, 0)
	r.DB.Exec(`INSERT INTO runbook_runs(runbook_id,runbook_name,actor,actor_kind,status,started_at) VALUES('restart','Restart','sam','user','succeeded',1700000009000)`)
	next, _ := r.RunsBefore(ctx, "", 2, first[1].ID)
	last, _ := r.RunsBefore(ctx, "", 2, next[1].ID)
	var ids []int64
	for _, x := range append(append(first, next...), last...) {
		ids = append(ids, x.ID)
	}
	if len(ids) != 5 || ids[0] != 5 || ids[4] != 1 {
		t.Fatalf("pages gave ids %v, want 5 4 3 2 1", ids)
	}
}
