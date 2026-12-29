package uptime

import (
	"context"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/netcheck"
	"github.com/farravid/farranest/internal/outbound"
)

// Checker probes targets for real (the demo replaces it with a simulator).
type Checker struct {
	*netcheck.Checker
	Docker   *dockerapi.Client
	Restarts RestartTracker
	// RDAP reads domain expiry dates; nil turns domain checks inconclusive.
	RDAP *RDAP
}

func NewChecker(docker *dockerapi.Client) *Checker {
	return &Checker{Checker: netcheck.New(), Docker: docker}
}

func (c *Checker) Probe(ctx context.Context, cfg Config) Observation {
	var o Observation
	switch cfg.Type {
	case "http", "tcp", "ping", "dns", "tls":
		o = observed(c.Run(ctx, cfg.Spec()))
	default:
		ctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.Timeout)*time.Second)
		defer cancel()
		switch cfg.Type {
		case "docker":
			o = c.DockerHealth(ctx, cfg)
		case "domain":
			o = c.Domain(ctx, cfg)
		default:
			o = Observation{Outcome: OutcomeInconclusive, Message: "Unknown check type"}
		}
	}
	o.At = time.Now()
	return o
}

// Spec is the part of the configuration a check needs, secrets still sealed.
func (c Config) Spec() netcheck.Spec {
	return netcheck.Spec{
		Type: c.Type, Target: c.Target, Timeout: c.Timeout, ExpectedStatus: c.ExpectedStatus, DegradedCodes: c.DegradedCodes,
		Keyword: c.Keyword, KeywordMode: c.KeywordMode, JSONPath: c.JSONPath, JSONExpected: c.JSONExpected,
		DNSRecordType: c.DNSRecordType, DNSServer: c.DNSServer, DNSExpected: c.DNSExpected,
		TLSWarnDays: c.TLSWarnDays, IgnoreTLS: c.IgnoreTLS, AllowLoginPage: c.AllowLoginPage,
		NoRedirects: c.NoRedirects,
		Method:      c.Method, Headers: c.Headers, Body: c.Body, Auth: c.Auth, AuthUser: c.AuthUser, AuthSecret: c.AuthSecret,
	}
}

func observed(r netcheck.Result) Observation {
	return Observation{Outcome: Outcome(r.Outcome), LatencyMs: r.LatencyMs, Message: r.Message, NetError: r.NetError, CertExpiresAt: r.CertExpiresAt, CertIssuedAt: r.CertIssuedAt, Kind: r.Kind}
}

func ms(d time.Duration) *float64 {
	v := float64(d.Microseconds()) / 1000
	return &v
}

func (c *Checker) DockerHealth(ctx context.Context, cfg Config) Observation {
	if c.Docker == nil {
		return Observation{Outcome: OutcomeInconclusive, Message: "Docker is not connected"}
	}
	start := time.Now()
	in, err := c.Docker.Inspect(ctx, cfg.Target)
	if err != nil {
		if strings.Contains(err.Error(), ": 404") {
			return ContainerGone(time.Now(), "in Docker")
		}
		return Observation{Outcome: OutcomeInconclusive, Message: "Can't query Docker: " + netcheck.ShortErr(err)}
	}
	o := ContainerObservation(in, &c.Restarts, cfg.ID, time.Now())
	o.LatencyMs = ms(time.Since(start))
	return o
}

// SelfCheck tells Farranest's own network failure apart from a service failure.
type SelfCheck struct {
	Target func() string // optional host:port to dial; empty uses the gateway
	// Host is the default gateway and the addresses of the machine Farranest runs
	// on, as its agent last said: both empty without an agent. In a container on
	// a bridge network, Farranest's own default route is Docker, which answers
	// with the router off.
	Host func(ctx context.Context) (gateway string, addrs []net.IP, err error)
	mu   sync.Mutex
	last time.Time
	ok   bool
	// seen is the gateway that has answered a ping: one that never did (many
	// routers drop them) says nothing of the network when it does not answer.
	seen string
	// silent: since when that gateway does not answer, zero while it does.
	silent time.Time
	// keep saves seen: Farranest may start before the router does.
	keep func(gw string)
	// gateway, ping and leaves are replaced by tests.
	gateway func() net.IP
	ping    func(ctx context.Context, ip string) netcheck.Outcome
	leaves  func(ctx context.Context, host, gw string, own []net.IP) bool
}

func (s *SelfCheck) OK(ctx context.Context) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.last) < 20*time.Second {
		return s.ok
	}
	s.ok = s.probe(ctx)
	s.last = time.Now()
	return s.ok
}

func (s *SelfCheck) probe(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if s.Target != nil {
		if t := s.Target(); t != "" {
			var d net.Dialer
			c, err := d.DialContext(ctx, "tcp", t)
			if err != nil {
				return false
			}
			c.Close()
			return true
		}
	}
	gw, o := s.pingGateway(ctx)
	// Without a gateway to compare against, never hide a real failure.
	return gw == "" || gw != s.seen || o != netcheck.Fail
}

