package agent

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net"
	"sort"
	"strings"

	"github.com/farravid/farranest/internal/agentproto"
)

// skipIface: interfaces that say nothing about where the machine sits on the
// network (loopback, Docker and VM bridges, container veths). Tailscale and
// WireGuard interfaces are kept: they place the machine on the tailnet.
func skipIface(name string) bool {
	for _, p := range []string{"lo", "docker", "br-", "veth", "virbr", "vnet", "cni", "flannel", "podman", "vEthernet"} {
		if name == p || strings.HasPrefix(name, p) && p != "lo" {
			return true
		}
	}
	return name == "lo" || strings.HasPrefix(name, "Loopback")
}

// Addrs lists the machine's addresses for the homelab map (phase 7).
func Addrs() []agentproto.Addr {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []agentproto.Addr
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || skipIface(ifc.Name) {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.IsLinkLocalUnicast() || ipn.IP.IsLoopback() {
				continue
			}
			out = append(out, agentproto.Addr{Iface: ifc.Name, CIDR: ipn.String(), MAC: ifc.HardwareAddr.String()})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Iface != out[j].Iface {
			return out[i].Iface < out[j].Iface
		}
		return out[i].CIDR < out[j].CIDR
	})
	return out
}

// parseRoute finds the default gateway in /proc/net/route: the line whose
// destination and mask are 0, with the gateway in little-endian hex.
func parseRoute(r io.Reader) string {
	sc := bufio.NewScanner(r)
	sc.Scan() // header
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		b, err := hex.DecodeString(f[2])
		if err != nil || len(b) != 4 {
			continue
		}
		ip := make(net.IP, 4)
		binary.BigEndian.PutUint32(ip, binary.LittleEndian.Uint32(b))
		if ip.IsUnspecified() {
			continue
		}
		return ip.String()
	}
	return ""
}
