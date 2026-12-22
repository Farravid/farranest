package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/statuspage"
)

func TestStatusPageSettings(t *testing.T) {
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		sp, err := statuspage.New(&statuspage.Server{Addr: "127.0.0.1:0", DB: s.Store.DB, Views: s.Engine.Views, Settings: s.Settings.Get, Log: s.Log}, os.DirFS("../.."))
		if err != nil {
			t.Fatal(err)
		}
		s.StatusPage = sp
		t.Cleanup(sp.Close)
	})
	c.setup()
	anon, err := http.Get(c.base + "/api/v1/status-page")
	if err != nil {
		t.Fatal(err)
	}
	anon.Body.Close()
	if anon.StatusCode != 401 {
		t.Fatalf("without a session: %d", anon.StatusCode)
	}
	resp, m := c.do("POST", "/api/v1/monitors", map[string]any{"name": "immich_server", "type": "http", "target": "https://immich.home.arpa/"}, true)
	if resp.StatusCode/100 != 2 {
		t.Fatalf("monitor: %d %v", resp.StatusCode, m)
	}
	id := m["id"]
	put := func(body map[string]any) (int, map[string]any) {
		t.Helper()
		resp, out := c.do("PUT", "/api/v1/status-page", body, true)
		return resp.StatusCode, out
	}
	item := func(id any, name string) map[string]any {
		return map[string]any{"monitorId": id, "name": name, "group": " Files "}
	}

	_, out := c.do("GET", "/api/v1/status-page", nil, false)
	if out["enabled"] != false || out["listening"] != false || len(out["items"].([]any)) != 0 {
		t.Fatalf("new install: %v", out)
	}
	for want, body := range map[string]map[string]any{
		"nothing_chosen":  {"enabled": true},
		"name_required":   {"items": []any{item(id, "  ")}},
		"unknown_monitor": {"items": []any{item(id, "Photos"), item(id, "Photos again")}},
		"too_long":        {"title": strings.Repeat("x", 61)},
	} {
		if code, out := put(body); code != 400 || out["error"] != want {
			t.Errorf("%s: %d %v", want, code, out)
		}
	}
	if code, out := put(map[string]any{"items": []any{item(9999, "Photos")}}); code != 400 || out["error"] != "unknown_monitor" {
		t.Errorf("a monitor that is not there: %d %v", code, out)
	}

	code, out := put(map[string]any{"enabled": true, "title": " Home ", "items": []any{item(id, " Photos ")}})
	if code != 200 || out["title"] != "Home" {
		t.Fatalf("save: %d %v", code, out)
	}
	got := c.srv.Settings.Get().StatusPage
	if !got.Enabled || got.Items[0].Name != "Photos" || got.Items[0].Group != "Files" || time.Since(got.Items[0].Since) > time.Minute {
		t.Fatalf("saved: %+v", got)
	}
	var entry int64
	if err := c.srv.Store.DB.QueryRow(`SELECT id FROM audit WHERE action='settings.statuspage' ORDER BY id DESC`).Scan(&entry); err != nil {
		t.Fatal(err)
	}
	if resp, out := c.do("POST", fmt.Sprintf("/api/v1/audit/%d/undo", entry), nil, true); resp.StatusCode != 204 || c.srv.Settings.Get().StatusPage.Enabled {
		t.Fatalf("undo: %d %v", resp.StatusCode, out)
	}
}
