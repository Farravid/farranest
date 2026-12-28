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
	"time"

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

// Suspended, the agent says goodbye and stays quiet until the machine resumes:
// no measurement and no new connection, which the hub would take for a machine
// that is back and then goes silent.
func TestSuspendedAgentStaysQuiet(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "agent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, hub, _ := ed25519.GenerateKey(nil)
	said := make(chan string, 100)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			said <- "connection"
			go func() {
				defer c.Close()
				sess, err := agentproto.Accept(&agentproto.StreamTransport{RW: c}, hub)
				if err != nil {
					return
				}
				sess.SendMsg(agentproto.Msg("status", agentproto.Status{State: "accepted"}))
				for {
					m, err := sess.RecvMsg()
					if err != nil {
						return
					}
					said <- m.Type
				}
			}()
		}
	}()
	until := func(want string) {
		t.Helper()
		for deadline := time.After(4 * time.Second); ; {
			select {
			case got := <-said:
				if got == want {
					return
				}
			case <-deadline:
				t.Fatalf("no %s", want)
			}
		}
	}

	a := onceAgent(&Config{Socket: sock, Interval: 1, StateDir: t.TempDir()})
	a.Units = NewSystemd(a.Cfg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	until("metrics")
	a.Suspend()
	until("bye")
	select {
	case got := <-said:
		t.Fatalf("%s after the goodbye", got)
	case <-time.After(2500 * time.Millisecond):
	}
	a.Suspend() // said twice, as Resume below
	a.Resume()
	a.Resume()
	until("connection")
	until("metrics")

	// A suspend in the middle of connecting: the session opens and says goodbye.
	a.Suspend()
	until("bye")
	a.once(ctx)
	until("connection")
	select {
	case got := <-said:
		if got != "bye" {
			t.Fatalf("%s from a session opened while suspended", got)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("no goodbye from a session opened while suspended")
	}
}
