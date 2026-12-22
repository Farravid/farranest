package netcheck

import (
	"context"
	"errors"
	"net"
	"net/url"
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
// is still matched.
func forbiddenAddr(address string, endpoints []string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, e := range endpoints {
		eh, ep, ok := endpointAddr(e)
		if !ok || ep != port {
			continue
		}
		if eip := net.ParseIP(eh); eip != nil {
			if eip.Equal(ip) || eip.IsUnspecified() {
				return true
			}
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		ips, err := net.DefaultResolver.LookupIP(ctx, "ip", eh)
		cancel()
		if err != nil {
			continue
		}
		for _, x := range ips {
			if x.Equal(ip) {
				return true
			}
		}
	}
	return false
}

// ResolveEndpoints turns Docker API endpoints into tcp://ip:port, so another
// machine, which may not resolve their names, can refuse them too.
func ResolveEndpoints(ctx context.Context, endpoints []string) []string {
	var out []string
	for _, e := range endpoints {
		host, port, ok := endpointAddr(e)
		if !ok {
			continue
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		ips, _ := net.DefaultResolver.LookupIP(ctx, "ip", host)
		cancel()
		for _, ip := range ips {
			out = append(out, "tcp://"+net.JoinHostPort(ip.String(), port))
		}
	}
	return out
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
