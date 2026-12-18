package scanner

import (
	"context"
	"math/rand/v2"
	"net"
	"strings"
	"sync"
	"time"
)

// resolveNames asks every IP for its name by reverse mDNS (unicast to the
// device's port 5353), NetBIOS node status and reverse DNS, 64 at a time.
func resolveNames(ctx context.Context, ips []string, dnsServer string, timeout time.Duration) map[string]Names {
	r := net.DefaultResolver
	if dnsServer != "" {
		addr := dnsServer
		if _, _, err := net.SplitHostPort(addr); err != nil {
			addr = net.JoinHostPort(addr, "53")
		}
		r = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		}}
	}
	out := map[string]Names{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 64)
	for _, s := range ips {
		ip := net.ParseIP(s).To4()
		if ip == nil {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			var n Names
			n.MDNS = mdnsName(ip, timeout)
			n.NetBIOS = netbiosName(ip, timeout)
			cctx, cancel := context.WithTimeout(ctx, timeout)
			if names, err := r.LookupAddr(cctx, s); err == nil && len(names) > 0 {
				n.DNS = strings.TrimSuffix(names[0], ".")
			}
			cancel()
			if n != (Names{}) {
				mu.Lock()
				out[s] = n
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return out
}

func udpAsk(ip net.IP, port int, req []byte, timeout time.Duration, parse func([]byte) (string, error)) string {
	c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: ip, Port: port})
	if err != nil {
		return ""
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(timeout))
	if _, err := c.Write(req); err != nil {
		return ""
	}
	buf := make([]byte, 1500)
	for {
		n, err := c.Read(buf)
		if err != nil {
			return ""
		}
		if name, err := parse(buf[:n]); err == nil && name != "" {
			return name
		}
	}
}

func mdnsName(ip net.IP, timeout time.Duration) string {
	id := uint16(rand.Uint32())
	q, err := MDNSReverseQuery(id, ip)
	if err != nil {
		return ""
	}
	return udpAsk(ip, 5353, q, timeout, func(b []byte) (string, error) { return ParseMDNSReverse(b, ip) })
}

func netbiosName(ip net.IP, timeout time.Duration) string {
	id := uint16(rand.Uint32())
	return udpAsk(ip, 137, NetBIOSStatusRequest(id), timeout, func(b []byte) (string, error) { return ParseNetBIOSStatus(b, id) })
}
