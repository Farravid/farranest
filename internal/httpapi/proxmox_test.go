package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/proxmox"
	"github.com/farravid/farranest/internal/settings"
)

type stubPVE struct{}

func (stubPVE) Resources(context.Context) ([]proxmox.Resource, error) {
	return []proxmox.Resource{
		{ID: "node/pve1", Type: "node", Node: "pve1", Status: "online", MaxCPU: 4},
		{ID: "qemu/100", Type: "qemu", Node: "pve1", VMID: 100, Name: "web", Status: "stopped"},
	}, nil
}
func (stubPVE) Permissions(context.Context, string) (map[string]map[string]proxmox.Flag, error) {
	return map[string]map[string]proxmox.Flag{"/nodes": {"Sys.Audit": true}, "/vms": {"VM.Audit": true}}, nil
}
func (stubPVE) Version(context.Context) (proxmox.Version, error) {
	return proxmox.Version{Version: "9.1.2"}, nil
}
func (stubPVE) GuestMACs(context.Context, string, string) ([]string, error) { return nil, nil }

func TestProxmoxSettingsAndPower(t *testing.T) {
	var px *proxmox.Service
	var seen string
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		px = &proxmox.Service{DB: s.Store.DB, Settings: s.Settings, Out: s.Out, Engine: s.Engine, Hub: s.Hub, Log: s.Log,
			NewSource: func(_ settings.Proxmox, secret string) (proxmox.Source, error) { seen = secret; return stubPVE{}, nil }}
		s.Proxmox = px
	})
	c.setup()
	resp0, err := http.Get(c.base + "/api/v1/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	json.NewDecoder(resp0.Body).Decode(&doc)
	resp0.Body.Close()
	checkSpec(t, doc, c.srv)
	put := func(body map[string]any) (int, map[string]any) {
		t.Helper()
		resp, out := c.do("PUT", "/api/v1/proxmox/settings", body, true)
		return resp.StatusCode, out
	}
	conf := map[string]any{"enabled": true, "url": "https://pve.home.arpa:8006", "tokenId": "farranest@pve!monitor", "secret": "uuid-1",
		"fingerprint": strings.Repeat("ab", 32), "ca": ""}
	code, out := put(conf)
	if code != 200 {
		t.Fatalf("save: %d %v", code, out)
	}
	pub := out["proxmox"].(map[string]any)
	if pub["hasSecret"] != true || pub["secret"] != nil || !strings.HasPrefix(pub["fingerprint"].(string), "AB:AB:") {
		t.Fatalf("public settings: %v", pub)
	}
	if c.srv.Settings.Get().Proxmox.Secret == "uuid-1" {
		t.Fatal("the secret is stored sealed")
	}

	// The saved secret is kept for the same server, refused for another one.
	delete(conf, "secret")
	if code, out := put(conf); code != 200 {
		t.Fatalf("keep secret: %d %v", code, out)
	}
	conf["url"] = "https://pve.example.com:8006"
	if code, out := put(conf); code != 400 || out["error"] != "secret_needed" {
		t.Fatalf("new host without secret: %d %v", code, out)
	}
	conf["url"] = "https://pve.home.arpa:8006"
	conf["tokenId"] = "other@pve!monitor"
	if code, out := put(conf); code != 400 || out["error"] != "secret_needed" {
		t.Fatalf("new token without secret: %d %v", code, out)
	}
	for field, bad := range map[string]string{"url": "http://pve.home.arpa:8006", "tokenId": "farranest@pve", "fingerprint": "12:34", "ca": "not a pem"} {
		body := map[string]any{"enabled": true, "url": "https://pve.home.arpa:8006", "tokenId": "farranest@pve!monitor", "secret": "x", "fingerprint": "", "ca": ""}
		body[field] = bad
		if code, out := put(body); code != 400 {
			t.Fatalf("%s=%q accepted: %v", field, bad, out)
		}
	}

	// Test uses the saved secret without saving anything.
	resp, res := c.do("POST", "/api/v1/proxmox/test", map[string]any{"url": "https://pve.home.arpa:8006", "tokenId": "farranest@pve!monitor"}, true)
	if resp.StatusCode != 200 || res["ok"] != true || res["guests"] != float64(1) || seen != "uuid-1" {
		t.Fatalf("test: %d %v (secret %q)", resp.StatusCode, res, seen)
	}

	px.Poll(context.Background())
	resp, inv := c.do("GET", "/api/v1/proxmox", nil, false)
	if resp.StatusCode != 200 || inv["state"] != "ok" {
		t.Fatalf("inventory: %d %v", resp.StatusCode, inv)
	}
	g := inv["guests"].([]any)[0].(map[string]any)
	if g["power"] != "intermittent" || g["monitorId"] == nil {
		t.Fatalf("a guest stopped at first sight: %v", g)
	}
	resp, out = c.do("PUT", "/api/v1/proxmox/guests/qemu/100/power", map[string]string{"power": "always"}, true)
	if resp.StatusCode != 200 || out["previous"] != "intermittent" {
		t.Fatalf("power: %d %v", resp.StatusCode, out)
	}
	if resp, _ := c.do("PUT", "/api/v1/proxmox/guests/qemu/999/power", map[string]string{"power": "always"}, true); resp.StatusCode != 404 {
		t.Fatalf("unknown guest: %d", resp.StatusCode)
	}
	if resp, _ := c.do("PUT", "/api/v1/proxmox/guests/qemu/100/power", map[string]string{"power": "sometimes"}, true); resp.StatusCode != 400 {
		t.Fatalf("bad power: %d", resp.StatusCode)
	}
}
