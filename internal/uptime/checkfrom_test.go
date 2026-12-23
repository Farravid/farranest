package uptime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func fromMachine(name string, machine int64) Config {
	return Config{Name: name, Type: "http", Target: "http://127.0.0.1:8080", CheckFrom: machine, Retries: 1}
}

// openIncident takes the monitor down, as its loop would.
func openIncident(t *testing.T, te *testEngine, id int64) {
	t.Helper()
	te.Apply(id, Observation{At: time.Now(), Outcome: OutcomeFail, Message: "down"})
	if v, _ := te.View(id); v.Status != StatusDown {
		t.Fatalf("status %s", v.Status)
	}
}

func endReason(t *testing.T, te *testEngine, id int64) string {
	t.Helper()
	var s string
	if err := te.DB.QueryRow(`SELECT coalesce(end_reason,'') FROM incidents WHERE monitor_id=? ORDER BY id DESC LIMIT 1`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCheckFromOnlyWhereAnAgentCanCheck(t *testing.T) {
	for _, typ := range Types {
		c := Config{Type: typ, CheckFrom: 3}
		c.ApplyDefaults()
		if want := typ == "http" || typ == "tcp" || typ == "ping" || typ == "dns"; (c.CheckFrom != 0) != want {
			t.Errorf("%s: %d", typ, c.CheckFrom)
		}
	}
}

func TestPauseCheckedFrom(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	gone, _ := te.Create(ctx, fromMachine("inside", 3))
	managed, _ := te.Create(ctx, fromMachine("from the file", 3))
	other, _ := te.Create(ctx, fromMachine("elsewhere", 4))
	hub, _ := te.Create(ctx, fromMachine("hub", 0))
	te.mons[managed.ID].configKey = "file"
	openIncident(t, te, gone.ID)

	names, err := te.PauseCheckedFrom(ctx, 3, "Paused: atlas left")
	if err != nil || strings.Join(names, ",") != "from the file,inside" {
		t.Fatalf("%v %v", names, err)
	}
	for _, id := range []int64{gone.ID, managed.ID} {
		v, _ := te.View(id)
		if !v.Paused || v.CheckFrom != 3 || v.LastMessage != "Paused: atlas left" {
			t.Errorf("%+v", v)
		}
	}
	if v, _ := te.View(managed.ID); v.ConfigKey != "file" {
		t.Error("the configuration file lost its monitor")
	}
	if r := endReason(t, te, gone.ID); r != reasonMachineGone {
		t.Errorf("incident: %q", r)
	}
	for _, id := range []int64{other.ID, hub.ID} {
		if v, _ := te.View(id); v.Paused {
			t.Errorf("%s was paused too", v.Name)
		}
	}
	// It is what a restart finds.
	var cfg string
	te.DB.QueryRow(`SELECT config FROM monitors WHERE id=?`, gone.ID).Scan(&cfg)
	if !strings.Contains(cfg, `"paused":true`) || !strings.Contains(cfg, `"checkFrom":3`) {
		t.Error(cfg)
	}
}

func TestCheckFromUnknownMachine(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	known := true
	te.CanCheckFrom = func(id int64) bool { return known && id == 3 }
	if _, err := te.Create(ctx, fromMachine("a", 9)); !errors.Is(err, errCheckMachine) {
		t.Errorf("create: %v", err)
	}
	v, err := te.Create(ctx, fromMachine("a", 3))
	if err != nil {
		t.Fatal(err)
	}
	cfg, token, _ := te.Snapshot(v.ID)
	to9 := cfg
	to9.CheckFrom = 9
	if _, err := te.Update(ctx, to9); !errors.Is(err, errCheckMachine) {
		t.Errorf("update: %v", err)
	}

	known = false
	te.PauseCheckedFrom(ctx, 3, "Paused: gone")
	if _, err := te.SetPaused(ctx, v.ID, false); !errors.Is(err, errCheckMachine) {
		t.Errorf("resume: %v", err)
	}
	// Still paused it can be renamed, or moved to the hub and resumed.
	paused, _, _ := te.Snapshot(v.ID)
	paused.Name = "b"
	if _, err := te.Update(ctx, paused); err != nil {
		t.Errorf("rename: %v", err)
	}
	paused.CheckFrom = 0
	if _, err := te.Update(ctx, paused); err != nil {
		t.Errorf("to the hub: %v", err)
	}
	if _, err := te.SetPaused(ctx, v.ID, false); err != nil {
		t.Errorf("resume from the hub: %v", err)
	}
	// Undo brings back the old choice, paused.
	if _, _, err := te.Restore(ctx, cfg, token, 0); err != nil {
		t.Fatal(err)
	}
	if v, _ := te.View(v.ID); !v.Paused || v.CheckFrom != 3 || !strings.HasPrefix(v.LastMessage, "Paused") {
		t.Errorf("undo: %+v", v)
	}
}

func TestChangingCheckFromStartsOver(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	v, _ := te.Create(ctx, fromMachine("a", 0))
	openIncident(t, te, v.ID)
	cfg, _, _ := te.Snapshot(v.ID)
	cfg.CheckFrom = 3
	if v, err := te.Update(ctx, cfg); err != nil || v.Status != StatusUnknown {
		t.Fatalf("%s %v", v.Status, err)
	}
	if r := endReason(t, te, v.ID); r != reasonRefrom {
		t.Errorf("incident: %q", r)
	}
}

// A saved password doesn't travel to a machine nobody typed it for, nor back.
func TestSecretsAskedAgainOnAnotherMachine(t *testing.T) {
	prev := Config{Type: "http", Target: "http://192.0.2.1", CheckFrom: 3, Headers: []HTTPHeader{{Name: "X-Api-Key", Value: "v1:yek", Secret: true}}}
	for _, to := range []int64{0, 4} {
		next := prev.redacted()
		next.CheckFrom = to
		if err := sealSecrets(&next, &prev, fieldSeal); !errors.Is(err, errSecretNeededFrom) {
			t.Errorf("to %d: %v", to, err)
		}
		next = prev.redacted()
		next.CheckFrom, next.Headers[0].Value = to, "typed"
		if err := sealSecrets(&next, &prev, fieldSeal); err != nil {
			t.Errorf("typed again, to %d: %v", to, err)
		}
	}
}

func TestDestinationsLeaveOutAgentChecks(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	te.Create(ctx, Config{Name: "own", Type: "http", Target: "http://own.example.com"})
	te.Create(ctx, Config{Name: "far", Type: "http", Target: "http://far.example.com", CheckFrom: 3})
	ds := te.Destinations()
	if len(ds) != 1 || !strings.HasPrefix(ds[0].Destination, "own.") {
		t.Errorf("%+v", ds)
	}
}
