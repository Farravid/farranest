package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agent"
	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/netcheck"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
)

// checkPeer answers checks.run with fn.
type checkPeer struct {
	fn func(ctx context.Context, args any) (json.RawMessage, error)
}

func (p *checkPeer) Call(ctx context.Context, name string, args any) (json.RawMessage, error) {
	if name != "checks.run" {
		return nil, &RemoteError{"unknown_command"}
	}
	return p.fn(ctx, args)
}

func (p *checkPeer) Stream(context.Context, string, any, func(agentproto.LogLine)) error { return nil }

// realAgent hands the command to the agent's own code.
func realAgent(allowed bool) *checkPeer {
	cfg := &agent.Config{}
	cfg.Checks.Enabled = allowed
	a := &agent.Agent{Cfg: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	return &checkPeer{func(ctx context.Context, args any) (json.RawMessage, error) {
		m := agentproto.Msg("cmd", args)
		m.Name = "checks.run"
		var out agentproto.Message
		a.Handle(ctx, m, func(r agentproto.Message) { out = r })
		if out.Error != "" {
			return nil, &RemoteError{out.Error}
		}
		return out.Data, nil
	}}
}

func checkFleet(t *testing.T, p Peer, features ...string) (*Fleet, int64) {
	t.Helper()
	f, _ := newFleet(t)
	set, err := settings.Load(context.Background(), &store.Store{DB: f.DB}, f.Box, "")
	if err != nil {
		t.Fatal(err)
	}
	f.Settings = set
	f.Engine.CanCheckFrom = f.CanCheckFrom
	id, err := f.PutDemoMachine(context.Background(), DemoMachine{Name: "atlas", OS: "linux", Approval: "approved", Power: "always"})
	if err != nil {
		t.Fatal(err)
	}
	f.attach(context.Background(), id, p, agentproto.Inventory{OS: "linux", Features: features})
	return f, id
}

func noHub(t *testing.T) uptime.Prober {
	return func(context.Context, uptime.Config) uptime.Observation {
		t.Error("the hub made the check itself")
		return uptime.Observation{Outcome: uptime.OutcomeOK}
	}
}

func checkCfg(id int64, target string) uptime.Config {
	c := uptime.Config{Name: "inside", Type: "http", Target: target, CheckFrom: id, Timeout: 2}
	c.ApplyDefaults()
	return c
}

func TestCheckFromMachine(t *testing.T) {
	var key string
	code := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key = r.Header.Get("X-Api-Key")
		w.WriteHeader(code)
	}))
	defer srv.Close()
	f, id := checkFleet(t, realAgent(true), agentproto.FeatureChecks)
	probe := f.Prober(noHub(t))
	cfg := checkCfg(id, srv.URL)
	sealed, err := f.Settings.Seal(netcheck.FieldHeader, "k-123")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Headers = []uptime.HTTPHeader{{Name: "X-Api-Key", Value: sealed, Secret: true}}
	if o := probe(context.Background(), cfg); o.Outcome != uptime.OutcomeOK || o.LatencyMs == nil || key != "k-123" {
		t.Fatalf("%+v, key %q", o, key)
	}
	if cfg.Headers[0].Value != sealed {
		t.Error("the open secret stayed in the monitor's configuration")
	}
	code = 500
	if o := probe(context.Background(), cfg); o.Outcome != uptime.OutcomeFail {
		t.Errorf("%+v", o)
	}
	srv.Close()
	if o := probe(context.Background(), cfg); o.Outcome != uptime.OutcomeFail || o.NetError {
		t.Errorf("closed port: %+v", o)
	}
	cfg.Headers[0].Value = "sealed with another key"
	if o := probe(context.Background(), cfg); o.Outcome != uptime.OutcomeInconclusive || o.Message != netcheck.ErrCantReveal.Error() {
		t.Errorf("secret that does not open: %+v", o)
	}
}

