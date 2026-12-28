package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
)

func sealV1(key [32]byte, plain string) string {
	block, _ := aes.NewCipher(key[:])
	aead, _ := cipher.NewGCM(block)
	nonce := make([]byte, aead.NonceSize())
	rand.Read(nonce)
	return "v1:" + base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte(plain), nil))
}

// An install of 0.x (v1 secrets) starts with the same key: everything is
// resealed as v2, keeps working, and a v1 value put back later is refused.
func TestResealSecretsMigratesV1Install(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	k := secrets.KeysFrom("an-install-of-version-zero-key-0001")
	hub, _ := json.Marshal(sealV1(k.Legacy, strings.Repeat("s", 32)))
	st.DB.Exec(`INSERT INTO kv(key,value) VALUES(?,?)`, fleet.KeyKV, string(hub))
	all := settings.Defaults("")
	all.Notifications.Ntfy.Token = sealV1(k.Legacy, "tk_ntfy")
	all.Updates.Git.Token = sealV1(k.Legacy, "tk_git")
	st.PutJSON(ctx, "settings", all)

	box, _ := secrets.New(k)
	set, err := settings.Load(ctx, st, box, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := resealSecrets(ctx, st, box, set, false, log); err != nil {
		t.Fatal(err)
	}
	got := set.Get()
	if set.Reveal(settings.FieldNtfyToken, got.Notifications.Ntfy.Token) != "tk_ntfy" || secrets.IsLegacy(got.Notifications.Ntfy.Token) {
		t.Fatalf("ntfy token: %q", got.Notifications.Ntfy.Token)
	}
	s, _ := hubKey(ctx, st.DB)
	if secrets.IsLegacy(s) {
		t.Fatal("hub key not resealed")
	}

	// Next start: someone puts a v1 value (an old git token) in the ntfy field.
	set.Update(ctx, func(a *settings.All) error { a.Notifications.Ntfy.Token = sealV1(k.Legacy, "tk_git"); return nil })
	box2, _ := secrets.New(k)
	set2, _ := settings.Load(ctx, st, box2, "")
	if err := resealSecrets(ctx, st, box2, set2, false, log); err != nil {
		t.Fatal(err)
	}
	if v := set2.Reveal(settings.FieldNtfyToken, set2.Get().Notifications.Ntfy.Token); v != "" {
		t.Fatalf("a v1 value opened after the migration: %q", v)
	}
}

// S31: a wrong key does not start.
func TestResealSecretsRefusesWrongKey(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	right, _ := secrets.New(secrets.KeysFrom("the-right-key-of-this-install-00001"))
	s, _ := right.Seal(fleet.KeyField, strings.Repeat("s", 32))
	b, _ := json.Marshal(s)
	st.DB.Exec(`INSERT INTO kv(key,value) VALUES(?,?)`, fleet.KeyKV, string(b))
	all := settings.Defaults("")
	all.Notifications.Ntfy.Token, _ = right.Seal(settings.FieldNtfyToken, "tk")
	st.PutJSON(ctx, "settings", all)
	before := dump(t, st)
	wrong, _ := secrets.New(secrets.KeysFrom("a-wrong-key-typed-by-mistake-000002"))
	set, _ := settings.Load(ctx, st, wrong, "")
	if err := resealSecrets(ctx, st, wrong, set, false, log); !errors.Is(err, fleet.ErrWrongKey) {
		t.Fatalf("wrong key: %v", err)
	}
	if after := dump(t, st); after != before {
		t.Fatalf("a refused start changed the database:\n%s\n---\n%s", before, after)
	}
	// Changing keys: the old one as previous reseals, and the new one starts.
	next, _ := secrets.New(secrets.KeysFrom("a-wrong-key-typed-by-mistake-000002"), secrets.KeysFrom("the-right-key-of-this-install-00001"))
	set, _ = settings.Load(ctx, st, next, "")
	if err := resealSecrets(ctx, st, next, set, false, log); err != nil {
		t.Fatalf("rotation: %v", err)
	}
	if err := checkHubKey(ctx, st.DB, wrong); err != nil {
		t.Fatalf("after rotation the new key opens the hub key: %v", err)
	}
}

// dump is every row the migration may touch, to compare before and after.
func dump(t *testing.T, st *store.Store) string {
	t.Helper()
	var b strings.Builder
	for _, q := range []string{`SELECT key||'='||value FROM kv ORDER BY key`, `SELECT id||'='||config FROM monitors ORDER BY id`,
		`SELECT id||'='||totp_secret||'|'||totp_pending FROM users ORDER BY id`, `SELECT id||'='||coalesce(undo,'') FROM audit ORDER BY id`} {
		rows, err := st.DB.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s string
			rows.Scan(&s)
			b.WriteString(s + "\n")
		}
		rows.Close()
	}
	return b.String()
}

