package scanner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// maxHosts caps one subnet's sweep (a /22).
const maxHosts = 1022

// HostAddrsNow lists the IPv4 addresses of this host's interfaces.
func HostAddrsNow() []IfaceAddr {
	ifs, _ := net.Interfaces()
	var out []IfaceAddr
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
				out = append(out, IfaceAddr{Name: i.Name, MAC: i.HardwareAddr.String(), IP: n.IP.To4(), Net: n})
			}
		}
	}
	return out
}

// Scan sweeps the configured subnets (or the defaults) once.
func Scan(ctx context.Context, cfg agentproto.ScanConfig) agentproto.ScanResult {
	res := agentproto.ScanResult{StartedAt: time.Now().UnixMilli(), Errors: []string{}, Devices: []agentproto.ScanDevice{}}
	addrs := HostAddrsNow()
	defSubnets, ifaces, notes := DefaultSubnets(addrs)
	res.Interfaces = ifaces
	subnets := cfg.Subnets
	if len(subnets) == 0 {
		subnets = defSubnets
		res.Errors = append(res.Errors, notes...)
	}
	res.Subnets = subnets
	timeout := time.Duration(cfg.PingTimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = time.Second
	}

	own := map[string]bool{}
	for _, a := range addrs {
		own[a.IP.String()] = true
	}
	obs := NewObservations()
	var inSubnets []*net.IPNet
	rawWarned := false
	for _, cidr := range subnets {
		_, sn, err := net.ParseCIDR(cidr)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("Subred no válida: %s", cidr))
			continue
		}
		inSubnets = append(inSubnets, sn)
		hosts, err := HostAddrs(cidr, maxHosts)
		if err != nil {
			res.Errors = append(res.Errors, err.Error())
			if len(hosts) == 0 {
				continue
			}
		}
		// On-link subnets get an ARP sweep from the interface that holds them.
		swept := false
		if iface, src := onLink(addrs, sn); iface != nil {
			hits, err := arpSweep(ctx, iface, src, hosts, 2*time.Second)
			switch {
			case err == nil:
				for ip, h := range hits {
					obs.ARP[ip] = h
				}
				swept = true
			case errors.Is(err, ErrNoRawSocket):
				if !rawWarned {
					res.Errors = append(res.Errors, err.Error())
					rawWarned = true
				}
			default:
				res.Errors = append(res.Errors, fmt.Sprintf("ARP en %s: %v", cidr, err))
			}
		}
		// Ping what ARP didn't cover: routed subnets, or everything when ARP
		// isn't allowed (the kernel then fills its neighbour table for on-link hosts).
		var targets []net.IP
		for _, h := range hosts {
			if own[h.String()] {
				continue // this host's own address answers ping but has no neighbour entry
			}
			if _, ok := obs.ARP[h.String()]; !ok && !swept {
				targets = append(targets, h)
			}
		}
		rtts, err := pingAll(ctx, targets, timeout)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("Ping en %s: %v", cidr, err))
		}
		for ip, d := range rtts {
			obs.Ping[ip] = d
		}
	}
	if nb, err := neighbors(); err == nil {
		for ip, mac := range nb {
			if contains(inSubnets, net.ParseIP(ip)) {
				obs.Neighbors[ip] = mac
			}
		}
	} else {
		res.Errors = append(res.Errors, "Tabla de vecinos: "+err.Error())
	}

	var ips []string
	seen := map[string]bool{}
	for ip := range obs.ARP {
		ips, seen[ip] = append(ips, ip), true
	}
	for ip := range obs.Neighbors {
		if !seen[ip] {
			ips, seen[ip] = append(ips, ip), true
		}
	}
	obs.Names = resolveNames(ctx, ips, cfg.DNSServer, timeout)

	devs, noMAC := Merge(obs)
	if devs != nil {
		res.Devices = devs
	}
	if noMAC > 0 {
		res.Errors = append(res.Errors, fmt.Sprintf("%d equipos responden a ping pero no se vio su MAC (subred enrutada, o sin barrido ARP): no se pueden identificar.", noMAC))
	}
	res.EndedAt = time.Now().UnixMilli()
	return res
}

func onLink(addrs []IfaceAddr, sn *net.IPNet) (*net.Interface, net.IP) {
	for _, a := range addrs {
		if a.Net != nil && a.Net.Contains(sn.IP) && !skipIface(a.Name) {
			if i, err := net.InterfaceByName(a.Name); err == nil && len(i.HardwareAddr) == 6 {
				return i, a.IP
			}
		}
	}
	return nil, nil
}

func contains(nets []*net.IPNet, ip net.IP) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}
