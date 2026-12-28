package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/auth"
	"github.com/farravid/farranest/internal/config"
	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/knowledge"
	"github.com/farravid/farranest/internal/memory"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
	"github.com/farravid/farranest/internal/widgets"
)

type client struct {
	t    *testing.T
	base string
	hc   *http.Client
	csrf string
	srv  *Server
}

func newServer(t *testing.T) *client { return newServerWith(t, nil) }

// newServerWith lets a test add parts (phase 2 fleet) before the routes are built.
func newServerWith(t *testing.T, extra func(ctx context.Context, s *Server)) *client {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var key [32]byte
	key[3] = 1
	box, _ := secrets.New(secrets.Keys{Seal: key})
	set, _ := settings.Load(ctx, st, box, "tcp://127.0.0.1:1")
	hub := events.NewHub()
	out := outbound.New()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	disp := notify.NewDispatcher(set, out, true, log)
	eng := &uptime.Engine{DB: st.DB, Hub: hub, Notifier: disp, Log: log, PublicURL: func() string { return "" }, Seal: set.Seal, Reveal: set.Reveal,
		Probe: func(context.Context, uptime.Config) uptime.Observation {
			return uptime.Observation{At: time.Now(), Outcome: uptime.OutcomeOK, Message: "ok"}
		}}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{CookieSecure: false}
	srv := &Server{
		Cfg: cfg, Store: st, Settings: set, Auth: auth.NewManager(st.DB, box, false, key), Audit: audit.New(st.DB, hub), Hub: hub,
		Engine: eng, Discovery: &discovery.Runner{DB: st.DB, Hub: hub, Settings: set, Out: out, Log: log, Docker: dockerapi.New("tcp://127.0.0.1:1")},
		Notify: disp, Out: out, Weather: &widgets.Weather{Settings: set, Out: out}, Machines: &widgets.Machines{},
		Dist: fstest.MapFS{"index.html": {Data: []byte("<html>farranest</html>")}}, Version: "test", Log: log,
	}
	srv.Knowledge = &knowledge.Store{Docs: os.DirFS("../../website/src/content/docs"), Dir: filepath.Join(t.TempDir(), "skills"),
		Off: func() []string { return set.Get().Skills.Off }}
	srv.Memory = &memory.Memory{DB: st.DB}
	if extra != nil {
		extra(ctx, srv)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	return &client{t: t, base: ts.URL, hc: &http.Client{Jar: jar}, srv: srv}
}

func (c *client) do(method, path string, body any, withCSRF bool) (*http.Response, map[string]any) {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, rd)
	req.Header.Set("Content-Type", "application/json")
	if withCSRF {
		req.Header.Set("X-Farranest-CSRF", c.csrf)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	json.Unmarshal(raw, &out)
	return resp, out
}

func (c *client) setup() {
	c.t.Helper()
	resp, out := c.do("POST", "/api/v1/setup/admin", map[string]string{"username": "sam", "password": "a fairly long phrase", "language": "es"}, false)
	if resp.StatusCode != 201 {
		c.t.Fatalf("setup: %d %v", resp.StatusCode, out)
	}
	c.csrf = out["csrf"].(string)
}

func TestSetupGateAndSecurityHeaders(t *testing.T) {
	c := newServer(t)
	resp, out := c.do("GET", "/api/v1/bootstrap", nil, false)
	if out["setupRequired"] != true {
		t.Fatalf("bootstrap: %v", out)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "unsafe-inline") {
		t.Fatalf("CSP: %q", csp)
	}
	if resp, _ := c.do("GET", "/api/v1/services", nil, false); resp.StatusCode != 409 {
		t.Fatalf("before setup: %d", resp.StatusCode)
	}
	if resp, out := c.do("POST", "/api/v1/setup/admin", map[string]string{"username": "sam", "password": "corta"}, false); resp.StatusCode != 400 || out["error"] != "weak_password" {
		t.Fatalf("weak password: %d %v", resp.StatusCode, out)
	}
	c.setup()
	if resp, _ := c.do("POST", "/api/v1/setup/admin", map[string]string{"username": "other", "password": "a fairly long phrase"}, false); resp.StatusCode != 409 {
		t.Fatalf("second setup must be refused: %d", resp.StatusCode)
	}
	_, out = c.do("GET", "/api/v1/bootstrap", nil, false)
	if out["authenticated"] != true || out["csrf"] != c.csrf {
		t.Fatalf("bootstrap after setup: %v", out)
	}
	if resp, _ := c.do("GET", "/some/spa/route", nil, false); resp.StatusCode != 200 {
		t.Fatalf("SPA fallback: %d", resp.StatusCode)
	}
}

// The web disables what FARRANEST_READ_ONLY refuses, so bootstrap has to say it.
func TestBootstrapReportsReadOnly(t *testing.T) {
	c := newServer(t)
	if _, out := c.do("GET", "/api/v1/bootstrap", nil, false); out["readOnly"] != false {
		t.Fatalf("default: %v", out["readOnly"])
	}
	c.srv.Cfg.ReadOnly = true
	if _, out := c.do("GET", "/api/v1/bootstrap", nil, false); out["readOnly"] != true {
		t.Fatalf("FARRANEST_READ_ONLY: %v", out["readOnly"])
	}
}

func TestCSRFRequiredOnMutations(t *testing.T) {
	c := newServer(t)
	c.setup()
	svc := map[string]any{"name": "Jellyfin", "url": "https://jellyfin.home.arpa", "group": "Media", "createMonitor": true}
	if resp, out := c.do("POST", "/api/v1/services", svc, false); resp.StatusCode != 403 || out["error"] != "csrf" {
		t.Fatalf("missing CSRF: %d %v", resp.StatusCode, out)
	}
	if resp, out := c.do("POST", "/api/v1/services", svc, true); resp.StatusCode != 201 || out["monitorId"] == nil {
		t.Fatalf("with CSRF: %d %v", resp.StatusCode, out)
	}
}

func TestLoginRateLimit(t *testing.T) {
	c := newServer(t)
	c.setup()
	c.do("POST", "/api/v1/auth/logout", nil, true)
	for i := 0; i < 5; i++ {
		if resp, out := c.do("POST", "/api/v1/auth/login", map[string]string{"username": "sam", "password": "mal"}, false); resp.StatusCode != 401 || out["error"] != "invalid_credentials" {
			t.Fatalf("attempt %d: %d %v", i, resp.StatusCode, out)
		}
	}
	resp, out := c.do("POST", "/api/v1/auth/login", map[string]string{"username": "sam", "password": "a fairly long phrase"}, false)
	if resp.StatusCode != 429 || out["retryAfter"] == nil {
		t.Fatalf("locked account must answer 429 even with the right password: %d %v", resp.StatusCode, out)
	}
}

// A name longer than any account can have is refused before the limiter, so
// a spray of huge names doesn't keep megabytes of keys in memory (nor lock
// the IP out for a name that can't exist).
func TestLoginRefusesHugeUsername(t *testing.T) {
	c := newServer(t)
	c.setup()
	c.do("POST", "/api/v1/auth/logout", nil, true)
	huge := strings.Repeat("x", 65)
	for i := 0; i < 6; i++ {
		if resp, out := c.do("POST", "/api/v1/auth/login", map[string]string{"username": huge, "password": "nothing-at-all"}, false); resp.StatusCode != 401 || out["error"] != "invalid_credentials" {
			t.Fatalf("attempt %d: %d %v", i, resp.StatusCode, out)
		}
	}
}

func TestUndoServiceDelete(t *testing.T) {
	c := newServer(t)
	c.setup()
	_, svc := c.do("POST", "/api/v1/services", map[string]any{"name": "Grafana", "url": "https://grafana.home.arpa", "createMonitor": true}, true)
	id := int(svc["id"].(float64))
	if resp, _ := c.do("DELETE", "/api/v1/services/"+itoa(id), nil, true); resp.StatusCode != 204 {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	req, _ := http.NewRequest("GET", c.base+"/api/v1/audit", nil)
	resp, _ := c.hc.Do(req)
	var entries []audit.Entry
	json.NewDecoder(resp.Body).Decode(&entries)
	resp.Body.Close()
	if len(entries) == 0 || entries[0].Action != "service.delete" || !entries[0].Undoable {
		t.Fatalf("audit: %+v", entries)
	}
	if resp, out := c.do("POST", "/api/v1/audit/"+itoa(int(entries[0].ID))+"/undo", nil, true); resp.StatusCode != 204 {
		t.Fatalf("undo: %d %v", resp.StatusCode, out)
	}
	req, _ = http.NewRequest("GET", c.base+"/api/v1/services", nil)
	resp, _ = c.hc.Do(req)
	var list []map[string]any
	json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if len(list) != 1 || list[0]["name"] != "Grafana" || list[0]["monitorId"] == nil {
		t.Fatalf("service and its check must be back: %v", list)
	}
	if resp, _ := c.do("POST", "/api/v1/audit/"+itoa(int(entries[0].ID))+"/undo", nil, true); resp.StatusCode != 409 {
		t.Fatalf("second undo must be refused: %d", resp.StatusCode)
	}
}

func TestPushAndSecretsNeverReturned(t *testing.T) {
	c := newServer(t)
	c.setup()
	resp, m := c.do("POST", "/api/v1/monitors", map[string]any{"name": "Backup", "type": "push", "interval": 3600}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("create push: %d %v", resp.StatusCode, m)
	}
	pushURL := m["pushUrl"].(string)
	token := pushURL[strings.LastIndex(pushURL, "/")+1:]
	if resp, _ := c.do("GET", "/api/v1/push/"+token+"?msg=ok", nil, false); resp.StatusCode != 200 {
		t.Fatalf("push: %d", resp.StatusCode)
	}
	if resp, _ := c.do("GET", "/api/v1/push/nope", nil, false); resp.StatusCode != 404 {
		t.Fatalf("unknown push: %d", resp.StatusCode)
	}
	c.do("PUT", "/api/v1/settings/notifications", map[string]any{"ntfy": map[string]any{"enabled": true, "server": "https://ntfy.sh", "topic": "t", "token": "tk_secret"}}, true)
	resp, n := c.do("GET", "/api/v1/settings/notifications", nil, false)
	raw, _ := json.Marshal(n)
	if resp.StatusCode != 200 || strings.Contains(string(raw), "tk_secret") || n["ntfy"].(map[string]any)["hasToken"] != true {
		t.Fatalf("notifications: %s", raw)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestNotificationTestShoutrrr(t *testing.T) {
	c := newServer(t)
	c.setup()
	const secret = "SECRETTOKEN123abcdefghijklmnopqrstu"
	resp, m := c.do("PUT", "/api/v1/settings/notifications", map[string]any{"shoutrrr": []map[string]any{
		{"name": "Chat", "url": "telegram://123456:" + secret + "@telegram?chats=42", "enabled": true},
	}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("save: %d %v", resp.StatusCode, m)
	}
	raw, _ := json.Marshal(m)
	if strings.Contains(string(raw), secret) {
		t.Fatalf("response leaks the URL: %s", raw)
	}
	list := m["shoutrrr"].([]any)
	id := list[0].(map[string]any)["id"].(string)
	if id == "" || list[0].(map[string]any)["scheme"] != "telegram" {
		t.Fatalf("entry: %v", list[0])
	}
	if resp, m := c.do("POST", "/api/v1/settings/notifications/test", map[string]any{"channel": "shoutrrr:" + id}, true); resp.StatusCode != 200 {
		t.Fatalf("test configured: %d %v", resp.StatusCode, m)
	}
	resp, m = c.do("POST", "/api/v1/settings/notifications/test", map[string]any{"channel": "shoutrrr:nope"}, true)
	if resp.StatusCode != 400 || m["error"] != "not_configured" && m["code"] != "not_configured" {
		t.Fatalf("unknown id: %d %v", resp.StatusCode, m)
	}
	// A bad URL is a 400, and an update without url keeps the stored one.
	if resp, _ := c.do("PUT", "/api/v1/settings/notifications", map[string]any{"shoutrrr": []map[string]any{{"name": "x", "url": "nosuch://x", "enabled": true}}}, true); resp.StatusCode != 400 {
		t.Fatalf("bad url: %d", resp.StatusCode)
	}
	if resp, _ := c.do("PUT", "/api/v1/settings/notifications", map[string]any{"shoutrrr": []map[string]any{{"id": id, "name": "Renamed", "enabled": true}}}, true); resp.StatusCode != 200 {
		t.Fatalf("keep url: %d", resp.StatusCode)
	}
	if resp, _ := c.do("POST", "/api/v1/settings/notifications/test", map[string]any{"channel": "shoutrrr:" + id}, true); resp.StatusCode != 200 {
		t.Fatalf("url lost after rename: %d", resp.StatusCode)
	}
}

func TestNotificationRoutesAndTemplates(t *testing.T) {
	c := newServer(t)
	c.setup()
	ntfy := map[string]any{"enabled": true, "server": "https://ntfy.sh", "topic": "t", "minSeverity": "warning", "titleTemplate": "{{.Monitor}} {{.Status}}"}
	resp, m := c.do("PUT", "/api/v1/settings/notifications", map[string]any{"ntfy": ntfy, "webhook": map[string]any{"enabled": false, "url": "", "minSeverity": "critical"}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("save: %d %v", resp.StatusCode, m)
	}
	got := m["ntfy"].(map[string]any)
	if got["minSeverity"] != "warning" || got["titleTemplate"] != "{{.Monitor}} {{.Status}}" || m["webhook"].(map[string]any)["minSeverity"] != "critical" {
		t.Fatalf("saved: %v", m)
	}
	for _, bad := range []map[string]any{
		{"ntfy": map[string]any{"enabled": true, "server": "https://ntfy.sh", "topic": "t", "minSeverity": "loud"}},
		{"ntfy": map[string]any{"enabled": true, "server": "https://ntfy.sh", "topic": "t", "bodyTemplate": "{{range .Message}}x{{end}}"}},
		{"shoutrrr": []map[string]any{{"name": "Chat", "url": "telegram://123456:abc@telegram?chats=42", "enabled": true, "titleTemplate": "{{printf \"%d\" 1}}"}}},
	} {
		if resp, m := c.do("PUT", "/api/v1/settings/notifications", bad, true); resp.StatusCode != 400 {
			t.Errorf("PUT %v: %d %v", bad, resp.StatusCode, m)
		}
	}
	resp, m = c.do("POST", "/api/v1/settings/notifications/preview", map[string]any{"channel": "ntfy", "titleTemplate": "[{{.Severity}}] {{.Monitor}}", "bodyTemplate": ""}, true)
	if resp.StatusCode != 200 || m["title"] != "[critical] Paperless-ngx" || m["body"] != "Connection refused: the port is closed" {
		t.Fatalf("preview: %d %v", resp.StatusCode, m)
	}
	if resp, m := c.do("POST", "/api/v1/settings/notifications/preview", map[string]any{"titleTemplate": "{{.Nope}}"}, true); resp.StatusCode != 400 {
		t.Fatalf("broken preview: %d %v", resp.StatusCode, m)
	}
}
