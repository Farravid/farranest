package netcheck

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// errDockerAPI: a monitor tried to connect to one of Farranest's Docker socket
// proxies. The read proxy answers GET /containers/{id}/json, which carries
// every container's environment (passwords): a monitor that could reach it
// would hand those values to anyone who can read its history.
var errDockerAPI = errors.New("docker api")

// dialer refuses, at connect time, the addresses of the Docker API endpoints.
// Checking the resolved address here, and not the URL when the monitor is
// saved, also covers redirects and DNS names that change what they point to.
func (c *Checker) dialer() *net.Dialer {
	return &net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		if c.Forbidden != nil && forbiddenAddr(address, c.Forbidden()) {
			return errDockerAPI
		}
		return nil
	}}
}

// forbiddenAddr: address (ip:port, as dialed) is one of the endpoints
// (tcp://host:port or http://host:port; unix sockets can't be dialed by a
// monitor). A name is resolved now, so a proxy container that got a new IP
// is still matched. An address it can't read is refused.
func forbiddenAddr(address string, endpoints []string) bool {
	if strings.HasPrefix(address, ":") {
		address = "0.0.0.0" + address // no host: Go dials this machine
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return true
	}
	ip, port := plainIP(ap.Addr()), strconv.Itoa(int(ap.Port()))
	for _, e := range endpoints {
		eh, ep, ok := endpointAddr(e)
		if !ok || ep != port {
			continue
		}
		if ip.IsUnspecified() {
			return true // Linux connects it to loopback
		}
		var ips []netip.Addr
		if eip, err := netip.ParseAddr(eh); err == nil {
			ips = []netip.Addr{eip}
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			ips, _ = net.DefaultResolver.LookupNetIP(ctx, "ip", eh)
			cancel()
		}
		for _, eip := range ips {
			eip = plainIP(eip)
			// A proxy on this machine may listen on more addresses than the
			// one in the endpoint: its port is refused on all of them.
			if eip == ip || eip.IsUnspecified() || (thisMachine(eip) && thisMachine(ip)) {
				return true
			}
		}
	}
	return false
}

// plainIP is the address a connection reaches, without the ways to write the
// same one differently (IPv4 inside IPv6, a zone).
func plainIP(ip netip.Addr) netip.Addr { return ip.WithZone("").Unmap() }

func thisMachine(ip netip.Addr) bool {
	if ip.IsLoopback() || ip.IsUnspecified() {
		return true
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return true // can't tell: refuse
	}
	return slices.ContainsFunc(addrs, func(a net.Addr) bool {
		n, ok := a.(*net.IPNet)
		if !ok {
			return false
		}
		own, ok := netip.AddrFromSlice(n.IP)
		return ok && plainIP(own) == ip
	})
}

// ResolveEndpoints turns Docker API endpoints into tcp://ip:port, so another
// machine, which may not resolve their names, can refuse them too. One that
// doesn't resolve stays as written, for that machine to try, and is also in
// unresolved.
func ResolveEndpoints(ctx context.Context, endpoints []string) (out, unresolved []string) {
	for _, e := range endpoints {
		host, port, ok := endpointAddr(e)
		if !ok {
			continue
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		ips, _ := net.DefaultResolver.LookupIP(ctx, "ip", host)
		cancel()
		if len(ips) == 0 {
			out, unresolved = append(out, e), append(unresolved, e)
		}
		for _, ip := range ips {
			out = append(out, "tcp://"+net.JoinHostPort(ip.String(), port))
		}
	}
	return out, unresolved
}

// endpointAddr splits an endpoint; ok is false for a unix socket.
func endpointAddr(e string) (host, port string, ok bool) {
	if !strings.Contains(e, "://") {
		return "", "", false
	}
	u, err := url.Parse(e)
	if err != nil || u.Scheme == "unix" || u.Hostname() == "" {
		return "", "", false
	}
	if port = u.Port(); port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	if port == "" {
		port = "2375"
	}
	return u.Hostname(), port, true
}
