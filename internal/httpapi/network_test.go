package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/network"
	"github.com/farravid/farranest/internal/review"
)

func newNetworkServer(t *testing.T) (*client, *network.Service) {
	t.Helper()
	var svc *network.Service
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		s.Review = review.New(s.Store.DB, s.Hub)
		svc = &network.Service{DB: s.Store.DB, Hub: s.Hub, Notify: s.Notify, Review: s.Review, Audit: s.Audit, Settings: s.Settings,
			Log: slog.New(slog.NewTextHandler(io.Discard, nil)), PublicURL: func() string { return "" }}
		if err := svc.Start(ctx); err != nil {
			t.Fatal(err)
		}
		s.Network = svc
	})
	c.setup()
	d := agentproto.ScanDevice{MAC: "b8:27:eb:00:00:01", IP: "192.168.1.13", Vendor: "Raspberry Pi Foundation", Via: []string{"arp"}}
	if err := svc.Ingest(context.Background(), agentproto.ScanResult{Devices: []agentproto.ScanDevice{d}}); err != nil {
		t.Fatal(err)
	}
	return c, svc
}

func TestNetworkRoutesScopesAndApproval(t *testing.T) {
	c, svc := newNetworkServer(t)
	mac := "b8:27:eb:00:00:01"

	code, list := c.doList("GET", "/api/v1/devices?filter=all")
	if code != 200 || len(list) != 1 || list[0]["mac"] != mac || list[0]["known"] != true {
		t.Fatalf("devices: %d %v", code, list)
	}
	for _, k := range []string{"mac", "ip", "ips", "vendor", "random", "hostname", "names", "name", "notes", "group", "known", "muted", "online", "firstSeen", "lastSeen", "rttMs", "via", "new"} {
		if _, ok := list[0][k]; !ok {
			t.Errorf("device JSON lacks %q", k)
		}
	}
	if resp, _ := c.do("GET", "/api/v1/devices?filter=bogus", nil, false); resp.StatusCode != 400 {
		t.Fatalf("bad filter: %d", resp.StatusCode)
	}
	if resp, out := c.do("PATCH", "/api/v1/devices/"+mac, map[string]any{"name": "Pi Zigbee", "group": "Domótica"}, true); resp.StatusCode != 200 || out["name"] != "Pi Zigbee" {
		t.Fatalf("patch: %d %v", resp.StatusCode, out)
	}

	// A viewer reads but can't change.
	if resp, out := c.do("POST", "/api/v1/users", map[string]any{"username": "robin", "password": "una-clave-larga-1", "role": "viewer"}, true); resp.StatusCode != 201 {
		t.Fatalf("viewer: %d %v", resp.StatusCode, out)
	}
	v := &client{t: t, base: c.base}
	jar, _ := cookiejar.New(nil)
	v.hc = &http.Client{Jar: jar}
	_, out := v.do("POST", "/api/v1/auth/login", map[string]string{"username": "robin", "password": "una-clave-larga-1"}, false)
	v.csrf, _ = out["csrf"].(string)
	if resp, _ := v.do("GET", "/api/v1/network/scanner", nil, false); resp.StatusCode != 200 {
		t.Fatalf("viewer scanner status: %d", resp.StatusCode)
	}
	if resp, out := v.do("PATCH", "/api/v1/devices/"+mac, map[string]any{"known": false}, true); resp.StatusCode != 403 || out["required"] != "admin" {
		t.Fatalf("viewer patch: %d %v", resp.StatusCode, out)
	}

	// A key asking to forget the device waits for a person.
	tok := c.newKey("limpieza", []string{"read", "destructive"}, false)
	code, body := c.bearer(tok, "DELETE", "/api/v1/devices/"+mac, nil)
	if code != 202 || body["approval"] == nil {
		t.Fatalf("key delete: %d %v", code, body)
	}
	if _, ok := svc.Device(context.Background(), mac); !ok {
		t.Fatal("nothing may be deleted before approval")
	}
	summary := body["approval"].(map[string]any)["summary"].(string)
	if summary == "" || !contains(summary, "Pi Zigbee") {
		t.Fatalf("approval summary: %q", summary)
	}

	// Settings: validated, private ranges only.
	if resp, out := c.do("PUT", "/api/v1/settings/network", map[string]any{"subnets": []string{"8.8.8.0/24"}, "interval": 300}, true); resp.StatusCode != 400 {
		t.Fatalf("public subnet accepted: %d %v", resp.StatusCode, out)
	}
	if resp, out := c.do("PUT", "/api/v1/settings/network", map[string]any{"subnets": []string{"192.168.1.0/24"}, "interval": 120, "alertUnknown": true, "alertRandom": false}, true); resp.StatusCode != 200 || out["interval"] != float64(120) {
		t.Fatalf("settings: %d %v", resp.StatusCode, out)
	}
	// No scanner connected: «scan now» says so.
	if resp, out := c.do("POST", "/api/v1/network/scan", nil, true); resp.StatusCode != 503 {
		t.Fatalf("scan without scanner: %d %v", resp.StatusCode, out)
	}
	if resp, out := c.do("GET", "/api/v1/widgets/devices", nil, false); resp.StatusCode != 200 || out["total"] != float64(1) {
		t.Fatalf("widget: %d %v", resp.StatusCode, out)
	}

	// The spec documents the new routes.
	resp, _ := http.Get(c.base + "/api/v1/openapi.json")
	var doc map[string]any
	json.NewDecoder(resp.Body).Decode(&doc)
	resp.Body.Close()
	checkSpec(t, doc, c.srv)
	if _, ok := doc["paths"].(map[string]any)["/api/v1/devices/{mac}"]; !ok {
		t.Fatal("openapi lacks /devices/{mac}")
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// A read-only key sees the device queries but not mark_device_known.
func TestDeviceToolsFollowScopes(t *testing.T) {
	m := &mcp.Server{}
	names := func(scopes ...string) map[string]bool {
		out := map[string]bool{}
		for _, ti := range m.ToolsFor(caller.Caller{Kind: "apikey", Scopes: scopes}) {
			out[ti.Name] = true
		}
		return out
	}
	ro := names("read")
	if !ro["list_devices"] || !ro["get_device"] || ro["mark_device_known"] {
		t.Fatalf("read key tools: %v", ro)
	}
	if !names("read", "admin")["mark_device_known"] {
		t.Fatal("admin key must see mark_device_known")
	}
}
