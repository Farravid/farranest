package outbound

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"
)

// IsLocal reports whether host is on the person's own network: a private,
// loopback or link-local address, a single-label name (a container on the
// same Docker network), a home suffix, or a name that only resolves to such
// addresses. Talking to it isn't an outbound connection, so airgap mode
// doesn't cut it (a local AI server, for instance).
func IsLocal(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	if host == "" {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return localAddr(ip)
	}
	if LocalName(host) {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(addrs) == 0 {
		return false
	}
	for _, a := range addrs {
		if !localAddr(a) {
			return false
		}
	}
	return true
}

func localAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()
}

// LocalName reports whether a name can only be of the person's own network,
// without resolving it: a single label or a home suffix.
func LocalName(host string) bool {
	return !strings.Contains(host, ".") || slices.ContainsFunc([]string{".local", ".lan", ".home.arpa", ".internal", ".localhost"},
		func(s string) bool { return strings.HasSuffix(host, s) })
}
