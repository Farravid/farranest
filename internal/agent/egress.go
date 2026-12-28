package agent

import (
	"encoding/binary"
	"encoding/hex"
	"log/slog"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// Egress (homelab map): which containers and services hold connections to
// public addresses. The sampler (egress_linux.go) reads the socket tables of
// every network namespace and the open descriptors of every process, so each
// connection is pinned to its owner even when several containers share one
// namespace (clients behind gluetun, network_mode: host). This file holds the
// parts that do not touch /proc.

// sock is one socket from /proc/<pid>/net/{tcp,tcp6,udp,udp6}.
type sock struct {
	proto  string
	remote netip.AddrPort
	inode  string
}

// notPublic are ranges never reported: the LAN, Docker networks, Tailscale
// (CGNAT), loopback, link-local, multicast and unique-local IPv6.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
}

func isPublic(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() {
		return false
	}
	for _, p := range notPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// parseProcNet reads one /proc/net/{tcp,tcp6,udp,udp6} table and keeps the
// sockets connected to a public address: established TCP, and UDP sockets
// with a fixed peer (connect(2) done, as QUIC and most clients do).
func parseProcNet(data, proto string) []sock {
	var out []sock
	for i, line := range strings.Split(data, "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) < 10 {
			continue
		}
		state := f[3]
		if proto == "tcp" && state != "01" {
			continue
		}
		if proto == "udp" && state != "01" { // 01 = connected for UDP too
			continue
		}
		ap, ok := decodeAddrPort(f[2])
		if !ok || ap.Port() == 0 || !isPublic(ap.Addr()) {
			continue
		}
		if f[9] == "0" {
			continue
		}
		out = append(out, sock{proto: proto, remote: ap, inode: f[9]})
	}
	return out
}

// decodeAddrPort reads "0100007F:0035" (IPv4) or the 32-hex-digit IPv6 form;
// each 32-bit word is in host (little-endian) order.
func decodeAddrPort(s string) (netip.AddrPort, bool) {
	ip, port, ok := strings.Cut(s, ":")
	if !ok {
		return netip.AddrPort{}, false
	}
	p, err := strconv.ParseUint(port, 16, 16)
	if err != nil {
		return netip.AddrPort{}, false
	}
	raw, err := hex.DecodeString(ip)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return netip.AddrPort{}, false
	}
	b := make([]byte, len(raw))
	for i := 0; i < len(raw); i += 4 {
		binary.BigEndian.PutUint32(b[i:], binary.LittleEndian.Uint32(raw[i:]))
	}
	a, _ := netip.AddrFromSlice(b)
	return netip.AddrPortFrom(a.Unmap(), uint16(p)), true
}

var (
	reDockerScope = regexp.MustCompile(`(?:docker|libpod(?:-payload)?)-([0-9a-f]{64})\.scope`)
	reDockerPath  = regexp.MustCompile(`/docker/([0-9a-f]{64})`)
	reUnit        = regexp.MustCompile(`/system\.slice/(?:[^/]+\.slice/)*([^/]+\.service)`)
)

// ownerOf names who a process belongs to from /proc/<pid>/cgroup: a Docker
// container, a systemd service, or neither.
func ownerOf(cgroup string) (container, unit string) {
	if m := reDockerScope.FindStringSubmatch(cgroup); m != nil {
		return m[1], ""
	}
	if m := reDockerPath.FindStringSubmatch(cgroup); m != nil {
		return m[1], ""
	}
	if m := reUnit.FindStringSubmatch(cgroup); m != nil {
		return "", m[1]
	}
	return "", ""
}

// egressAcc gathers samples between two reports.
type egressAcc struct {
	mu      sync.Mutex
	from    int64
	to      int64
	samples int
	flows   map[string]*agentproto.EgressFlow
	full    bool // egressMax was reached and logged
}

// egressMax bounds what piles up while there is no hub to report to: far
// more than a machine talks to, and well within one message.
const egressMax = 10_000

type owner struct{ container, unit, process string }

func (a *egressAcc) add(at time.Time, seen map[owner][]sock) {
	ms := at.UnixMilli()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.flows == nil {
		a.flows = map[string]*agentproto.EgressFlow{}
	}
	if a.samples == 0 {
		a.from = ms
	}
	a.to = ms
	a.samples++
	done := map[string]bool{}
	for o, socks := range seen {
		for _, s := range socks {
			k := o.container + "|" + o.unit + "|" + o.process + "|" + s.proto + "|" + s.remote.String()
			if done[k] {
				continue // the same socket counted once per sample even if two processes share it
			}
			done[k] = true
			f := a.flows[k]
			if f == nil {
				if len(a.flows) >= egressMax {
					if !a.full {
						a.full = true
						slog.Warn("too many outbound connections since the last report; new ones are not recorded", "max", egressMax)
					}
					continue
				}
				f = &agentproto.EgressFlow{Container: o.container, Unit: o.unit, Process: o.process, Proto: s.proto, Remote: s.remote.String(), First: ms}
				a.flows[k] = f
			}
			f.Seen++
			f.Last = ms
		}
	}
}

// take returns what was gathered since the last call and starts over; nil if
// no sample ran.
func (a *egressAcc) take() *agentproto.Egress {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.samples == 0 {
		return nil
	}
	e := &agentproto.Egress{From: a.from, To: a.to, Samples: a.samples, Flows: make([]agentproto.EgressFlow, 0, len(a.flows))}
	for _, f := range a.flows {
		e.Flows = append(e.Flows, *f)
	}
	a.flows, a.samples = nil, 0
	return e
}
