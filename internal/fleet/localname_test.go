package fleet

import (
	"context"
	"crypto/ed25519"
	"net"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
)

// connectLocal is handshake with the inventory given, and it lets the hub
// finish attaching the agent before anything is cancelled.
func connectLocal(t *testing.T, f *Fleet, priv ed25519.PrivateKey, inv agentproto.Inventory) {
	t.Helper()
	a, b := net.Pipe()
	done := make(chan struct{})
	go func() {
		f.serveTransport(context.Background(), &agentproto.StreamTransport{RW: b}, true)
		close(done)
	}()
	sess, err := agentproto.Dial(&agentproto.StreamTransport{RW: a}, priv, f.PublicKey(), "", inv)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if _, err := sess.RecvMsg(); err != nil {
		t.Fatalf("status: %v", err)
	}
	a.Close()
	<-done
}

// In a container, the local machine is created with the container's hostname
// (its ID). The agent on the host reports the real one: that is the name,
// unless a person chose another.
func TestLocalMachineTakesTheAgentsHostname(t *testing.T) {
	t.Setenv("FARRANEST_HOSTNAME", "63edecb62933")
	f, _ := newFleet(t)
	ctx := context.Background()
	f.ensureLocal(ctx)
	id := f.LocalID()
	f.ensureThresholds(ctx, id, nil, nil, false, false)
	if m, _ := f.Machine(id); m.Name != "63edecb62933" {
		t.Fatalf("setup: %q", m.Name)
	}

	key := newKey()
	inv := agentproto.Inventory{Hostname: "atlas", OS: "linux", Chassis: "vm"}
	connectLocal(t, f, key, inv)
	if m, _ := f.Machine(id); m.Name != "atlas" || m.Hostname != "atlas" {
		t.Fatalf("name after the agent: %+v", m)
	}
	var stored string
	f.DB.QueryRow(`SELECT name FROM machines WHERE id=?`, id).Scan(&stored)
	if stored != "atlas" {
		t.Fatalf("stored name: %q", stored)
	}
	thresholds := 0
	for _, v := range f.Engine.Views() {
		if v.MachineID != id {
			continue
		}
		if strings.Contains(v.Name, "63edecb62933") || v.Type == "machine" && v.Name != "atlas" {
			t.Fatalf("monitor keeps the container's name: %+v", v)
		}
		if v.Type == "threshold" && strings.HasPrefix(v.Name, "atlas · ") {
			thresholds++
		}
	}
	if thresholds == 0 {
		t.Fatal("thresholds must carry the new name")
	}
	var audited int
	f.DB.QueryRow(`SELECT count(*) FROM audit WHERE action='machine.rename' AND actor_kind='system'`).Scan(&audited)
	if audited != 1 {
		t.Fatalf("rename audited %d times", audited)
	}

	name := "Servidor"
	if _, _, err := f.Patch(ctx, id, &name, nil); err != nil {
		t.Fatal(err)
	}
	connectLocal(t, f, key, inv)
	if m, _ := f.Machine(id); m.Name != "Servidor" {
		t.Fatalf("a name a person chose is kept: %q", m.Name)
	}
}
