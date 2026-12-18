package agent

import (
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
)

type stubSys struct{}

func (stubSys) Inventory() agentproto.Inventory { return agentproto.Inventory{Hostname: "atlas"} }
func (stubSys) Sample() agentproto.Metrics      { return agentproto.Metrics{} }

func onceAgent(cfg *Config) *Agent {
	return &Agent{Cfg: cfg, State: &State{Seed: make([]byte, ed25519.SeedSize)}, Sys: stubSys{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func TestOnceRefusesNetworkEnrollmentWithoutHubKey(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "no", http.StatusNotFound)
	}))
	defer srv.Close()

	a := onceAgent(&Config{Hub: srv.URL, Token: "farranestenr_test", Socket: filepath.Join(t.TempDir(), "missing.sock")})
	if _, err := a.once(context.Background()); err == nil || !strings.Contains(err.Error(), "hubKey") {
		t.Fatalf("once without a hub key = %v, want a refusal that names hubKey", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("the agent contacted the hub %d times without a pinned key", hits.Load())
	}

	// An agent that already pinned a key still connects.
	_, hub, _ := ed25519.GenerateKey(nil)
	a.State.HubKey = agentproto.EncodeKey(hub.Public().(ed25519.PublicKey))
	a.once(context.Background())
	if hits.Load() != 1 {
		t.Fatalf("an agent with a pinned key did not try the hub (%d requests)", hits.Load())
	}
}

// On the hub's own host the socket's permissions vouch for the hub: no key
// is needed there.
func TestOnceLocalSocketNeedsNoHubKey(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "agent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, hub, _ := ed25519.GenerateKey(nil)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		sess, err := agentproto.Accept(&agentproto.StreamTransport{RW: c}, hub)
		if err != nil {
			return
		}
		sess.SendMsg(agentproto.Msg("status", agentproto.Status{State: "pending", Message: "local"}))
	}()

	a := onceAgent(&Config{Socket: sock})
	_, err = a.once(context.Background())
	var p pendingErr
	if !errors.As(err, &p) {
		t.Fatalf("once over the local socket = %v, want the hub's answer (pending)", err)
	}
}
