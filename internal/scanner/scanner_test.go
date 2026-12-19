package scanner

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/farravid/farranest/internal/agentproto"
)

func TestARPFrameRoundTrip(t *testing.T) {
	src, _ := net.ParseMAC("02:42:ac:11:00:02")
	req := ARPRequest(src, net.IPv4(192, 168, 1, 10), net.IPv4(192, 168, 1, 77))
	if len(req) != 42 || !bytes.Equal(req[0:6], broadcast) || binary.BigEndian.Uint16(req[20:22]) != 1 {
		t.Fatalf("bad request frame % x", req)
	}
	if !net.IP(req[38:42]).Equal(net.IPv4(192, 168, 1, 77)) {
		t.Fatal("target IP not set")
	}
	// Turn it into the reply the target would send.
	reply := bytes.Clone(req)
	binary.BigEndian.PutUint16(reply[20:22], 2)
	dev, _ := net.ParseMAC("b8:27:eb:12:34:56")
	copy(reply[22:28], dev)
	copy(reply[28:32], net.IPv4(192, 168, 1, 77).To4())
	ip, mac, err := ParseARPReply(reply)
	if err != nil || !ip.Equal(net.IPv4(192, 168, 1, 77)) || mac.String() != "b8:27:eb:12:34:56" {
		t.Fatalf("parse: %v %v %v", ip, mac, err)
	}
	if _, _, err := ParseARPReply(req); err == nil {
		t.Fatal("a request must not parse as a reply")
	}
	if _, _, err := ParseARPReply(reply[:30]); err == nil {
		t.Fatal("short frame accepted")
	}
}

func netbiosReply(id uint16, names [][3]any) []byte {
	b := binary.BigEndian.AppendUint16(nil, id)
	b = append(b, 0x84, 0x00, 0, 0, 0, 1, 0, 0, 0, 0)
	b = append(b, 0x20)
	b = append(b, bytes.Repeat([]byte("CK"), 1)...)
	b = append(b, bytes.Repeat([]byte("AA"), 15)...)
	b = append(b, 0, 0x00, 0x21, 0x00, 0x01, 0, 0, 0, 0)
	rd := []byte{byte(len(names))}
	for _, n := range names {
		name := []byte(n[0].(string))
		name = append(name, bytes.Repeat([]byte(" "), 15-len(name))...)
		rd = append(rd, name...)
		rd = append(rd, n[1].(byte))
		rd = binary.BigEndian.AppendUint16(rd, n[2].(uint16))
	}
	rd = append(rd, make([]byte, 6)...) // unit id (MAC)
	b = binary.BigEndian.AppendUint16(b, uint16(len(rd)))
	return append(b, rd...)
}

func TestNetBIOS(t *testing.T) {
	req := NetBIOSStatusRequest(0x1234)
	if len(req) != 50 || req[12] != 0x20 || req[13] != 'C' || req[14] != 'K' {
		t.Fatalf("request % x", req)
	}
	resp := netbiosReply(0x1234, [][3]any{
		{"WORKGROUP", byte(0x00), uint16(0x8400)},      // group: skipped
		{"NAS-LIVINGROOM", byte(0x20), uint16(0x0400)}, // server service: skipped
		{"NAS-LIVINGROOM", byte(0x00), uint16(0x0400)},
	})
	name, err := ParseNetBIOSStatus(resp, 0x1234)
	if err != nil || name != "NAS-LIVINGROOM" {
		t.Fatalf("got %q %v", name, err)
	}
	if _, err := ParseNetBIOSStatus(resp, 0x9999); err == nil {
		t.Fatal("wrong transaction id accepted")
	}
	if _, err := ParseNetBIOSStatus(resp[:20], 0x1234); err == nil {
		t.Fatal("truncated response accepted")
	}
}