// Learn pings the gateway, so that an outage later on can be told apart from a
// router that ignores pings. It is called every few minutes: the gateway can
// change, or stop answering.
func (s *SelfCheck) Learn(ctx context.Context) {
	if s.Target != nil && s.Target() != "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	s.pingGateway(ctx)
}

// gatewaySilence is how long a gateway goes without answering before it can be
// forgotten. A router that restarts or is off for a while is silent too, and
// other machines at home still answer: forgetting it then would tell of every
// service beyond it one by one.
const gatewaySilence = time.Hour

// Reached forgets a gateway that no longer answers pings although the network
// works: a check of host that began at started went well. Otherwise every
// outage from then on would be taken for one of Farranest's network.
func (s *SelfCheck) Reached(ctx context.Context, host string, started time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.silent.IsZero() || started.Before(s.silent.Add(gatewaySilence)) {
		return
	}
	leaves := s.leaves
	if leaves == nil {
		leaves = leavesMachine
	}
	lookup, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var own []net.IP
	if s.Host != nil {
		var err error
		if _, own, err = s.Host(lookup); err != nil {
			return
		}
	}
	if !leaves(lookup, host, s.seen, own) {
		return
	}
	limited, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	// The network may have come back since, and the gateway with it.
	if gw, o := s.pingGateway(limited); gw == s.seen && o == netcheck.Fail && ctx.Err() == nil {
		s.last = time.Time{}
		s.learned("")
	}
}

func (s *SelfCheck) learned(gw string) {
	s.silent = time.Time{}
	if gw == s.seen {
		return
	}
	s.seen = gw
	if s.keep != nil {
		s.keep(gw)
	}
}

// leavesMachine says whether host is reached through the interface that leads
// to the gateway. A service on this machine, or in one of its containers,
// answers without any network. From a container on a bridge network everything
// goes out through the same interface, so the machine is told by its own
// addresses, and its containers by sharing a network the gateway is not in.
func leavesMachine(ctx context.Context, host, gw string, own []net.IP) bool {
	if host == "host.docker.internal" { // Docker's name for this machine; the agent does not list that address
		return false
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
	if err != nil {
		return false
	}
	nets, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	out, router := sourceFor(gw), net.ParseIP(gw)
	for _, ip := range ips {
		if src := sourceFor(ip.String()); src == nil || !src.Equal(out) || src.Equal(ip) || slices.ContainsFunc(own, ip.Equal) {
			return false
		}
		for _, a := range nets {
			if n, ok := a.(*net.IPNet); ok && n.Contains(ip) && !n.Contains(router) {
				return false
			}
		}
	}
	return len(ips) > 0
}

// targetHost is the host of a URL, host:port or host.
func targetHost(target string) string {
	host := outbound.Host(target)
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return strings.Trim(host, "[]")
}

// sourceFor is the local address used to talk to ip. Dialing UDP sends nothing.
func sourceFor(ip string) net.IP {
	c, err := net.Dial("udp4", net.JoinHostPort(ip, "9"))
	if err != nil {
		return nil
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP
}

// findGateway is the gateway the agent of this machine gives. If the agent has
// none right now (it may have started before the router), it is the one that
// last answered, never the container's.
func (s *SelfCheck) findGateway(ctx context.Context) string {
	if s.Host != nil {
		gw, addrs, err := s.Host(ctx)
		if gw != "" {
			return gw
		}
		if err != nil || len(addrs) > 0 {
			return s.seen
		}
	}
	find := s.gateway
	if find == nil {
		find = DefaultGateway
	}
	if ip := find(); ip != nil {
		return ip.String()
	}
	return ""
}

func (s *SelfCheck) pingGateway(ctx context.Context) (gw string, o netcheck.Outcome) {
	ping := s.ping
	if ping == nil {
		ping = func(ctx context.Context, ip string) netcheck.Outcome {
			return netcheck.Ping(ctx, netcheck.Spec{Target: ip, Timeout: 3}).Outcome
		}
	}
	if gw = s.findGateway(ctx); gw == "" {
		return "", ""
	}
	switch o = ping(ctx, gw); {
	case o == netcheck.OK:
		s.learned(gw)
	case o == netcheck.Fail && gw == s.seen && s.silent.IsZero():
		s.silent = time.Now()
	}
	return gw, o
}

// DefaultGateway is the IPv4 default route, nil if there is none.
func DefaultGateway() net.IP {
	b, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return nil
	}
	for _, line := range strings.Split(string(b), "\n")[1:] {
		f := strings.Fields(line)
		if len(f) < 3 || f[1] != "00000000" {
			continue
		}
		v, err := strconv.ParseUint(f[2], 16, 32)
		if err != nil || v == 0 {
			continue
		}
		return net.IPv4(byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
	}
	return nil
}
