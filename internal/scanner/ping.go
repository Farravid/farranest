package scanner

import (
	"context"
	"net"
	"os"
	"sync"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
)

// pingAll sends one ICMP echo to each target and waits up to timeout for the
// replies. It tries a raw socket (CAP_NET_RAW) and falls back to the
// unprivileged ICMP datagram socket Linux allows by default.
func pingAll(ctx context.Context, targets []net.IP, timeout time.Duration) (map[string]time.Duration, error) {
	if len(targets) == 0 {
		return map[string]time.Duration{}, nil
	}
	network, addrOf := "ip4:icmp", func(ip net.IP) net.Addr { return &net.IPAddr{IP: ip} }
	c, err := icmp.ListenPacket(network, "0.0.0.0")
	if err != nil {
		network, addrOf = "udp4", func(ip net.IP) net.Addr { return &net.UDPAddr{IP: ip} }
		if c, err = icmp.ListenPacket(network, "0.0.0.0"); err != nil {
			return nil, err
		}
	}
	defer c.Close()
	id := os.Getpid() & 0xffff
	var mu sync.Mutex
	sent := map[int]time.Time{}
	seqIP := map[int]string{}
	out := map[string]time.Duration{}

	go func() {
		buf := make([]byte, 1500)
		for {
			n, peer, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			m, err := icmp.ParseMessage(1, buf[:n])
			if err != nil || m.Type != ipv4.ICMPTypeEchoReply {
				continue
			}
			e, ok := m.Body.(*icmp.Echo)
			if !ok {
				continue
			}
			mu.Lock()
			ip := seqIP[e.Seq]
			var from string
			switch a := peer.(type) {
			case *net.IPAddr:
				from = a.IP.String()
			case *net.UDPAddr:
				from = a.IP.String()
			}
			// Raw sockets see every echo reply; the datagram socket rewrites the id.
			if ip != "" && ip == from && (network == "udp4" || e.ID == id) {
				if _, dup := out[ip]; !dup {
					out[ip] = time.Since(sent[e.Seq])
				}
			}
			mu.Unlock()
		}
	}()
	sem := make(chan struct{}, 64)
	for i, t := range targets {
		if ctx.Err() != nil {
			break
		}
		sem <- struct{}{}
		seq := i & 0xffff
		msg := icmp.Message{Type: ipv4.ICMPTypeEcho, Body: &icmp.Echo{ID: id, Seq: seq, Data: []byte("farranest")}}
		b, _ := msg.Marshal(nil)
		mu.Lock()
		sent[seq], seqIP[seq] = time.Now(), t.String()
		mu.Unlock()
		c.WriteTo(b, addrOf(t))
		go func() { time.Sleep(2 * time.Millisecond); <-sem }()
	}
	select {
	case <-ctx.Done():
	case <-time.After(timeout):
	}
	mu.Lock()
	defer mu.Unlock()
	res := make(map[string]time.Duration, len(out))
	for k, v := range out {
		res[k] = v
	}
	return res, nil
}