// Whatever stops the check from being made, the monitor says why and nothing
// counts as an outage.
func TestCannotCheckIsNotAnOutage(t *testing.T) {
	answer := func(s string) *checkPeer {
		return &checkPeer{func(context.Context, any) (json.RawMessage, error) { return json.RawMessage(s), nil }}
	}
	silent := &checkPeer{func(ctx context.Context, _ any) (json.RawMessage, error) {
		return nil, context.DeadlineExceeded
	}}
	dropped := &checkPeer{func(context.Context, any) (json.RawMessage, error) { return nil, ErrNotConnected }}
	for name, c := range map[string]struct {
		peer     Peer
		features []string
		says     string
	}{
		"not connected":   {nil, []string{agentproto.FeatureChecks}, "not connected"},
		"dropped halfway": {dropped, []string{agentproto.FeatureChecks}, "not connected"},
		"not allowed":     {realAgent(true), []string{agentproto.FeatureChecksOff}, "checks.enabled"},
		"refused":         {realAgent(false), []string{agentproto.FeatureChecks}, "did not make the check"},
		"old agent":       {realAgent(true), []string{agentproto.FeatureTaskTriggers}, "update it"},
		"no answer":       {silent, []string{agentproto.FeatureChecks}, "did not answer in time"},
		"nonsense":        {answer(`[1]`), []string{agentproto.FeatureChecks}, "does not understand"},
		"other outcome":   {answer(`{"outcome":"gone"}`), []string{agentproto.FeatureChecks}, "does not understand"},
	} {
		t.Run(name, func(t *testing.T) {
			f, id := checkFleet(t, c.peer, c.features...)
			o := f.Prober(noHub(t))(context.Background(), checkCfg(id, "http://127.0.0.1:1"))
			if o.Outcome != uptime.OutcomeInconclusive || !strings.Contains(o.Message, c.says) {
				t.Errorf("%+v", o)
			}
		})
	}
	f, _ := checkFleet(t, nil)
	if o := f.Prober(noHub(t))(context.Background(), checkCfg(999, "http://127.0.0.1:1")); o.Outcome != uptime.OutcomeInconclusive {
		t.Errorf("unknown machine: %+v", o)
	}
}

func TestAgentCheckTextIsCleaned(t *testing.T) {
	p := &checkPeer{func(context.Context, any) (json.RawMessage, error) {
		return json.Marshal(netcheck.Result{Outcome: "fail", Message: "a\x1b[31m\n\u202eb" + strings.Repeat("x", 5000), NetError: true, Kind: "oom"})
	}}
	f, id := checkFleet(t, p, agentproto.FeatureChecks)
	o := f.Prober(noHub(t))(context.Background(), checkCfg(id, "http://127.0.0.1:1"))
	if strings.ContainsAny(o.Message, "\x1b\n\u202e") || len(o.Message) > 600 || o.NetError || o.Kind != "" {
		t.Errorf("%+v", o)
	}
}

func TestHubDockerIsForbiddenToAgents(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	f, id := checkFleet(t, realAgent(true), agentproto.FeatureChecks)
	_, port, _ := strings.Cut(strings.TrimPrefix(srv.URL, "http://"), ":")
	f.DockerAPI = func() []string { return []string{"unix:///var/run/docker.sock", "tcp://localhost:" + port} }
	if o := f.Prober(noHub(t))(context.Background(), checkCfg(id, srv.URL)); o.Outcome != uptime.OutcomeFail || hits.Load() != 0 {
		t.Errorf("%+v, %d requests", o, hits.Load())
	}
}

func TestMachineLeavesPausesItsChecks(t *testing.T) {
	for name, leave := range map[string]func(*Fleet, int64) error{
		"forgotten": func(f *Fleet, id int64) error { return f.Forget(context.Background(), id) },
		"rejected":  func(f *Fleet, id int64) error { return f.Reject(context.Background(), id, "") },
	} {
		t.Run(name, func(t *testing.T) {
			f, id := checkFleet(t, realAgent(true), agentproto.FeatureChecks)
			v, err := f.Engine.Create(context.Background(), checkCfg(id, "http://127.0.0.1:1"))
			if err != nil {
				t.Fatal(err)
			}
			if err := leave(f, id); err != nil {
				t.Fatal(err)
			}
			v, ok := f.Engine.View(v.ID)
			if !ok || !v.Paused || v.CheckFrom != id || !strings.Contains(v.LastMessage, "atlas") {
				t.Errorf("%v %+v", ok, v)
			}
			if _, err := f.Engine.SetPaused(context.Background(), v.ID, false); err == nil {
				t.Error("resumed without its machine")
			}
			if o := f.Prober(noHub(t))(context.Background(), checkCfg(id, "http://127.0.0.1:1")); o.Outcome != uptime.OutcomeInconclusive {
				t.Errorf("%+v", o)
			}
		})
	}
}

