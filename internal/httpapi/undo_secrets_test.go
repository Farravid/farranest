package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/uptime"
)

// An undo whose saved secrets no longer open (sealed by 0.x or by a key
// changed since) keeps the current ones and says so, instead of putting back
// a token that looks set and sends nothing.
func TestUndoKeepsSecretsThatNoLongerOpen(t *testing.T) {
	c := newServer(t)
	c.setup()
	ctx := context.Background()
	set := c.srv.Settings
	now, _ := set.Seal(settings.FieldNtfyToken, "tk_now")
	set.Update(ctx, func(a *settings.All) error { a.Notifications.Ntfy.Token = now; return nil })
	old := set.Get()
	old.Notifications.Ntfy.Token = "v2:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" // does not open
	old.Notifications.Ntfy.Topic = "before"
	id := c.srv.Audit.Record(ctx, "admin", "settings.notifications", "settings:notifications", "x", audit.NewUndo("settings.restore", old))
	if resp, out := c.do("POST", fmt.Sprintf("/api/v1/audit/%d/undo", id), nil, true); resp.StatusCode != 204 {
		t.Fatalf("undo: %d %v", resp.StatusCode, out)
	}
	got := set.Get().Notifications.Ntfy
	if got.Topic != "before" || set.Reveal(settings.FieldNtfyToken, got.Token) != "tk_now" {
		t.Fatalf("after undo: topic %q, token opens to %q", got.Topic, set.Reveal(settings.FieldNtfyToken, got.Token))
	}
	var n int
	c.srv.Store.DB.QueryRow(`SELECT count(*) FROM audit WHERE action='undo.secrets_kept'`).Scan(&n)
	if n != 1 {
		t.Fatalf("no notice of the kept secret: %d", n)
	}
}

// Undoing a monitor change keeps a current secret the saved one can't
// replace, and moves credentials in a saved target to sealed basic auth (S32).
func TestUndoMonitorKeepsSecretAndLiftsCredentials(t *testing.T) {
	c := newServer(t)
	c.setup()
	ctx := context.Background()
	v, err := c.srv.Engine.Create(ctx, uptime.Config{Name: "api", Type: "http", Target: "https://api.example.com/",
		Headers: []uptime.HTTPHeader{{Name: "X-Key", Value: "k-now", Secret: true}}})
	if err != nil {
		t.Fatal(err)
	}
	saved := v.Config
	saved.Headers = []uptime.HTTPHeader{{Name: "X-Key", Value: "v2:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", Secret: true}}
	saved.Target = "https://alex:hunter2@api.example.com/"
	id := c.srv.Audit.Record(ctx, "admin", "monitor.update", "monitor", "x", audit.NewUndo("monitor.restore", monitorSnap{Config: saved}))
	if resp, out := c.do("POST", fmt.Sprintf("/api/v1/audit/%d/undo", id), nil, true); resp.StatusCode != 204 {
		t.Fatalf("undo: %d %v", resp.StatusCode, out)
	}
	var stored string
	c.srv.Store.DB.QueryRow(`SELECT config FROM monitors WHERE id=?`, v.Config.ID).Scan(&stored)
	var cfg uptime.Config
	json.Unmarshal([]byte(stored), &cfg)
	if strings.Contains(stored, "hunter2") || cfg.Target != "https://api.example.com/" || cfg.Auth != "basic" || cfg.AuthUser != "alex" ||
		c.srv.Settings.Reveal(uptime.FieldAuthSecret, cfg.AuthSecret) != "hunter2" {
		t.Fatalf("credentials not lifted: %s", stored)
	}
	if len(cfg.Headers) != 1 || c.srv.Settings.Reveal(uptime.FieldHeader, cfg.Headers[0].Value) != "k-now" {
		t.Fatalf("header secret not kept: %s", stored)
	}
}

// With no current value to keep, the undo says it left the secret empty,
// not that it kept it.
func TestUndoSaysWhenItClearsASecret(t *testing.T) {
	c := newServer(t)
	c.setup()
	ctx := context.Background()
	old := c.srv.Settings.Get()
	old.Notifications.Ntfy.Token = "v2:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" // does not open
	id := c.srv.Audit.Record(ctx, "admin", "settings.notifications", "settings:notifications", "x", audit.NewUndo("settings.restore", old))
	if resp, out := c.do("POST", fmt.Sprintf("/api/v1/audit/%d/undo", id), nil, true); resp.StatusCode != 204 {
		t.Fatalf("undo: %d %v", resp.StatusCode, out)
	}
	var kept, cleared int
	c.srv.Store.DB.QueryRow(`SELECT count(*) FROM audit WHERE action='undo.secrets_kept'`).Scan(&kept)
	c.srv.Store.DB.QueryRow(`SELECT count(*) FROM audit WHERE action='undo.secrets_cleared'`).Scan(&cleared)
	if kept != 0 || cleared != 1 {
		t.Fatalf("kept %d, cleared %d", kept, cleared)
	}
}
