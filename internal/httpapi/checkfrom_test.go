package httpapi

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/fleet"
)

func TestMonitorCheckFrom(t *testing.T) {
	c, _, _ := newFleetServer(t)
	c.setup()
	f := c.srv.Fleet
	c.srv.Engine.CanCheckFrom = f.CanCheckFrom
	ctx := context.Background()
	nas, err := f.PutDemoMachine(ctx, fleet.DemoMachine{Name: "nas", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "nas-fp", LastSeen: time.Now()})
	if err != nil {
		t.Fatal(err)
	}

	resp, out := c.do("POST", "/api/v1/monitors", map[string]any{"name": "Loopback", "type": "tcp", "target": "127.0.0.1:5432", "checkFrom": nas + 100}, true)
	if resp.StatusCode != 400 || out["error"] != "check_machine_unknown" {
		t.Fatalf("a machine that does not exist: %d %v", resp.StatusCode, out)
	}
	resp, out = c.do("POST", "/api/v1/monitors", map[string]any{"name": "Loopback", "type": "tcp", "target": "127.0.0.1:5432", "checkFrom": nas}, true)
	if resp.StatusCode != 201 || out["checkFrom"] != float64(nas) {
		t.Fatalf("create: %d %v", resp.StatusCode, out)
	}
	path := fmt.Sprintf("/api/v1/monitors/%v", out["id"])

	// A change that leaves it out keeps it; 0 brings the check back to the hub.
	if resp, out = c.do("PATCH", path, map[string]any{"name": "Postgres"}, true); resp.StatusCode != 200 || out["checkFrom"] != float64(nas) {
		t.Fatalf("patch without checkFrom: %d %v", resp.StatusCode, out)
	}
	if resp, out = c.do("PATCH", path, map[string]any{"checkFrom": 0}, true); resp.StatusCode != 200 || out["checkFrom"] != nil {
		t.Fatalf("back to the hub: %d %v", resp.StatusCode, out)
	}
	c.do("PATCH", path, map[string]any{"checkFrom": nas}, true)

	if err := f.Forget(ctx, nas); err != nil {
		t.Fatal(err)
	}
	if _, out = c.do("GET", path, nil, false); out["paused"] != true || out["checkFrom"] != float64(nas) {
		t.Fatalf("after deleting the machine: %v", out)
	}
	if resp, out = c.do("POST", path+"/pause", map[string]any{"paused": false}, true); resp.StatusCode != 400 || out["error"] != "check_machine_unknown" {
		t.Fatalf("resume without its machine: %d %v", resp.StatusCode, out)
	}
}
