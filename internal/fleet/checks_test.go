package fleet

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/farravid/farranest/internal/agent"
	"github.com/farravid/farranest/internal/agentproto"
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
		"rejected":  func(f *Fleet, id int64) error { return f.Reject(context.Background(), id) },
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
