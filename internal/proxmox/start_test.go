package proxmox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/settings"
)

// Farranest starts a guest that must always run and is stopped now, and only
// with a token a person gave VM.PowerMgmt to.
func TestStartGuest(t *testing.T) {
	const web = `"name":"web","status":"running"`
	const stopped = `"name":"web","status":"stopped"`
	for _, c := range []struct {
		name, perms, ref string
		edits            [][2]string
		off              bool // a person marked it as stopped now and then
		why              string
	}{
		{name: "stopped", ref: "qemu/100", edits: [][2]string{{web, stopped}}},
		{name: "running", ref: "qemu/100", why: "is not stopped"},
		{name: "a backup holds it", ref: "qemu/100", edits: [][2]string{{web, stopped + `,"lock":"backup"`}}, why: "holds web"},
		{name: "high availability", ref: "qemu/100", edits: [][2]string{{web, stopped + `,"hastate":"stopped"`}}, why: "high availability"},
		{name: "node down", ref: "qemu/100", edits: [][2]string{{web, stopped}, {`"node":"pve1","status":"online"`, `"node":"pve1","status":"offline"`}}, why: "does not answer"},
		{name: "marked", ref: "qemu/100", edits: [][2]string{{web, stopped}}, off: true, why: "now and then"},
		{name: "stopped when first seen", ref: "qemu/101", why: "now and then"},
		{name: "template", ref: "qemu/9000", why: "no such guest"},
		{name: "unknown", ref: "qemu/7", why: "no such guest"},
		{name: "read-only token", perms: "permissions_auditor.json", ref: "qemu/100", edits: [][2]string{{web, stopped}}, why: ErrCannotStart.Error()},
	} {
		t.Run(c.name, func(t *testing.T) {
			pve := newFakePVE(t)
			if pve.perms = c.perms; c.perms == "" {
				pve.perms = "permissions_start.json"
			}
			e := newEnv(t, pve, nil)
			ctx := context.Background()
			e.svc.Poll(ctx)
			if inv := e.svc.Inventory(); inv.State != "ok" || inv.CanStart != (c.perms == "") {
				t.Fatalf("%s %s, can start %v", inv.State, inv.Error, inv.CanStart)
			}
			if c.off {
				e.svc.DB.Exec(`UPDATE proxmox_objects SET power='intermittent', power_set=1 WHERE ref=?`, c.ref)
			}
			body := resourcesWith(t, c.edits...)
			pve.set(func(f *fakePVE) { f.body = body })
			_, err := e.svc.StartGuest(ctx, c.ref)
			var no *StartRefused
			switch {
			case c.why == "":
				if err != nil || !slices.Equal(pve.started, []string{"/api2/json/nodes/pve1/qemu/100/status/start"}) {
					t.Fatalf("%v %v", err, pve.started)
				}
			case err == nil || !strings.Contains(err.Error(), c.why) || len(pve.started) > 0:
				t.Fatalf("%v %v", err, pve.started)
			case !errors.As(err, &no) && !errors.Is(err, ErrCannotStart):
				t.Fatalf("not a refusal: %v", err)
			}
		})
	}
	pve := newFakePVE(t)
	e := newEnv(t, pve, func(c *settings.Proxmox) { c.Enabled = false })
	if _, err := e.svc.StartGuest(context.Background(), "qemu/100"); err == nil {
		t.Fatal("Proxmox is off")
	}
}
