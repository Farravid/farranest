package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/uptime"
)

// containerPeer is an agent with one container that does what it is told.
type containerPeer struct {
	mu   sync.Mutex
	name string
	run  bool
}

func (p *containerPeer) Call(_ context.Context, name string, _ any) (json.RawMessage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch name {
	case "containers.start", "containers.restart":
		p.run = true
		return nil, nil
	case "containers.stop":
		p.run = false
		return nil, nil
	case "containers.stats":
		return json.Marshal(p.list())
	}
	return nil, errors.New("unknown_command")
}

func (p *containerPeer) Stream(context.Context, string, any, func(agentproto.LogLine)) error {
	return nil
}

func (p *containerPeer) list() []agentproto.Container {
	state := "exited"
	if p.run {
		state = "running"
	}
	return []agentproto.Container{{ID: "0123456789ab", Name: p.name, State: state}}
}

// Two machines can have a container with the same name: starting one leaves
// the maintenance of the other, stopped by hand, as it was.
func TestStoppedWindowIsOfOneMachine(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	add := func(machine string) string {
		id, err := f.PutDemoMachine(ctx, DemoMachine{Name: machine, OS: "linux", Power: "always", Approval: "approved", Fingerprint: machine, LastSeen: c.now()})
		if err != nil {
			t.Fatal(err)
		}
		p := &containerPeer{name: "redis", run: true}
		f.AttachPeer(ctx, id, p)
		f.SetContainers(ctx, id, p.list())
		if _, err := f.Engine.Create(ctx, uptime.Config{Name: "redis on " + machine, Type: "docker", Target: "redis", MachineID: id}); err != nil {
			t.Fatal(err)
		}
		return containerRef(id, "redis")
	}
	a, b := add("atlas"), add("mini")
	stopped := func() (n int) {
		ws, err := uptime.ListWindows(ctx, f.DB, c.now())
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range ws {
			if strings.HasSuffix(w.Name, "stopped by hand") {
				n++
			}
		}
		return n
	}
	for _, s := range []struct {
		ref, action string
		open        int
	}{{a, "stop", 1}, {b, "restart", 1}, {a, "start", 0}} {
		if _, err := f.ContainerAction(ctx, s.ref, s.action, "sam"); err != nil {
			t.Fatal(err)
		}
		if n := stopped(); n != s.open {
			t.Fatalf("after %s of %s: %d windows, want %d", s.action, s.ref, n, s.open)
		}
	}
}
