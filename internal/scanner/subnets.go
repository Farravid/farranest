// Package scanner is farranest-scanner: ARP and ping sweeps of the LAN, names by
// mDNS, NetBIOS and reverse DNS, vendors from the bundled OUI database
// (ARCHITECTURE.md, «Network scanner»). It has no Docker, no database and no
// command to run anything: it only reports what it sees to the hub.
package scanner

import (
	"encoding/binary"
	"fmt"
	"net"
	"sort"
	"strings"

	"github.com/farravid/farranest/internal/agentproto"
)

// IfaceAddr is one IPv4 address of a host interface.
type IfaceAddr struct {
	Name string
	MAC  string
	IP   net.IP
	Net  *net.IPNet
}

var private = []*net.IPNet{mustCIDR("10.0.0.0/8"), mustCIDR("172.16.0.0/12"), mustCIDR("192.168.0.0/16")}

func mustCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

// skipIface: loopback, Docker bridges and veths, libvirt, VPN tunnels.
func skipIface(name string) bool {
	if name == "lo" || name == "docker0" {
		return true
	}
	for _, p := range []string{"br-", "veth", "virbr", "tailscale", "wg", "zt", "tun", "cni", "flannel", "podman"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func isPrivate(ip net.IP) bool {
	for _, n := range private {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// DefaultSubnets picks what to sweep when the hub says nothing: the private
// IPv4 networks of the host's real interfaces, /22 to /30. A larger network is
// clamped to the /24 around the host's own address (with a note), so a /16
// never turns into 65 000 probes.
func DefaultSubnets(addrs []IfaceAddr) (subnets []string, ifaces []agentproto.Interface, notes []string) {
	seen := map[string]bool{}
	for _, a := range addrs {
		ip4 := a.IP.To4()
		if ip4 == nil || a.Net == nil || skipIface(a.Name) || a.MAC == "" || !isPrivate(ip4) {
			continue
		}
		ones, bits := a.Net.Mask.Size()
		if bits != 32 || ones > 30 {
			continue
		}
		n := &net.IPNet{IP: ip4.Mask(a.Net.Mask), Mask: a.Net.Mask}
		if ones < 22 {
			clamped := &net.IPNet{IP: ip4.Mask(net.CIDRMask(24, 32)), Mask: net.CIDRMask(24, 32)}
			notes = append(notes, fmt.Sprintf("La red %s de %s es mayor que /22: se barre solo %s, la /24 de este equipo. Añade más subredes en Ajustes → Red si las necesitas.", n, a.Name, clamped))
			n = clamped
		}
		ifaces = append(ifaces, agentproto.Interface{Name: a.Name, CIDR: (&net.IPNet{IP: ip4, Mask: a.Net.Mask}).String(), MAC: a.MAC})
		if !seen[n.String()] {
			seen[n.String()] = true
			subnets = append(subnets, n.String())
		}
	}
	sort.Strings(subnets)
	return subnets, ifaces, notes
}

// HostAddrs lists the host addresses of an IPv4 network (no network or
// broadcast address), at most max of them.
func HostAddrs(cidr string, max int) ([]net.IP, error) {
	_, n, err := net.ParseCIDR(cidr)
	if err != nil {
		return nil, err
	}
	if n.IP.To4() == nil {
		return nil, fmt.Errorf("%s no es IPv4", cidr)
	}
	ones, _ := n.Mask.Size()
	if ones > 30 {
		return nil, fmt.Errorf("%s es demasiado pequeña para barrerla", cidr)
	}
	base := binary.BigEndian.Uint32(n.IP.To4())
	size := uint32(1) << (32 - ones)
	var out []net.IP
	for i := uint32(1); i < size-1 && len(out) < max; i++ {
		ip := make(net.IP, 4)
		binary.BigEndian.PutUint32(ip, base+i)
		out = append(out, ip)
	}
	if size-2 > uint32(max) {
		return out, fmt.Errorf("%s tiene %d direcciones: se barren solo las %d primeras", cidr, size-2, max)
	}
	return out, nil
}