func TestMachineSaysIfItChecks(t *testing.T) {
	for _, c := range []struct {
		peer     Peer
		features []string
		want     string
	}{
		{realAgent(true), []string{agentproto.FeatureChecks}, "ready"},
		{realAgent(true), []string{agentproto.FeatureChecksOff}, "disabled"},
		{nil, []string{agentproto.FeatureChecksOff}, "disabled"},
		{realAgent(true), nil, "old"},
		{nil, []string{agentproto.FeatureTaskTriggers}, "old"},
		{nil, []string{agentproto.FeatureChecks}, "offline"},
		{nil, nil, "offline"},
	} {
		f, id := checkFleet(t, c.peer, c.features...)
		if m, _ := f.Machine(id); m.Checks != c.want {
			t.Errorf("%v %v: %s", c.peer != nil, c.features, m.Checks)
		}
	}
}

// What names a machine that left never comes to mean the next one: a monitor
// checked from it carries secrets.
func TestMachineIDIsNotReused(t *testing.T) {
	ctx := context.Background()
	for _, upgraded := range []bool{false, true} { // machines deleted before the hub kept the last id
		for _, how := range []string{"resume", "restore", "undo"} {
			t.Run(fmt.Sprintf("%s, upgraded %v", how, upgraded), func(t *testing.T) {
				f, id := checkFleet(t, nil)
				cfg := checkCfg(id, "http://127.0.0.1:1")
				f.Engine.Seal, f.Engine.Reveal = f.Settings.Seal, f.Settings.Reveal
				cfg.Headers = []uptime.HTTPHeader{{Name: "X-Api-Key", Value: "k-123", Secret: true}}
				v, err := f.Engine.Create(ctx, cfg)
				if err != nil {
					t.Fatal(err)
				}
				snap, token, _ := f.Engine.Snapshot(v.ID)
				switch how {
				case "restore":
					f.Engine.Delete(ctx, v.ID)
				case "undo": // only the audit entry still names the machine
					moved := snap
					moved.CheckFrom, moved.Headers = 0, nil
					if _, err := f.Engine.Update(ctx, moved); err != nil {
						t.Fatal(err)
					}
					f.Audit.Record(ctx, "admin", "monitor.update", "", "", audit.NewUndo("monitor.restore", map[string]any{"config": snap, "token": token}))
				}
				if err := f.Forget(ctx, id); err != nil {
					t.Fatal(err)
				}
				if upgraded {
					f.DB.Exec(`DELETE FROM kv WHERE key='machines.last_id'`)
				}

				next, err := f.PutDemoMachine(ctx, DemoMachine{Name: "tower", OS: "linux", Approval: "approved", Power: "always"})
				if err != nil {
					t.Fatal(err)
				}
				asked := &checkPeer{func(context.Context, any) (json.RawMessage, error) {
					t.Error("the new machine got the check")
					return nil, ErrNotConnected
				}}
				f.attach(ctx, next, asked, agentproto.Inventory{OS: "linux", Features: []string{agentproto.FeatureChecks}})
				if next == id {
					t.Errorf("machine %d again", id)
				}
				if how == "resume" {
					if _, err := f.Engine.SetPaused(ctx, v.ID, false); err == nil {
						t.Error("resumed")
					}
				} else if _, _, err := f.Engine.Restore(ctx, snap, token, 0); err != nil {
					t.Fatal(err)
				}
				if v, _ := f.Engine.View(v.ID); !v.Paused || v.CheckFrom != id {
					t.Errorf("%+v", v)
				}
				f.Prober(noHub(t))(ctx, snap)
			})
		}
	}
}

func TestMachineIDsWithoutMonitors(t *testing.T) {
	ctx := context.Background()
	f, last := checkFleet(t, nil)
	for i := range 3 {
		if i == 0 { // a hub that has just been updated has no last id yet
			f.DB.Exec(`DELETE FROM kv WHERE key='machines.last_id'`)
		}
		if err := f.Forget(ctx, last); err != nil {
			t.Fatal(err)
		}
		id, err := f.PutDemoMachine(ctx, DemoMachine{Name: "tower", OS: "linux", Approval: "approved", Power: "always"})
		if err != nil || id <= last {
			t.Fatalf("%d after %d: %v", id, last, err)
		}
		last = id
	}
}

