package httpapi

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/configfile"
	"github.com/farravid/farranest/internal/statuspage"
)

const configYAML = `version: 1
monitors:
  blog:
    name: Blog
    type: http
    target: https://blog.example.com
    auth: {type: bearer, token: {env: TEST_BLOG_TOKEN}}
notifications:
  quietHours: {from: "22:00", to: "07:00"}
`

func newConfigServer(t *testing.T, body string) *client {
	t.Setenv("TEST_BLOG_TOKEN", "hunter2")
	path := filepath.Join(t.TempDir(), "farranest.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		sp, err := statuspage.New(&statuspage.Server{Addr: "127.0.0.1:0", DB: s.Store.DB, Views: s.Engine.Views, Settings: s.Settings.Get, Log: s.Log}, os.DirFS("../.."))
		if err != nil {
			t.Fatal(err)
		}
		s.StatusPage = sp
		t.Cleanup(sp.Close)
		s.ConfigFile = &configfile.Service{Path: path, Store: s.Store, Engine: s.Engine, Settings: s.Settings, Notify: s.Notify.Send, Audit: s.Audit, Hub: s.Hub,
			Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Machines: func() []configfile.Machine { return nil }}
		if err := s.ConfigFile.Start(ctx); err != nil {
			t.Fatal(err)
		}
		s.ConfigFile.Check(ctx)
	})
	c.setup()
	return c
}

func TestManagedMonitorOverTheAPI(t *testing.T) {
	c := newConfigServer(t, configYAML)
	_, list := c.doList("GET", "/api/v1/monitors")
	if len(list) != 1 || list[0]["configKey"] != "blog" {
		t.Fatalf("%v", list)
	}
	path := fmt.Sprintf("/api/v1/monitors/%v", list[0]["id"])
	key := c.newKey("claude", []string{"read", "admin", "destructive"}, false)
	for _, x := range []struct {
		method, path string
		body         any
	}{
		{"PATCH", path, map[string]any{"name": "Other"}},
		{"PATCH", path, map[string]any{"paused": true}},
		{"DELETE", path, nil},
	} {
		if resp, out := c.do(x.method, x.path, x.body, true); resp.StatusCode != 409 || out["error"] != "managed" {
			t.Errorf("%s %v: %d %v", x.method, x.body, resp.StatusCode, out)
		}
		// Also with a key, and without asking a person to approve it.
		if code, out := c.bearer(key, x.method, x.path, x.body); code != 409 || out["error"] != "managed" {
			t.Errorf("key, %s %v: %d %v", x.method, x.body, code, out)
		}
	}
	if resp, _ := c.do("POST", "/api/v1/monitors", map[string]any{"name": "Web", "type": "tcp", "target": "192.0.2.4:22"}, true); resp.StatusCode != 201 {
		t.Errorf("the web can't create: %d", resp.StatusCode)
	}
}

func TestManagedQuietHoursOverTheAPI(t *testing.T) {
	c := newConfigServer(t, configYAML)
	_, out := c.do("GET", "/api/v1/settings/notifications", nil, false)
	if m, _ := out["managed"].(map[string]any); m["quietHours"] != true || m["ntfy"] != false {
		t.Fatalf("%v", out["managed"])
	}
	quiet := out["quietHours"].(map[string]any)
	// Saving a page that sends them back as they are is not a change.
	if resp, out := c.do("PUT", "/api/v1/settings/notifications", map[string]any{"quietHours": quiet, "maintenanceNotices": true}, true); resp.StatusCode != 200 {
		t.Errorf("%d %v", resp.StatusCode, out)
	}
	quiet["enabled"] = false
	if resp, out := c.do("PUT", "/api/v1/settings/notifications", map[string]any{"quietHours": quiet}, true); resp.StatusCode != 409 || out["error"] != "managed" {
		t.Errorf("%d %v", resp.StatusCode, out)
	}
}

