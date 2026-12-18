package fleet

import (
	"context"
	"net"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
)

// farranest-scanner has its own socket: on the agent sockets it is refused and no
// machine record appears.
func TestAgentSocketRejectsScanner(t *testing.T) {
	f, _ := newFleet(t)
	before := len(f.Machines())
	a, b := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.serveTransport(ctx, &agentproto.StreamTransport{RW: b}, true); close(done) }()
	sess, err := agentproto.Dial(&agentproto.StreamTransport{RW: a}, newKey(), f.PublicKey(), "", agentproto.Inventory{Hostname: "scan", Role: "scanner"})
	if err != nil {
		t.Fatal(err)
	}
	m, err := sess.RecvMsg()
	if err != nil {
		t.Fatal(err)
	}
	var st agentproto.Status
	jsonUnmarshal(m.Data, &st)
	cancel()
	a.Close()
	<-done
	if st.State != "rejected" {
		t.Fatalf("state %q, want rejected", st.State)
	}
	if len(f.Machines()) != before {
		t.Fatal("a scanner must not become a machine")
	}
}
