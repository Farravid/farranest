package scanner

import (
	"net"
	"sort"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/oui"
)

// Observations is what one sweep gathered, by IP.
type Observations struct {
	ARP       map[string]Hit // ip → MAC and reply time
	Neighbors map[string]string
	Ping      map[string]time.Duration
	Names     map[string]Names
}

type Hit struct {
	MAC string
	RTT time.Duration
}

type Names struct{ MDNS, NetBIOS, DNS string }

func NewObservations() *Observations {
	return &Observations{ARP: map[string]Hit{}, Neighbors: map[string]string{}, Ping: map[string]time.Duration{}, Names: map[string]Names{}}
}

func normMAC(s string) string {
	hw, err := net.ParseMAC(strings.TrimSpace(s))
	if err != nil || len(hw) != 6 {
		return ""
	}
	return strings.ToLower(hw.String())
}

// Merge turns observations into one ScanDevice per MAC. A MAC seen at several
// IPs keeps the lowest of those that answered ARP. Hosts that only answered ping (a routed
// subnet, no MAC visible) can't be identified and are counted in noMAC.
func Merge(o *Observations) (devs []agentproto.ScanDevice, noMAC int) {
	type acc struct {
		dev    agentproto.ScanDevice
		viaARP bool
		via    map[string]bool
	}
	byMAC := map[string]*acc{}
	add := func(ip, mac, via string) *acc {
		mac = normMAC(mac)
		if mac == "" || mac == "00:00:00:00:00:00" || mac == "ff:ff:ff:ff:ff:ff" {
			return nil
		}
		a := byMAC[mac]
		if a == nil {
			a = &acc{dev: agentproto.ScanDevice{MAC: mac, IP: ip}, via: map[string]bool{}}
			byMAC[mac] = a
		}
		// Maps come in random order: of several addresses take the lowest, so
		// the IP does not flip between sweeps (each flip is an IP change in
		// the device's history).
		switch {
		case via == "arp" && (!a.viaARP || ipLess(ip, a.dev.IP)):
			a.dev.IP, a.viaARP = ip, true
		case via != "arp" && !a.viaARP && ipLess(ip, a.dev.IP):
			a.dev.IP = ip
		}
		a.via[via] = true
		return a
	}
	for ip, h := range o.ARP {
		if a := add(ip, h.MAC, "arp"); a != nil && h.RTT > 0 {
			ms := float64(h.RTT.Microseconds()) / 1000
			a.dev.RTTMs = &ms
		}
	}
	for ip, mac := range o.Neighbors {
		add(ip, mac, "neighbor")
	}
	byIP := map[string]*acc{}
	for _, a := range byMAC {
		byIP[a.dev.IP] = a
	}
	for ip, rtt := range o.Ping {
		a := byIP[ip]
		if a == nil {
			noMAC++
			continue
		}
		a.via["ping"] = true
		ms := float64(rtt.Microseconds()) / 1000
		a.dev.RTTMs = &ms
	}
	for ip, n := range o.Names {
		a := byIP[ip]
		if a == nil {
			continue
		}
		a.dev.Names.MDNS, a.dev.Names.NetBIOS, a.dev.Names.DNS = n.MDNS, n.NetBIOS, n.DNS
		if n.MDNS != "" {
			a.via["mdns"] = true
		}
		if n.NetBIOS != "" {
			a.via["netbios"] = true
		}
	}
	for _, a := range byMAC {
		for v := range a.via {
			a.dev.Via = append(a.dev.Via, v)
		}
		sort.Strings(a.dev.Via)
		a.dev.Random = oui.Random(a.dev.MAC)
		a.dev.Vendor, _ = oui.Lookup(a.dev.MAC)
		devs = append(devs, a.dev)
	}
	sort.Slice(devs, func(i, j int) bool { return ipLess(devs[i].IP, devs[j].IP) })
	return devs, noMAC
}

func ipLess(a, b string) bool {
	x, y := net.ParseIP(a).To4(), net.ParseIP(b).To4()
	if x == nil || y == nil {
		return a < b
	}
	for i := range 4 {
		if x[i] != y[i] {
			return x[i] < y[i]
		}
	}
	return false
}
