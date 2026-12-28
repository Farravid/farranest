package agent

import (
	"net/netip"
	"testing"
	"time"
)

const tcpTable = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:0035 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1001 1 0 100 0 0 10 0
   1: 0B12A8C0:A1B2 2A2A468E:01BB 01 00000000:00000000 00:00000000 00000000  1000        0 1002 1 0 20 4 30 10 -1
   2: 0B12A8C0:A1B3 9612A8C0:01BB 01 00000000:00000000 00:00000000 00000000  1000        0 1003 1 0 20 4 30 10 -1
   3: 0B12A8C0:A1B4 2A2A468E:01BB 06 00000000:00000000 00:00000000 00000000  1000        0 0 1 0 20 4 30 10 -1
`

func TestParseProcNet(t *testing.T) {
	got := parseProcNet(tcpTable, "tcp")
	// 0: listening; 2: LAN peer (192.168.1.5); 3: TIME_WAIT. Only 1 is a public connection.
	if len(got) != 1 {
		t.Fatalf("got %d sockets, want 1: %+v", len(got), got)
	}
	if got[0].remote.String() != "142.70.42.42:443" || got[0].inode != "1002" {
		t.Fatalf("got %+v", got[0])
	}
}

func TestDecodeAddrPortV6(t *testing.T) {
	// ::ffff:142.70.42.42 port 443, as the kernel writes it in tcp6
	ap, ok := decodeAddrPort("0000000000000000FFFF00002A2A468E:01BB")
	if !ok || ap.String() != "142.70.42.42:443" {
		t.Fatalf("got %v %v", ap, ok)
	}
}

func TestIsPublic(t *testing.T) {
	for addr, want := range map[string]bool{
		"8.8.8.8": true, "185.70.42.41": true, "2a01:4f8::1": true,
		"192.168.1.5": false, "172.28.0.4": false, "10.1.2.3": false, "100.64.12.10": false,
		"127.0.0.11": false, "169.254.1.1": false, "fd7a:115c:a1e0::1": false, "fe80::1": false,
	} {
		if got := isPublic(netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s: got %v want %v", addr, got, want)
		}
	}
}

func TestOwnerOf(t *testing.T) {
	id := "1b18bfb6222e0123456789abcdef0123456789abcdef0123456789abcdef0123"
	if c, u := ownerOf("0::/system.slice/docker-" + id + ".scope\n"); c != id || u != "" {
		t.Fatalf("docker scope: %q %q", c, u)
	}
	if c, _ := ownerOf("12:pids:/docker/" + id + "\n"); c != id {
		t.Fatalf("cgroup v1: %q", c)
	}
	if c, u := ownerOf("0::/system.slice/tailscaled.service\n"); c != "" || u != "tailscaled.service" {
		t.Fatalf("unit: %q %q", c, u)
	}
	if _, u := ownerOf("0::/system.slice/system-postgresql.slice/postgresql@15-main.service\n"); u != "postgresql@15-main.service" {
		t.Fatalf("template unit: %q", u)
	}
	if c, u := ownerOf("0::/user.slice/user-1000.slice/session-3.scope\n"); c != "" || u != "" {
		t.Fatalf("session: %q %q", c, u)
	}
}

func TestEgressIsBounded(t *testing.T) {
	var a egressAcc
	socks := make([]sock, egressMax+1)
	for i := range socks {
		socks[i] = sock{proto: "tcp", remote: netip.AddrPortFrom(netip.AddrFrom4([4]byte{142, 70, byte(i >> 8), byte(i)}), 443)}
	}
	o := owner{process: "torrent"}
	a.add(time.UnixMilli(1000), map[owner][]sock{o: socks})
	a.add(time.UnixMilli(2000), map[owner][]sock{o: socks})
	e := a.take()
	seen := 0
	for _, f := range e.Flows {
		seen += f.Seen
	}
	// What is already there keeps being counted.
	if len(e.Flows) != egressMax || seen != 2*egressMax {
		t.Fatalf("%d flows, %d sightings", len(e.Flows), seen)
	}
}

func TestEgressAccumulates(t *testing.T) {
	var a egressAcc
	s := sock{proto: "tcp", remote: netip.MustParseAddrPort("142.70.42.42:443"), inode: "1"}
	o := owner{container: "abc"}
	t0 := time.UnixMilli(1000)
	a.add(t0, map[owner][]sock{o: {s, s}}) // two processes holding the same socket count once
	a.add(t0.Add(15*time.Second), map[owner][]sock{o: {s}})
	e := a.take()
	if e == nil || e.Samples != 2 || len(e.Flows) != 1 {
		t.Fatalf("got %+v", e)
	}
	f := e.Flows[0]
	if f.Seen != 2 || f.First != 1000 || f.Last != 16000 || f.Container != "abc" || f.Remote != "142.70.42.42:443" {
		t.Fatalf("flow %+v", f)
	}
	if a.take() != nil {
		t.Fatal("take must reset")
	}
}
