package fleet

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/review"
)

func dialWS(t *testing.T, f *Fleet) *agentproto.WSTransport {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.ServeWS))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	return agentproto.NewWS(ctx, c)
}

// Anyone can open /agent/ws: before the hub admits the agent, a message can't
// make it hold megabytes.
func TestHandshakeIsSmallUntilAdmitted(t *testing.T) {
	f, _ := newFleet(t)
	big := agentproto.Inventory{Hostname: strings.Repeat("x", 100<<10)}
	if _, err := agentproto.Dial(dialWS(t, f), newKey(), f.PublicKey(), "", big); err == nil {
		t.Fatal("a 100 KiB hello was accepted")
	}

	// An admitted agent can send large messages again.
	e, err := f.Enroll(context.Background(), "sam", "")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := agentproto.Dial(dialWS(t, f), newKey(), f.PublicKey(), e.Token, agentproto.Inventory{Hostname: "pc", OS: "linux"})
	if err != nil {
		t.Fatal(err)
	}
	m, err := sess.RecvMsg()
	if err != nil {
		t.Fatal(err)
	}
	var st agentproto.Status
	jsonUnmarshal(m.Data, &st)
	if st.State != "accepted" {
		t.Fatalf("status %+v", st)
	}
	sess.SendMsg(agentproto.Msg("padding", strings.Repeat("y", 1<<20)))
	sess.SendMsg(agentproto.Msg("bye", nil))
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.mu.Lock()
		bye := !f.ms[st.Machine].byeAt.IsZero()
		f.mu.Unlock()
		if bye {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the hub dropped an admitted agent that sent 1 MiB")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Root may not use the local agent socket: farranest-scanner runs as root in
// its container, and the native agent never does.
func TestLocalSocketRefusesRefusedUID(t *testing.T) {
	f, _ := newFleet(t)
	path := filepath.Join(t.TempDir(), "agent.sock")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	f.refusedUID = os.Getuid()
	if err := f.ListenUnix(ctx, path); err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := agentproto.Dial(&agentproto.StreamTransport{RW: c}, newKey(), nil, "", agentproto.Inventory{Hostname: "atlas", OS: "linux"}); err == nil {
		t.Fatal("a refused uid got through the local socket")
	}
	if id := f.LocalID(); id != 0 {
		t.Fatalf("local machine %d created by a refused peer", id)
	}
}

// connectAgent enrolls a new agent over a pipe and waits until the hub has
// attached it. msgs gets what the hub sends to the agent after the status.
func connectAgent(t *testing.T, f *Fleet) (sess *agentproto.Session, id int64, agentEnd net.Conn, msgs chan agentproto.Message) {
	t.Helper()
	e, err := f.Enroll(context.Background(), "sam", "")
	if err != nil {
		t.Fatal(err)
	}
	a, b := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.serveTransport(ctx, &agentproto.StreamTransport{RW: b}, false)
		close(done)
	}()
	t.Cleanup(func() { cancel(); a.Close(); <-done })
	sess, err = agentproto.Dial(&agentproto.StreamTransport{RW: a}, newKey(), f.PublicKey(), e.Token, agentproto.Inventory{Hostname: "pc", OS: "linux"})
	if err != nil {
		t.Fatal(err)
	}
	m, err := sess.RecvMsg()
	if err != nil {
		t.Fatal(err)
	}
	var st agentproto.Status
	jsonUnmarshal(m.Data, &st)
	msgs = make(chan agentproto.Message, 16)
	go func() {
		for {
			m, err := sess.RecvMsg()
			if err != nil {
				close(msgs)
				return
			}
			msgs <- m
		}
	}()
	waitFor(t, "agent attached", func() bool { _, err := f.peer(st.Machine); return err == nil })
	return sess, st.Machine, a, msgs
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A browser that reads a log stream slowly must not stop the agent's other
// messages, and its callback never runs once Stream has returned.
func TestSlowLogReaderDoesNotBlockAgent(t *testing.T) {
	f, _ := newFleet(t)
	sess, id, _, msgs := connectAgent(t, f)
	p, _ := f.peer(id)
	release := make(chan struct{})
	var returned atomic.Bool
	var late atomic.Int32
	sctx, scancel := context.WithCancel(context.Background())
	streamDone := make(chan error, 1)
	go func() {
		streamDone <- p.Stream(sctx, "containers.logs", agentproto.ContainerArgs{Container: "web", Follow: true}, func(agentproto.LogLine) {
			if returned.Load() {
				late.Add(1)
			}
			<-release
		})
	}()
	cmd := <-msgs
	go func() {
		for i := 0; i < 1000; i++ {
			if sess.SendMsg(agentproto.Message{Type: "stream", ID: cmd.ID, Data: []byte(`{"line":"x"}`)}) != nil {
				return
			}
		}
		sess.SendMsg(agentproto.Msg("bye", nil))
	}()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	waitFor(t, "bye after 1000 unread log lines", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return !f.ms[id].byeAt.IsZero()
	})
	scancel()
	unblock()
	<-streamDone
	returned.Store(true)
	time.Sleep(20 * time.Millisecond)
	if n := late.Load(); n != 0 {
		t.Fatalf("callback ran %d times after Stream returned", n)
	}
}

// When the agent drops, a log stream and a pending command end right away
// instead of waiting for their caller to give up.
func TestAgentDisconnectEndsStreamAndCall(t *testing.T) {
	f, _ := newFleet(t)
	_, id, agentEnd, msgs := connectAgent(t, f)
	p, _ := f.peer(id)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	streamErr := make(chan error, 1)
	go func() {
		streamErr <- p.Stream(ctx, "containers.logs", agentproto.ContainerArgs{Container: "web", Follow: true}, func(agentproto.LogLine) {})
	}()
	callErr := make(chan error, 1)
	go func() {
		_, err := p.Call(ctx, "units.status", nil)
		callErr <- err
	}()
	<-msgs
	<-msgs
	agentEnd.Close()
	for name, ch := range map[string]chan error{"stream": streamErr, "call": callErr} {
		select {
		case err := <-ch:
			if !errors.Is(err, ErrNotConnected) {
				t.Fatalf("%s: %v", name, err)
			}
			if name == "call" && !NoAnswer(err) {
				t.Errorf("sent and lost, taken as never sent: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s still waiting after the agent disconnected", name)
		}
	}
}

// An agent that reports every 2 minutes (interval: 120 in agent.yml) is not
// down between two reports.
func TestAgentIntervalSetsSilence(t *testing.T) {
	f := &Fleet{}
	now := time.Now()
	m := &mstate{approval: "approved", power: "always", peer: &conn{}, lastSeen: now.Add(-100 * time.Second)}
	f.applyInventoryLocked(m, agentproto.Inventory{Interval: 120})
	if st := f.rawLocked(m, now); st != "up" {
		t.Fatalf("100 s after a report every 120 s: %s", st)
	}
	m.lastSeen = now.Add(-7 * time.Minute)
	if st := f.rawLocked(m, now); st != "down" {
		t.Fatalf("silent for 7 min: %s", st)
	}
}

// Many hellos without a token at once must not get past the cap together.
func TestPendingCapHoldsUnderParallelHellos(t *testing.T) {
	f, _ := newFleet(t)
	var wg sync.WaitGroup
	for i := 0; i < 3*maxPending; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, b := net.Pipe()
			done := make(chan struct{})
			go func() {
				f.serveTransport(context.Background(), &agentproto.StreamTransport{RW: b}, false)
				close(done)
			}()
			if sess, err := agentproto.Dial(&agentproto.StreamTransport{RW: a}, newKey(), f.PublicKey(), "", agentproto.Inventory{Hostname: "x", OS: "linux"}); err == nil {
				sess.RecvMsg()
			}
			a.Close()
			<-done
		}()
	}
	wg.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, m := range f.ms {
		if m.approval == "pending" {
			n++
		}
	}
	if n > maxPending {
		t.Fatalf("%d pending machines, cap %d", n, maxPending)
	}
}

