package uptime

import (
	"context"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/netcheck"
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
	Target func() string // optional host:port to dial; empty uses the default gateway
	mu     sync.Mutex
	last   time.Time
	ok     bool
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
	gw := DefaultGateway()
	if gw == nil {
		return true // nothing to compare against: never hide a real failure
	}
	o := netcheck.Ping(ctx, netcheck.Spec{Target: gw.String(), Timeout: 3})
	return o.Outcome != netcheck.Fail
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
