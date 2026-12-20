package uptime

import (
	"context"
	"strings"
	"testing"
)

// Monitor secrets of 0.x are resealed in place; other fields survive.
func TestResealLegacyMonitors(t *testing.T) {
	te := newTestEngine(t)
	_, err := te.DB.Exec(`INSERT INTO monitors(config, state, created_at) VALUES(?, '{}', 0)`,
		`{"name":"x","type":"http","target":"https://app.home.arpa","auth":"bearer","authSecret":"v1:old","headers":[{"name":"X-Key","value":"v1:h","secret":true},{"name":"Accept","value":"v1:plain"}],"futureField":7}`)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	reseal := func(field, sealed string) (string, bool, error) {
		seen[sealed] = field
		return "v2:" + sealed[3:], true, nil
	}
	if n, err := ResealLegacy(context.Background(), te.DB, reseal); err != nil || n != 0 {
		t.Fatalf("reseal: %d %v", n, err)
	}
	var cfg string
	te.DB.QueryRow(`SELECT config FROM monitors`).Scan(&cfg)
	for _, want := range []string{`"authSecret":"v2:old"`, `"value":"v2:h"`, `"value":"v1:plain"`, `"futureField":7`} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("%s missing in %s", want, cfg)
		}
	}
	if seen["v1:old"] != FieldAuthSecret || seen["v1:h"] != FieldHeader || seen["v1:plain"] != "" {
		t.Fatalf("fields: %v", seen)
	}
}

// S32: a password in the target of a stored monitor moves to sealed basic auth.
func TestLiftStoredURLCredentials(t *testing.T) {
	te := newTestEngine(t)
	te.DB.Exec(`INSERT INTO monitors(config, state, created_at) VALUES(?, '{}', 0)`,
		`{"name":"x","type":"http","target":"https://alex:hunter2@app.home.arpa/health","futureField":7}`)
	if err := LiftStoredURLCredentials(context.Background(), te.DB, fieldSeal); err != nil {
		t.Fatal(err)
	}
	var cfg string
	te.DB.QueryRow(`SELECT config FROM monitors`).Scan(&cfg)
	if strings.Contains(cfg, "hunter2") {
		t.Fatalf("password still in clear: %s", cfg)
	}
	for _, want := range []string{`"target":"https://app.home.arpa/health"`, `"auth":"basic"`, `"authUser":"alex"`, `"authSecret":"v1:2retnuh"`, `"futureField":7`} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("%s missing in %s", want, cfg)
		}
	}
}

// S32: a monitor created or edited with credentials in the URL keeps them
// sealed and returns a target without them.
func TestMonitorTargetUserinfoRejectedOrRedacted(t *testing.T) {
	te := newTestEngine(t)
	te.Seal = fieldSeal
	ctx := context.Background()
	v, err := te.Create(ctx, Config{Name: "api", Type: "http", Target: "https://alex:hunter2@api.example.com/"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(v.Config.Target, "hunter2") || strings.Contains(v.Config.Target, "alex@") || v.Config.Auth != "basic" || v.Config.AuthUser != "alex" {
		t.Fatalf("created: %+v", v.Config)
	}
	var cfg string
	te.DB.QueryRow(`SELECT config FROM monitors WHERE id=?`, v.Config.ID).Scan(&cfg)
	if strings.Contains(cfg, "hunter2") {
		t.Fatalf("stored in clear: %s", cfg)
	}
	c := v.Config
	c.Target = "https://alex:other@api.example.com/"
	v, err = te.Update(ctx, c)
	if err != nil || strings.Contains(v.Config.Target, "other") {
		t.Fatalf("update: %+v %v", v.Config, err)
	}
}