// v1Install is a 0.x database: v1 hub identity, settings, a monitor and
// audit copies kept for undo.
func v1Install(t *testing.T, k secrets.Keys) *store.Store {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	hub, _ := json.Marshal(sealV1(k.Legacy, strings.Repeat("s", 32)))
	st.DB.Exec(`INSERT INTO kv(key,value) VALUES(?,?)`, fleet.KeyKV, string(hub))
	all := settings.Defaults("")
	all.Notifications.Ntfy.Token = sealV1(k.Legacy, "tk_ntfy")
	st.PutJSON(ctx, "settings", all)
	prev := settings.Defaults("")
	prev.Notifications.Ntfy.Token = sealV1(k.Legacy, "tk_before")
	prev.Proxmox.Secret = sealV1(k.Legacy, "pve-before")
	undoSettings, _ := json.Marshal(audit.NewUndo("settings.restore", prev))
	mon := `{"id":7,"name":"api","type":"http","target":"https://alex:hunter2@api.example.com/","headers":[{"name":"X-Key","value":"` + sealV1(k.Legacy, "k-before") + `","secret":true}]}`
	undoMon, _ := json.Marshal(audit.Undo{Kind: "monitor.restore", Data: json.RawMessage(`{"config":` + mon + `,"token":""}`)})
	undoSvc, _ := json.Marshal(audit.Undo{Kind: "service.restore", Data: json.RawMessage(`{"service":{"id":3},"monitor":{"config":` + mon + `,"token":""}}`)})
	for _, u := range [][]byte{undoSettings, undoMon, undoSvc} {
		if _, err := st.DB.Exec(`INSERT INTO audit(at,actor,action,undo) VALUES(1,'admin','x',?)`, string(u)); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

// The undo copies of 0.x are resealed too: undoing a change made before the
// migration puts back values that open, and no password stays in a target.
func TestResealSecretsResealsUndoCopies(t *testing.T) {
	ctx := context.Background()
	k := secrets.KeysFrom("an-install-of-version-zero-key-0001")
	st := v1Install(t, k)
	box, _ := secrets.New(k)
	set, _ := settings.Load(ctx, st, box, "")
	if err := resealSecrets(ctx, st, box, set, false, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	undo := func(id int) audit.Undo {
		var raw string
		st.DB.QueryRow(`SELECT undo FROM audit WHERE id=?`, id).Scan(&raw)
		var u audit.Undo
		json.Unmarshal([]byte(raw), &u)
		return u
	}
	var prev settings.All
	json.Unmarshal(undo(1).Data, &prev)
	if v := set.Reveal(settings.FieldNtfyToken, prev.Notifications.Ntfy.Token); v != "tk_before" {
		t.Fatalf("settings undo copy opens to %q", v)
	}
	if v := set.Reveal(settings.FieldProxmoxSecret, prev.Proxmox.Secret); v != "pve-before" {
		t.Fatalf("proxmox secret in the undo copy opens to %q", v)
	}
	for _, id := range []int{2, 3} {
		var d struct {
			Config  uptime.Config `json:"config"`
			Monitor *struct {
				Config uptime.Config `json:"config"`
			} `json:"monitor"`
		}
		json.Unmarshal(undo(id).Data, &d)
		cfg := d.Config
		if d.Monitor != nil {
			cfg = d.Monitor.Config
		}
		if cfg.Target != "https://api.example.com/" || set.Reveal(uptime.FieldAuthSecret, cfg.AuthSecret) != "hunter2" ||
			len(cfg.Headers) != 1 || set.Reveal(uptime.FieldHeader, cfg.Headers[0].Value) != "k-before" {
			t.Fatalf("undo copy %d: %+v", id, cfg)
		}
	}
}

// A migration cut short (the hub key and the settings resealed, the rest not,
// no mark) finishes on the next start.
func TestResealSecretsResumesAfterInterruption(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	k := secrets.KeysFrom("an-install-of-version-zero-key-0001")
	st := v1Install(t, k)
	box, _ := secrets.New(k)
	set, _ := settings.Load(ctx, st, box, "")
	resealHubKey(ctx, st.DB, box)
	set.ResealLegacy(ctx)
	// The process dies here. Next start:
	box2, _ := secrets.New(k)
	set2, _ := settings.Load(ctx, st, box2, "")
	if err := resealSecrets(ctx, st, box2, set2, false, log); err != nil {
		t.Fatal(err)
	}
	if v := set2.Reveal(settings.FieldNtfyToken, set2.Get().Notifications.Ntfy.Token); v != "tk_ntfy" {
		t.Fatalf("ntfy token: %q", v)
	}
	if d := dump(t, st); strings.Contains(d, "v1:") {
		t.Fatalf("v1 values left:\n%s", d)
	}
}

// Back to 0.x after the migration and then forward again: 0.x made a new v1
// identity. The key is right; the hub says what happened, not «wrong key».
func TestResealSecretsDetectsDowngrade(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	k := secrets.KeysFrom("an-install-of-version-zero-key-0001")
	st := v1Install(t, k)
	box, _ := secrets.New(k)
	set, _ := settings.Load(ctx, st, box, "")
	if err := resealSecrets(ctx, st, box, set, false, log); err != nil {
		t.Fatal(err)
	}
	hub, _ := json.Marshal(sealV1(k.Legacy, strings.Repeat("n", 32))) // what 0.x writes
	st.DB.Exec(`UPDATE kv SET value=? WHERE key=?`, string(hub), fleet.KeyKV)
	box2, _ := secrets.New(k)
	set2, _ := settings.Load(ctx, st, box2, "")
	err := resealSecrets(ctx, st, box2, set2, false, log)
	if !errors.Is(err, errDowngraded) {
		t.Fatalf("downgrade: %v", err)
	}
}

// An undo copy whose secret does not open (from another key) cannot be
// written again: it must not ask the person to on every start.
func TestResealSecretsNoWarningForUndoCopies(t *testing.T) {
	ctx := context.Background()
	k := secrets.KeysFrom("an-install-of-version-zero-key-0001")
	st := v1Install(t, k)
	other := secrets.KeysFrom("a-key-this-install-had-long-ago-0003")
	prev := settings.Defaults("")
	prev.Notifications.Ntfy.Token = sealV1(other.Legacy, "tk_lost")
	u, _ := json.Marshal(audit.NewUndo("settings.restore", prev))
	st.DB.Exec(`INSERT INTO audit(at,actor,action,undo) VALUES(1,'admin','x',?)`, string(u))
	for i := 0; i < 2; i++ {
		var out strings.Builder
		log := slog.New(slog.NewTextHandler(&out, nil))
		box, _ := secrets.New(k)
		set, _ := settings.Load(ctx, st, box, "")
		if err := resealSecrets(ctx, st, box, set, false, log); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "level=WARN") {
			t.Fatalf("start %d warns:\n%s", i+1, out.String())
		}
	}
}

func TestResealTokensOfOutsideServers(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	old := secrets.KeysFrom("the-old-key-of-this-install-0000001")
	now := secrets.KeysFrom("the-new-key-of-this-install-0000002")
	was, _ := secrets.New(old)
	sealed, _ := was.Seal("outside.1", `{"token":"tok"}`)
	st.DB.Exec(`INSERT INTO outside_servers(id,name,slug,url,secret,created_at) VALUES(1,'Web','web','https://search.example.com/mcp',?,1)`, sealed)
	box, _ := secrets.New(now, old)
	set, _ := settings.Load(ctx, st, box, "")
	if err := resealSecrets(ctx, st, box, set, false, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	st.DB.QueryRow(`SELECT secret FROM outside_servers`).Scan(&sealed)
	alone, _ := secrets.New(now)
	if v, err := alone.Open("outside.1", sealed); err != nil || !strings.Contains(v, "tok") {
		t.Fatalf("%q %v", v, err)
	}
}
