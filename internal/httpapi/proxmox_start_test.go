package httpapi

import (
	"testing"

	"github.com/farravid/farranest/internal/proxmox"
	"github.com/farravid/farranest/internal/settings"
)

// A guest is only started for someone who may restart things, and with a
// connection that works.
func TestProxmoxStartRoute(t *testing.T) {
	c := newAgentsServer(t, func(s *Server) {
		s.Proxmox = &proxmox.Service{DB: s.Store.DB, Settings: s.Settings, Out: s.Out, Engine: s.Engine, Hub: s.Hub, Log: s.Log,
			NewSource: func(settings.Proxmox, string) (proxmox.Source, error) { return stubPVE{}, nil }}
	})
	const path = "/api/v1/proxmox/guests/qemu/101/start"
	if st, _ := c.bearer(c.newKey("reader", []string{"read"}, false), "POST", path, nil); st != 403 {
		t.Fatalf("a key that only reads: %d", st)
	}
	if resp, _ := c.do("POST", "/api/v1/proxmox/guests/node/1/start", nil, true); resp.StatusCode != 404 {
		t.Fatalf("not a guest: %d", resp.StatusCode)
	}
	if resp, out := c.do("POST", path, nil, true); resp.StatusCode != 409 {
		t.Fatalf("Proxmox off: %d %v", resp.StatusCode, out)
	}
}