func TestMDNSReverse(t *testing.T) {
	ip := net.IPv4(192, 168, 1, 40)
	q, err := MDNSReverseQuery(7, ip)
	if err != nil {
		t.Fatal(err)
	}
	var m dnsmessage.Message
	if err := m.Unpack(q); err != nil || m.Questions[0].Name.String() != "40.1.168.192.in-addr.arpa." || m.Questions[0].Class&0x8000 == 0 {
		t.Fatalf("query %+v %v", m.Questions, err)
	}
	name := dnsmessage.MustNewName("40.1.168.192.in-addr.arpa.")
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 7, Response: true, Authoritative: true})
	b.StartAnswers()
	b.PTRResource(dnsmessage.ResourceHeader{Name: name, Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET | 0x8000, TTL: 120},
		dnsmessage.PTRResource{PTR: dnsmessage.MustNewName("printer-office.local.")})
	resp, _ := b.Finish()
	host, err := ParseMDNSReverse(resp, ip)
	if err != nil || host != "printer-office" {
		t.Fatalf("got %q %v", host, err)
	}
	if _, err := ParseMDNSReverse(resp, net.IPv4(192, 168, 1, 41)); err == nil {
		t.Fatal("answer for another IP accepted")
	}
}

func ipnet(s string) (net.IP, *net.IPNet) {
	ip, n, _ := net.ParseCIDR(s)
	return ip, n
}

func TestDefaultSubnets(t *testing.T) {
	mk := func(name, mac, cidr string) IfaceAddr {
		ip, n := ipnet(cidr)
		return IfaceAddr{Name: name, MAC: mac, IP: ip, Net: n}
	}
	subs, ifaces, notes := DefaultSubnets([]IfaceAddr{
		mk("enp1s0", "aa:bb:cc:00:00:01", "192.168.1.10/24"),
		mk("wlp2s0", "aa:bb:cc:00:00:02", "10.20.0.5/16"), // too big → its /24
		mk("docker0", "02:42:00:00:00:01", "172.17.0.1/16"),
		mk("br-1234", "02:42:00:00:00:02", "172.18.0.1/16"),
		mk("veth0a", "02:42:00:00:00:03", "172.19.0.1/16"),
		mk("tailscale0", "", "100.64.1.2/32"),
		mk("enp3s0", "aa:bb:cc:00:00:03", "203.0.113.5/24"),  // public: skipped
		mk("enp4s0", "aa:bb:cc:00:00:04", "192.168.1.11/24"), // same subnet twice
	})
	if strings.Join(subs, " ") != "10.20.0.0/24 192.168.1.0/24" {
		t.Fatalf("subnets %v", subs)
	}
	if len(ifaces) != 3 || len(notes) != 1 || !strings.Contains(notes[0], "10.20.0.0/16") {
		t.Fatalf("ifaces %v notes %v", ifaces, notes)
	}
}

func TestHostAddrs(t *testing.T) {
	h, err := HostAddrs("192.168.1.0/30", 100)
	if err != nil || len(h) != 2 || h[0].String() != "192.168.1.1" || h[1].String() != "192.168.1.2" {
		t.Fatalf("%v %v", h, err)
	}
	h, _ = HostAddrs("10.0.0.0/24", 1022)
	if len(h) != 254 || h[253].String() != "10.0.0.254" {
		t.Fatalf("/24: %d", len(h))
	}
	if h, err := HostAddrs("10.0.0.0/20", 1022); err == nil || len(h) != 1022 {
		t.Fatal("cap not applied")
	}
	if _, err := HostAddrs("10.0.0.1/32", 10); err == nil {
		t.Fatal("/32 accepted")
	}
}

