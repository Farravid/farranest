package uptime

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/netcheck"
)

const dockerGW, routerGW = "203.0.113.1", "192.0.2.1"

// bridged is a hub in a container on a bridge network: Docker always answers
// at its default route, the router only while it is on.
type bridged struct {
	mu        sync.Mutex
	routerOff bool
	host      func() (string, []net.IP, error) // what the machine's agent said
}

func (b *bridged) set(routerOff bool, host func() (string, []net.IP, error)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.routerOff, b.host = routerOff, host
}

func (b *bridged) check() *SelfCheck {
	return &SelfCheck{
		Host:    func(context.Context) (string, []net.IP, error) { b.mu.Lock(); defer b.mu.Unlock(); return b.host() },
		gateway: func() net.IP { return net.ParseIP(dockerGW) },
		ping: func(_ context.Context, ip string) netcheck.Outcome {
			b.mu.Lock()
			defer b.mu.Unlock()
			if ip == dockerGW || !b.routerOff {
				return netcheck.OK
			}
			return netcheck.Fail
		},
		// Only the machine itself answers in these tests.
		leaves: func(_ context.Context, _, _ string, own []net.IP) bool { return len(own) == 0 },
	}
}

func agentSays() (string, []net.IP, error) {
	return routerGW, []net.IP{net.ParseIP("192.0.2.10")}, nil
}

func (h *house) savedGateway() (gw string) {
	h.st.DB.QueryRow(`SELECT value FROM kv WHERE key=?`, gatewayKey).Scan(&gw)
	return gw
}

func TestRouterOffWithTheHubInABridge(t *testing.T) {
	inHouse(t, func(h *house) {
		b := &bridged{host: agentSays}
		h.self = b.check()
		h.refuse()
		h.restart()
		h.add(Config{Name: "git"})
		h.add(Config{Name: "wiki"})
		h.add(Config{Name: "own"})
		h.wait(time.Hour)
		b.set(true, agentSays)
		h.set(OutcomeFail, "git", "wiki")
		h.wait(3 * time.Hour) // "own", on the hub's machine, answers all along
		h.want("the router is off", "Farranest has lost its network")
		b.set(false, agentSays)
		h.set(OutcomeOK, "git", "wiki")
		h.wait(10 * time.Minute)
		h.want("the router is back", "Farranest has its network back")
	})
}

// The router is off when Farranest restarts, and the agent cannot tell the gateway.
func TestRestartWithTheRouterOffKeepsTheGateway(t *testing.T) {
	for name, host := range map[string]func() (string, []net.IP, error){
		"the agent has no route": func() (string, []net.IP, error) { return "", []net.IP{net.ParseIP("198.51.100.10")}, nil },
		"it cannot be read":      func() (string, []net.IP, error) { return "", nil, errors.New("busy") },
		"what it last said":      agentSays,
	} {
		t.Run(name, func(t *testing.T) {
			inHouse(t, func(h *house) {
				b := &bridged{host: agentSays}
				h.self = b.check()
				h.refuse()
				h.restart()
				h.add(Config{Name: "git"})
				h.add(Config{Name: "wiki"})
				h.wait(time.Hour)
				b.set(true, host)
				h.set(OutcomeFail, "git", "wiki")
				h.self = b.check()
				h.restart()
				h.wait(3 * time.Hour)
				h.want("restarted without a router", "Farranest has lost its network")
				if gw := h.savedGateway(); gw != routerGW {
					t.Fatalf("saved gateway %q", gw)
				}
			})
		})
	}
}

func TestSavedDockerGatewayIsReplaced(t *testing.T) {
	inHouse(t, func(h *house) {
		b := &bridged{host: func() (string, []net.IP, error) { return "", nil, nil }}
		h.self = b.check()
		h.refuse()
		h.restart()
		h.add(Config{Name: "git"})
		h.wait(10 * time.Minute)
		if gw := h.savedGateway(); gw != dockerGW {
			t.Fatalf("without an agent: saved gateway %q", gw)
		}
		b.set(false, agentSays)
		h.self = b.check()
		h.restart()
		h.wait(10 * time.Minute)
		if gw := h.savedGateway(); gw != routerGW {
			t.Fatalf("saved gateway %q", gw)
		}
		b.set(true, agentSays)
		h.set(OutcomeFail, "git")
		h.wait(30 * time.Minute)
		h.want("the router is off", "Farranest has lost its network")
	})
}

func TestTheHubsOwnMachineProvesNothing(t *testing.T) {
	ctx := context.Background()
	const other = "198.51.100.7"
	if sourceFor(routerGW) == nil {
		t.Skip("this machine has no network")
	}
	if !leavesMachine(ctx, other, routerGW, []net.IP{net.ParseIP("192.0.2.10")}) {
		t.Error("another machine does prove the network")
	}
	if leavesMachine(ctx, other, routerGW, []net.IP{net.ParseIP(other)}) {
		t.Error("an address of the hub's machine")
	}
	if leavesMachine(ctx, "host.docker.internal", routerGW, nil) {
		t.Error("Docker's name for the hub's machine")
	}
	// A neighbour in this machine's network, which the gateway is not in: what
	// another container is to a hub in a bridge.
	src := sourceFor(routerGW)
	nets, _ := net.InterfaceAddrs()
	for _, a := range nets {
		n, ok := a.(*net.IPNet)
		if !ok || !n.IP.Equal(src) || n.Contains(net.ParseIP(routerGW)) {
			continue
		}
		if ones, _ := n.Mask.Size(); ones > 30 {
			continue
		}
		next := append(net.IP(nil), src.To4()...)
		next[3] ^= 1
		if leavesMachine(ctx, next.String(), routerGW, nil) {
			t.Error("a container beside the hub")
		}
	}
}