// Without a saved id, everything that can bring a check back counts. With one,
// the monitors and the audit log are not read.
func TestLastMachineIDSearch(t *testing.T) {
	ctx := context.Background()
	cfg := map[string]any{"checkFrom": 70}
	named := map[string]func(*Fleet){
		"monitor": func(f *Fleet) {
			// Deleted now: the engine purges the old ones as it starts.
			f.DB.Exec(`INSERT INTO monitors(config,created_at,deleted_at) VALUES('{"checkFrom":70}',1,?)`, time.Now().UnixMilli())
		},
		"monitor undo": func(f *Fleet) {
			f.Audit.Record(ctx, "admin", "monitor.delete", "", "", audit.NewUndo("monitor.restore", map[string]any{"config": cfg}))
		},
		"service undo": func(f *Fleet) {
			f.Audit.Record(ctx, "admin", "service.delete", "", "", audit.NewUndo("service.restore",
				map[string]any{"service": map[string]any{"id": 1}, "monitor": map[string]any{"config": cfg}}))
		},
	}
	saved := map[string]int64{"": 71, "0": 71, "-5": 71, "x": 71, "12x": 71, "99999999999999999999": 71, "40": 41}
	for what, put := range named {
		for value, want := range saved {
			f, _ := checkFleet(t, nil)
			put(f)
			f.DB.Exec(`DELETE FROM kv WHERE key='machines.last_id'`)
			if value != "" {
				f.DB.Exec(`INSERT INTO kv(key,value) VALUES('machines.last_id',?)`, value)
			}
			tx, err := f.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if id, err := lastMachineID(ctx, tx, 1); err != nil || id != want {
				t.Errorf("%s, saved %q: %d, want %d (%v)", what, value, id, want, err)
			}
			tx.Rollback()
		}
	}
}

func TestAgentCheckAnswerIsBounded(t *testing.T) {
	for latency, keep := range map[string]bool{"12.5": true, "0": true, "11999": true, "12001": false, "1e308": false, "-1": false} {
		p := &checkPeer{func(context.Context, any) (json.RawMessage, error) {
			return json.RawMessage(`{"outcome":"ok","latencyMs":` + latency + `}`), nil
		}}
		f, id := checkFleet(t, p, agentproto.FeatureChecks)
		// 2 s of timeout and 10 s of margin.
		if o := f.Prober(noHub(t))(context.Background(), checkCfg(id, "http://127.0.0.1:1")); o.Outcome != uptime.OutcomeOK || (o.LatencyMs != nil) != keep {
			t.Errorf("latency %s: %+v", latency, o)
		}
	}
	for _, latency := range []string{"NaN", "1e999"} {
		p := &checkPeer{func(context.Context, any) (json.RawMessage, error) {
			return json.RawMessage(`{"outcome":"ok","latencyMs":` + latency + `}`), nil
		}}
		f, id := checkFleet(t, p, agentproto.FeatureChecks)
		if o := f.Prober(noHub(t))(context.Background(), checkCfg(id, "http://127.0.0.1:1")); o.Outcome != uptime.OutcomeInconclusive {
			t.Errorf("latency %s: %+v", latency, o)
		}
	}
	p := &checkPeer{func(context.Context, any) (json.RawMessage, error) {
		return json.Marshal(netcheck.Result{Outcome: "ok", Kind: strings.Repeat("a", maxCheckAnswer)})
	}}
	f, id := checkFleet(t, p, agentproto.FeatureChecks)
	if o := f.Prober(noHub(t))(context.Background(), checkCfg(id, "http://127.0.0.1:1")); o.Outcome != uptime.OutcomeInconclusive {
		t.Errorf("a huge answer: %+v", o)
	}
}

// The agent gets a proxy the hub can't resolve, and the log says so once.
func TestUnresolvedDockerEndpointIsNotLost(t *testing.T) {
	const lost = "tcp://docker-proxy.invalid:2375"
	var got []string
	p := &checkPeer{func(_ context.Context, args any) (json.RawMessage, error) {
		got = args.(agentproto.CheckArgs).Forbidden
		return json.RawMessage(`{"outcome":"ok"}`), nil
	}}
	f, id := checkFleet(t, p, agentproto.FeatureChecks)
	var log bytes.Buffer
	f.Log = slog.New(slog.NewTextHandler(&log, nil))
	endpoint := lost
	f.DockerAPI = func() []string { return []string{endpoint} }
	check := func() { f.Prober(noHub(t))(context.Background(), checkCfg(id, "http://127.0.0.1:1")) }
	check()
	check()
	if len(got) != 1 || got[0] != lost || strings.Count(log.String(), lost) != 1 {
		t.Errorf("sent %v, log %q", got, log.String())
	}
	endpoint = "tcp://192.0.2.7:2375"
	check()
	endpoint = lost
	check()
	if strings.Count(log.String(), lost) != 2 {
		t.Errorf("lost again: %q", log.String())
	}
}