func TestMerge(t *testing.T) {
	o := NewObservations()
	o.ARP["192.168.1.20"] = Hit{MAC: "B8:27:EB:12:34:56", RTT: 3 * time.Millisecond}
	o.Neighbors["192.168.1.21"] = "b8:27:eb:12:34:56" // same MAC, older IP: ARP wins
	o.Neighbors["192.168.1.30"] = "da:a1:19:00:00:01" // random MAC phone
	o.Neighbors["192.168.1.31"] = "00:00:00:00:00:00" // incomplete entry
	o.Ping["192.168.1.30"] = 9 * time.Millisecond
	o.Ping["10.9.0.5"] = 20 * time.Millisecond // routed, no MAC
	o.Names["192.168.1.20"] = Names{MDNS: "pi-dns", DNS: "pi-dns.home.arpa"}
	o.Names["192.168.1.30"] = Names{NetBIOS: "PHONE"}
	devs, noMAC := Merge(o)
	if noMAC != 1 || len(devs) != 2 {
		t.Fatalf("devs %+v noMAC %d", devs, noMAC)
	}
	pi, phone := devs[0], devs[1]
	if pi.MAC != "b8:27:eb:12:34:56" || pi.IP != "192.168.1.20" || pi.Vendor != "Raspberry Pi Foundation" || pi.Random ||
		pi.Names.MDNS != "pi-dns" || strings.Join(pi.Via, ",") != "arp,mdns,neighbor" || pi.RTTMs == nil || *pi.RTTMs != 3 {
		t.Fatalf("pi %+v", pi)
	}
	if !phone.Random || phone.Vendor != "" || phone.Names.NetBIOS != "PHONE" || strings.Join(phone.Via, ",") != "neighbor,netbios,ping" || *phone.RTTMs != 9 {
		t.Fatalf("phone %+v", phone)
	}
}

// A MAC answering ARP on several addresses (a router with aliases, a host
// with two IPs) gets the same one every sweep, whatever the map order.
func TestMergeSeveralIPsIsDeterministic(t *testing.T) {
	for i := 0; i < 50; i++ {
		o := NewObservations()
		for _, ip := range []string{"192.0.2.40", "192.0.2.9", "192.0.2.200", "192.0.2.17"} {
			o.ARP[ip] = Hit{MAC: "b8:27:eb:12:34:56"}
		}
		o.Neighbors["192.0.2.3"] = "b8:27:eb:12:34:56" // lower, but ARP wins
		o.Neighbors["192.0.2.90"] = "da:a1:19:00:00:01"
		o.Neighbors["192.0.2.60"] = "da:a1:19:00:00:01"
		devs, _ := Merge(o)
		if len(devs) != 2 || devs[0].IP != "192.0.2.9" || devs[1].IP != "192.0.2.60" {
			t.Fatalf("lowest address, every time: %+v", devs)
		}
	}
}

func TestParseProcARP(t *testing.T) {
	in := `IP address       HW type     Flags       HW address            Mask     Device
192.168.1.1      0x1         0x2         aa:bb:cc:dd:ee:01     *        enp1s0
192.168.1.50     0x1         0x0         00:00:00:00:00:00     *        enp1s0
192.168.1.60     0x1         0x2         AA:BB:CC:DD:EE:02     *        enp1s0
`
	got := ParseProcARP(in)
	if len(got) != 2 || got["192.168.1.60"] != "aa:bb:cc:dd:ee:02" {
		t.Fatalf("%v", got)
	}
}

