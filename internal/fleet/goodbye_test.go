package fleet

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agent"
	"github.com/farravid/farranest/internal/agentproto"
)

type quietSys struct{}

func (quietSys) Inventory() agentproto.Inventory {
	return agentproto.Inventory{Hostname: "nas", OS: "linux"}
}
func (quietSys) Sample() agentproto.Metrics { return agentproto.Metrics{} }

// slowUnits never answers: whoever asks waits until it gives up, so the agent
// is always in the middle of a report.
type slowUnits struct{ agent.Units }

func (slowUnits) List(ctx context.Context) ([]agentproto.Unit, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// cutListener can drop every connection at once, as when a machine loses power.
type cutListener struct {
	net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func (l *cutListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.mu.Lock()
		l.conns = append(l.conns, c)
		l.mu.Unlock()
	}
	return c, err
}

func (l *cutListener) cut() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.conns {
		c.Close()
	}
}

// An always-on machine whose agent is stopped or suspended is off, without an
// incident; one that disappears is down.
func TestAgentGoodbyeReachesTheHub(t *testing.T) {
	for _, how := range []string{"stop", "suspend", "cut"} {
		t.Run(how, func(t *testing.T) {
			f, c := newFleet(t)
			ctx := context.Background()
			srv := httptest.NewUnstartedServer(http.HandlerFunc(f.ServeWS))
			ln := &cutListener{Listener: srv.Listener}
			srv.Listener = ln
			srv.Start()
			defer srv.Close()
			e, err := f.Enroll(ctx, "sam", "")
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			st, err := agent.LoadState(dir)
			if err != nil {
				t.Fatal(err)
			}
			a := &agent.Agent{
				Cfg:   &agent.Config{Hub: srv.URL, HubKey: e.HubKey, Token: e.Token, Power: "always", Interval: 30, StateDir: dir},
				State: st, Sys: quietSys{}, Units: slowUnits{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			}
			run, stop := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() { a.Run(run); close(done) }()
			defer func() { stop(); <-done }()

			var id int64
			waitFor(t, "the agent's first metrics", func() bool {
				f.mu.Lock()
				defer f.mu.Unlock()
				for i, m := range f.ms {
					if m.peer != nil && m.latest != nil {
						id = i
					}
				}
				return id != 0
			})
			p, err := f.peer(id)
			if err != nil {
				t.Fatal(err)
			}
			command := make(chan error, 1)
			go func() {
				_, err := p.Call(ctx, "units.status", nil)
				command <- err
			}()
			time.Sleep(100 * time.Millisecond) // the command reaches the agent

			switch how {
			case "stop":
				stop()
				<-done
			case "suspend":
				a.Suspend()
			case "cut":
				ln.cut()
			}
			said := func() bool {
				f.mu.Lock()
				defer f.mu.Unlock()
				return !f.ms[id].byeAt.IsZero()
			}
			if how != "cut" {
				waitFor(t, "the goodbye", said)
			} else if said() {
				t.Fatal("a goodbye from a machine that disappeared")
			}
			if err := <-command; !NoAnswer(err) {
				t.Errorf("a command cut short: %v, want one whose end is unknown", err)
			}

			f.mu.Lock()
			mon := f.ms[id].monitorID
			f.mu.Unlock()
			for range 10 {
				c.add(time.Minute)
				cfg, _, _ := f.Engine.Snapshot(mon)
				f.Engine.Apply(mon, f.probeMachine(cfg))
			}
			var incidents int
			f.DB.QueryRow(`SELECT count(*) FROM incidents WHERE monitor_id=?`, mon).Scan(&incidents)
			m, _ := f.Machine(id)
			if how == "cut" {
				if incidents != 1 || m.Status != "down" {
					t.Fatalf("%s with %d incidents, want down with one", m.Status, incidents)
				}
			} else if incidents != 0 || m.Status != "off" {
				t.Fatalf("%s with %d incidents, want off without any", m.Status, incidents)
			}
		})
	}
}