// "Remove" on a machine records its fingerprint as ignored: the same key must
// not come back as pending or approved, except with a fresh sign-up token.
func TestForgottenMachineStaysOut(t *testing.T) {
	f, _ := newFleet(t)
	ctx := context.Background()
	key := newKey()
	hello := func(token string) agentproto.Status {
		sess := &agentproto.Session{PeerKey: key.Public().(ed25519.PublicKey),
			Hello: agentproto.ClientHello{Token: token, Inventory: agentproto.Inventory{Hostname: "nas", OS: "linux"}}}
		_, st := f.admit(ctx, sess, false)
		return st
	}
	if st := hello(""); st.State != "pending" {
		t.Fatalf("first hello: %q, want pending", st.State)
	}
	var id int64
	for k := range f.ms {
		id = k
	}
	if err := f.Forget(ctx, id); err != nil {
		t.Fatal(err)
	}
	review.Ignore(ctx, f.DB, "machine", agentproto.Fingerprint(key.Public().(ed25519.PublicKey)))

	if st := hello(""); st.State != "rejected" {
		t.Fatalf("after Forget: %q, want rejected", st.State)
	}
	if len(f.ms) != 0 {
		t.Fatalf("a removed machine was added again: %d machines", len(f.ms))
	}
	en, err := f.Enroll(ctx, "admin", "")
	if err != nil {
		t.Fatal(err)
	}
	if st := hello(en.Token); st.State != "accepted" {
		t.Fatalf("with a fresh token: %q, want accepted", st.State)
	}
}