// The scanner speaks the agent channel: interfaces after the handshake, a sweep
// once accepted, «scan.now» on demand, and nothing else.
func TestScannerSession(t *testing.T) {
	_, hubPriv, _ := ed25519.GenerateKey(rand.Reader)
	a, b := net.Pipe()
	sweeps := make(chan agentproto.ScanConfig, 4)
	s := &Scanner{Version: "test", Hostname: "atlas", Scan: func(_ context.Context, c agentproto.ScanConfig) agentproto.ScanResult {
		sweeps <- c
		return agentproto.ScanResult{Subnets: c.Subnets, Devices: []agentproto.ScanDevice{{MAC: "b8:27:eb:00:00:01", IP: "192.168.1.2"}}}
	}}
	s.defaults()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		t := &agentproto.StreamTransport{RW: a}
		sess, err := agentproto.Dial(t, s.key, nil, "", agentproto.Inventory{Role: "scanner", Hostname: "atlas"})
		if err != nil {
			return
		}
		sess.SendMsg(agentproto.Msg("interfaces", []agentproto.Interface{}))
		s.serve(ctx, sess)
	}()
	hub, err := agentproto.Accept(&agentproto.StreamTransport{RW: b}, hubPriv)
	if err != nil {
		t.Fatal(err)
	}
	if hub.Hello.Inventory.Role != "scanner" {
		t.Fatalf("role %q", hub.Hello.Inventory.Role)
	}
	recv := func(typ string) agentproto.Message {
		t.Helper()
		for {
			m, err := hub.RecvMsg()
			if err != nil {
				t.Fatal(err)
			}
			if m.Type == typ {
				return m
			}
		}
	}
	recv("interfaces")
	hub.SendMsg(agentproto.Msg("status", agentproto.Status{State: "accepted"}))
	hub.SendMsg(agentproto.Msg("config", agentproto.ScanConfig{Subnets: []string{"192.168.1.0/24"}, Interval: 600}))
	m := recv("scan")
	var r agentproto.ScanResult
	json.Unmarshal(m.Data, &r)
	if len(r.Devices) != 1 || r.Subnets[0] != "192.168.1.0/24" {
		t.Fatalf("scan %+v", r)
	}
	hub.SendMsg(agentproto.Message{Type: "cmd", ID: "9", Name: "containers.restart"})
	if res := recv("result"); res.ID != "9" || res.Error != "unknown_command" {
		t.Fatalf("unknown command: %+v", res)
	}
	hub.SendMsg(agentproto.Message{Type: "cmd", ID: "10", Name: "scan.now"})
	if res := recv("result"); res.Error != "" {
		t.Fatalf("scan.now: %+v", res)
	}
	recv("scan")
	if len(sweeps) != 2 {
		t.Fatalf("want 2 sweeps (config + scan.now), got %d", len(sweeps))
	}
}

// The hub makes a new key each time it starts; farranest-scanner keeps running
// across a restart of Farranest and must pair again with the new one.
func TestScannerReconnectsAfterHubRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scanner.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	s := &Scanner{Socket: path, Version: "test", Hostname: "atlas", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Scan: func(context.Context, agentproto.ScanConfig) agentproto.ScanResult { return agentproto.ScanResult{} }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Run(ctx)
	for i := 0; i < 2; i++ { // two hub processes, two keys
		_, hubPriv, _ := ed25519.GenerateKey(rand.Reader)
		l.(*net.UnixListener).SetDeadline(time.Now().Add(10 * time.Second))
		c, err := l.Accept()
		if err != nil {
			t.Fatalf("hub %d: no connection: %v", i+1, err)
		}
		if _, err := agentproto.Accept(&agentproto.StreamTransport{RW: c}, hubPriv); err != nil {
			t.Fatalf("hub %d: handshake: %v", i+1, err)
		}
		c.Close()
	}
}

// Replies arrive while requests are still going out: the receiver reads the
// send times the sender is writing (run with -race).
func TestSweepARPWhileSending(t *testing.T) {
	var targets []net.IP
	for i := 1; i < 255; i++ {
		targets = append(targets, net.IPv4(192, 168, 1, byte(i)).To4())
	}
	replies := make(chan []byte, len(targets))
	mac := net.HardwareAddr{0xb8, 0x27, 0xeb, 0, 0, 1}
	send := func(ip net.IP) {
		f := ARPRequest(mac, ip, net.IPv4(192, 168, 1, 250))
		f[21] = 2 // reply, from ip
		replies <- f
	}
	recv := func(b []byte) (int, error) {
		select {
		case f := <-replies:
			return copy(b, f), nil
		case <-time.After(10 * time.Millisecond):
			return 0, errors.New("timeout")
		}
	}
	hits := sweepARP(context.Background(), recv, send, targets, 50*time.Millisecond)
	if len(hits) != len(targets) {
		t.Fatalf("%d hits, want %d", len(hits), len(targets))
	}
}