func TestConfigFileStatusAndExport(t *testing.T) {
	c := newConfigServer(t, configYAML)
	if _, out := c.do("GET", "/api/v1/config-file", nil, false); out["state"] != "ok" || out["monitors"] != 1.0 {
		t.Errorf("%v", out)
	}
	resp, err := c.hc.Get(c.base + "/api/v1/config-file/export")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "blog.example.com") || strings.Contains(string(b), "hunter2") {
		t.Errorf("%d\n%s", resp.StatusCode, b)
	}
	if resp, err := http.Get(c.base + "/api/v1/config-file/export"); err != nil || resp.StatusCode != 401 {
		t.Errorf("without a session: %v %v", resp.StatusCode, err)
	}
}

func TestExportNeedsAnAdmin(t *testing.T) {
	c := newConfigServer(t, configYAML)
	if code, _ := c.bearer(c.newKey("reader", []string{"read"}, false), "GET", "/api/v1/config-file/export", nil); code != 403 {
		t.Errorf("a key that only reads: %d", code)
	}
}

// Archiving a card says which of its monitors stay: the file manages them.
func TestArchivingAServiceWithAManagedMonitor(t *testing.T) {
	c := newConfigServer(t, configYAML)
	blog := c.srv.Engine.Views()[0]
	resp, out := c.do("POST", "/api/v1/services", map[string]any{"name": "Blog", "url": "https://blog.example.com", "monitorId": blog.ID}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("%d %v", resp.StatusCode, out)
	}
	resp, out = c.do("POST", fmt.Sprintf("/api/v1/services/%v/archive", out["id"]), nil, true)
	if kept, _ := out["keptMonitors"].([]any); resp.StatusCode != 200 || len(kept) != 1 || kept[0] != "Blog" {
		t.Errorf("%d %v", resp.StatusCode, out)
	}
	if v, _ := c.srv.Engine.View(blog.ID); v.ArchivedAt != nil {
		t.Error("the managed monitor was archived")
	}
}

// A broken file at the first start leaves a working Farranest that says so.
func TestConfigFileBrokenAtStart(t *testing.T) {
	c := newConfigServer(t, "version: 1\nmonitors:\n  a: {type: http}\n")
	req, _ := http.NewRequest("GET", c.base+"/api/v1/config-file", nil)
	req.Header.Set("Accept-Language", "es")
	resp, err := c.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(b), `"state":"error"`) || !strings.Contains(string(b), `"line":3`) {
		t.Errorf("%s", b)
	}
}

// The public status page has its own names and groups: choosing a managed
// monitor for it, and undoing that, changes neither the monitor nor the
// settings the file decides.
func TestManagedMonitorOnTheStatusPage(t *testing.T) {
	c := newConfigServer(t, configYAML)
	before := c.srv.Engine.Views()[0]
	resp, out := c.do("PUT", "/api/v1/status-page", map[string]any{"enabled": true, "items": []any{map[string]any{"monitorId": before.ID, "name": "News", "group": "Family"}}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("%d %v", resp.StatusCode, out)
	}
	unchanged := func(when string) {
		t.Helper()
		v, _ := c.srv.Engine.View(before.ID)
		if v.Name != "Blog" || v.Group != before.Group || v.ConfigKey != "blog" || !c.srv.Settings.Get().Notifications.Quiet.Enabled {
			t.Errorf("%s: %+v", when, v)
		}
	}
	unchanged("published")
	var entry int64
	if err := c.srv.Store.DB.QueryRow(`SELECT id FROM audit WHERE action='settings.statuspage' ORDER BY id DESC`).Scan(&entry); err != nil {
		t.Fatal(err)
	}
	if resp, out := c.do("POST", fmt.Sprintf("/api/v1/audit/%d/undo", entry), nil, true); resp.StatusCode != 204 || c.srv.Settings.Get().StatusPage.Enabled {
		t.Fatalf("undo: %d %v", resp.StatusCode, out)
	}
	unchanged("undone")
}
