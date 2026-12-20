package uptime

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"

	"github.com/farravid/farranest/internal/dockerapi"
)

// Checker probes targets for real (the demo replaces it with a simulator).
type Checker struct {
	Transport *http.Transport
	Docker    *dockerapi.Client
	Restarts  RestartTracker
	// Forbidden lists the Docker API endpoints (tcp://host:port) that HTTP,
	// TCP and TLS monitors may never connect to.
	Forbidden func() []string
	// RDAP reads domain expiry dates; nil turns domain checks inconclusive.
	RDAP *RDAP
	// Reveal opens a sealed secret of an HTTP monitor ("" when it can't).
	Reveal func(field, sealed string) string
}

func NewChecker(docker *dockerapi.Client) *Checker {
	c := &Checker{Docker: docker}
	c.Transport = &http.Transport{
		Proxy:               nil,
		DialContext:         c.dialer().DialContext,
		MaxIdleConnsPerHost: 1,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		DisableKeepAlives:   true, // every check measures a full connection, like a visitor would
	}
	return c
}

func ms(d time.Duration) *float64 {
	v := float64(d.Microseconds()) / 1000
	return &v
}

func (c *Checker) Probe(ctx context.Context, cfg Config) Observation {
	timeout := time.Duration(cfg.Timeout) * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var o Observation
	switch cfg.Type {
	case "http":
		o = c.HTTP(ctx, cfg)
	case "tcp":
		o = c.TCP(ctx, cfg)
	case "ping":
		o = Ping(ctx, cfg)
	case "dns":
		o = c.DNS(ctx, cfg)
	case "docker":
		o = c.DockerHealth(ctx, cfg)
	case "tls":
		o = c.TLS(ctx, cfg)
	case "domain":
		o = c.Domain(ctx, cfg)
	default:
		o = Observation{Outcome: OutcomeInconclusive, Message: "Unknown check type"}
	}
	o.At = time.Now()
	return o
}

// netFailure turns a dial/transport error into a plain-language observation.
func netFailure(err error, timeout int) Observation {
	var dnsErr *net.DNSError
	var certErr *tls.CertificateVerificationError
	var unk x509.UnknownAuthorityError
	var host x509.HostnameError
	switch {
	case errors.Is(err, errDockerAPI):
		return Observation{Outcome: OutcomeFail, Message: "Farranest does not check its own Docker proxies: they would give this check the environment (passwords) of the containers"}
	case errors.As(err, &certErr), errors.As(err, &unk), errors.As(err, &host):
		return Observation{Outcome: OutcomeFail, Message: "The TLS certificate is not valid: " + shortErr(err)}
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		return Observation{Outcome: OutcomeFail, NetError: true, Message: "The name does not exist in DNS"}
	case errors.As(err, &dnsErr):
		return Observation{Outcome: OutcomeFail, NetError: true, Message: "The name could not be resolved"}
	case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
		return Observation{Outcome: OutcomeFail, NetError: true, Message: fmt.Sprintf("No response within %d s", timeout)}
	case strings.Contains(err.Error(), "connection refused"):
		return Observation{Outcome: OutcomeFail, NetError: true, Message: "Connection refused: the port is closed"}
	case strings.Contains(err.Error(), "no route to host"), strings.Contains(err.Error(), "network is unreachable"):
		return Observation{Outcome: OutcomeFail, NetError: true, Message: "No route to the machine"}
	}
	return Observation{Outcome: OutcomeFail, NetError: true, Message: shortErr(err)}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func shortErr(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i > 0 && len(s) > 120 {
		s = s[i+2:]
	}
	return s
}

// loginPortals are pages that answer 200 for a protected service while the
// service itself may be dead. Matched on the final host/path and the body.
var loginPortals = []struct{ name, needle string }{
	{"Authelia", "authelia"},
	{"Authentik", "authentik"},
	{"Cloudflare Access", "cloudflareaccess.com"},
	{"oauth2-proxy", "oauth2-proxy"},
	{"oauth2-proxy", "/oauth2/start"},
	{"Pomerium", "pomerium"},
	{"Keycloak", "kc-form-login"},
	{"Tinyauth", "tinyauth"},
}

// detectPortal looks at every address the redirects went through (a portal
// can send on elsewhere) and at the final body.
func detectPortal(urls []*url.URL, body []byte) string {
	var b strings.Builder
	for _, u := range urls {
		b.WriteString(u.String() + "\n")
	}
	hay := strings.ToLower(b.String() + string(body))
	for _, p := range loginPortals {
		if strings.Contains(hay, p.needle) {
			return p.name
		}
	}
	return ""
}

func sameSite(a, b string) bool {
	a, b = strings.TrimPrefix(strings.ToLower(a), "www."), strings.TrimPrefix(strings.ToLower(b), "www.")
	ha, _, _ := strings.Cut(a, ":")
	hb, _, _ := strings.Cut(b, ":")
	return ha == hb
}

// sameOrigin: same scheme, host and port, so a secret neither travels in clear
// nor reaches another service on the same host.
func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if strings.EqualFold(u.Scheme, "https") {
			return "443"
		}
		return "80"
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

func (c *Checker) HTTP(ctx context.Context, cfg Config) Observation {
	orig, err := url.Parse(cfg.Target)
	if err != nil {
		return Observation{Outcome: OutcomeFail, Message: "The URL is not valid"}
	}
	tr := c.Transport
	if cfg.IgnoreTLS {
		tr = tr.Clone()
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	req, secretHeaders, err := c.request(ctx, cfg)
	if err != nil {
		return Observation{Outcome: OutcomeInconclusive, Message: err.Error()}
	}
	var visited []*url.URL
	client := &http.Client{Transport: tr, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		visited = append(visited, req.URL)
		// Go drops Authorization on a redirect to another domain, but not on
		// one to http or another port of the same host, and never headers it
		// doesn't know are secret (X-Api-Key...).
		if !sameOrigin(req.URL, orig) {
			req.Header.Del("Authorization")
			for _, h := range secretHeaders {
				req.Header.Del(h)
			}
		}
		return nil
	}}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return netFailure(err, cfg.Timeout)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	o := Observation{LatencyMs: ms(time.Since(start))}
	var warnBefore time.Duration
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		cert := resp.TLS.PeerCertificates[0]
		o.CertExpiresAt = &cert.NotAfter
		warnBefore = certWarnBefore(cert, cfg.TLSWarnDays)
	}
	code := resp.StatusCode
	final := resp.Request.URL
	portal := detectPortal(append(visited, final), body)
	if portal != "" && strings.Contains(strings.ToLower(cfg.Target), strings.ToLower(portal)) {
		portal = "" // the check watches the portal itself
	}
	for _, d := range cfg.DegradedCodes {
		if d == code {
			o.Outcome = OutcomeDegraded
			o.Message = fmt.Sprintf("Answers %d (%s): the service is up, but limited", code, http.StatusText(code))
			return o
		}
	}
	if !statusMatches(cfg.ExpectedStatus, code) {
		o.Outcome = OutcomeFail
		o.Message = fmt.Sprintf("Answers %d (%s); expected %s", code, http.StatusText(code), cfg.ExpectedStatus)
		return o
	}
	login := "" // AllowLoginPage and the login wall answered: say so, the app behind it isn't seen
	switch {
	case !cfg.AllowLoginPage && portal != "":
		o.Outcome = OutcomeFail
		o.Message = fmt.Sprintf("Answers with the %s login page instead of the service", portal)
		return o
	case !cfg.AllowLoginPage && !sameSite(final.Host, orig.Host):
		o.Outcome = OutcomeFail
		o.Message = "Redirects to another site (" + final.Host + "); probably a login page"
		return o
	case portal != "":
		login = portal
	case !sameSite(final.Host, orig.Host):
		login = final.Host
	}
	if cfg.Keyword != "" {
		found := bytes.Contains(bytes.ToLower(body), bytes.ToLower([]byte(cfg.Keyword)))
		if cfg.KeywordMode == "absent" && found {
			o.Outcome = OutcomeFail
			o.Message = fmt.Sprintf("The response contains '%s', which should not appear", cfg.Keyword)
			return o
		}
		if cfg.KeywordMode != "absent" && !found {
			o.Outcome = OutcomeFail
			o.Message = fmt.Sprintf("'%s' is missing from the response", cfg.Keyword)
			return o
		}
	}
	if cfg.JSONPath != "" {
		var doc any
		if err := json.Unmarshal(body, &doc); err != nil {
			o.Outcome = OutcomeFail
			o.Message = "The response is not valid JSON"
			return o
		}
		v, ok := JSONLookup(doc, cfg.JSONPath)
		if !ok {
			o.Outcome = OutcomeFail
			o.Message = fmt.Sprintf("%s is missing from the JSON", cfg.JSONPath)
			return o
		}
		if cfg.JSONExpected != "" && fmt.Sprint(v) != cfg.JSONExpected {
			o.Outcome = OutcomeFail
			// The value itself stays out: whatever the response holds
			// (a token, a password) would reach every viewer of the history.
			o.Message = fmt.Sprintf("%s is not '%s'", cfg.JSONPath, cfg.JSONExpected)
			return o
		}
	}
	if o.CertExpiresAt != nil && warnBefore > 0 {
		if left := time.Until(*o.CertExpiresAt); left < warnBefore {
			days := left.Hours() / 24
			o.Outcome = OutcomeDegraded
			o.Message = answersCertMsg(int(days))
			return o
		}
	}
	o.Outcome = OutcomeOK
	o.Message = fmt.Sprintf("Answers %d", code)
	if login != "" {
		o.Message = fmt.Sprintf("Answers with a login page (%s): the route works, but from here the app itself can't be seen", login)
	}
	return o
}

var errCantReveal = errors.New("A saved password, token or secret header of this monitor can't be decrypted (did FARRANEST_SECRET_KEY change?): enter it again")

// request builds the HTTP check's request: method, headers, body and
// authentication, with its secrets opened. It returns the names of the
// headers that carry a secret, so a redirect to another site drops them.
func (c *Checker) request(ctx context.Context, cfg Config) (*http.Request, []string, error) {
	reveal := func(field, sealed string) (string, error) {
		v := ""
		if c.Reveal != nil {
			v = c.Reveal(field, sealed)
		}
		if v == "" {
			return "", errCantReveal
		}
		return v, nil
	}
	method := cfg.Method
	if method == "" {
		method = http.MethodGet
	}
	var body io.Reader
	if cfg.Body != "" && methodHasBody(method) {
		body = strings.NewReader(cfg.Body)
	}
	req, err := http.NewRequestWithContext(ctx, method, cfg.Target, body)
	if err != nil {
		return nil, nil, errors.New("The URL is not valid")
	}
	req.Header.Set("User-Agent", "Farranest/1 (uptime)")
	req.Header.Set("Accept", "text/html,application/json;q=0.9,*/*;q=0.8")
	if body != nil && json.Valid([]byte(cfg.Body)) {
		req.Header.Set("Content-Type", "application/json")
	}
	var secret []string
	for _, h := range cfg.Headers {
		v := h.Value
		if h.Secret {
			if v, err = reveal(FieldHeader, v); err != nil {
				return nil, nil, err
			}
			secret = append(secret, h.Name)
		}
		if strings.EqualFold(h.Name, "Host") {
			req.Host = v
			continue
		}
		req.Header.Set(h.Name, v)
	}
	switch cfg.Auth {
	case "basic":
		pass := ""
		if cfg.AuthSecret != "" {
			if pass, err = reveal(FieldAuthSecret, cfg.AuthSecret); err != nil {
				return nil, nil, err
			}
		}
		req.SetBasicAuth(cfg.AuthUser, pass)
		secret = append(secret, "Authorization")
	case "bearer":
		tok, err := reveal(FieldAuthSecret, cfg.AuthSecret)
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		secret = append(secret, "Authorization")
	}
	return req, secret, nil
}

// JSONLookup follows a path like "data.items[0].status" (a leading "$." is allowed).
func JSONLookup(doc any, path string) (any, bool) {
	path = strings.TrimPrefix(strings.TrimPrefix(path, "$"), ".")
	cur := doc
	for _, part := range strings.Split(path, ".") {
		if part == "" {
			continue
		}
		name, rest, _ := strings.Cut(part, "[")
		if name != "" {
			m, ok := cur.(map[string]any)
			if !ok {
				return nil, false
			}
			if cur, ok = m[name]; !ok {
				return nil, false
			}
		}
		for rest != "" {
			idxStr, after, ok := strings.Cut(rest, "]")
			if !ok {
				return nil, false
			}
			idx, err := strconv.Atoi(idxStr)
			arr, isArr := cur.([]any)
			if err != nil || !isArr || idx < 0 || idx >= len(arr) {
				return nil, false
			}
			cur = arr[idx]
			rest = strings.TrimPrefix(after, "[")
		}
	}
	return cur, true
}

func (c *Checker) TCP(ctx context.Context, cfg Config) Observation {
	d := c.dialer()
	start := time.Now()
	conn, err := d.DialContext(ctx, "tcp", cfg.Target)
	if err != nil {
		return netFailure(err, cfg.Timeout)
	}
	conn.Close()
	return Observation{Outcome: OutcomeOK, LatencyMs: ms(time.Since(start)), Message: "The port accepts connections"}
}

// Ping uses unprivileged ICMP sockets, so the web container needs no NET_RAW.
func Ping(ctx context.Context, cfg Config) Observation {
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", cfg.Target)
	if err != nil || len(ips) == 0 {
		if err == nil {
			err = errors.New("no IPv4 address")
		}
		return netFailure(err, cfg.Timeout)
	}
	c, err := icmp.ListenPacket("udp4", "0.0.0.0")
	if err != nil {
		return Observation{Outcome: OutcomeInconclusive, Message: "This system does not allow unprivileged ping (net.ipv4.ping_group_range)"}
	}
	defer c.Close()
	msg := icmp.Message{Type: ipv4.ICMPTypeEcho, Body: &icmp.Echo{ID: os.Getpid() & 0xffff, Seq: 1, Data: []byte("farranest-uptime")}}
	b, _ := msg.Marshal(nil)
	if dl, ok := ctx.Deadline(); ok {
		c.SetDeadline(dl)
	}
	start := time.Now()
	if _, err := c.WriteTo(b, &net.UDPAddr{IP: ips[0]}); err != nil {
		return netFailure(err, cfg.Timeout)
	}
	buf := make([]byte, 1500)
	for {
		n, _, err := c.ReadFrom(buf)
		if err != nil {
			if isTimeout(err) {
				return Observation{Outcome: OutcomeFail, NetError: true, Message: fmt.Sprintf("No ping reply within %d s", cfg.Timeout)}
			}
			return netFailure(err, cfg.Timeout)
		}
		rm, err := icmp.ParseMessage(1, buf[:n])
		if err == nil && rm.Type == ipv4.ICMPTypeEchoReply {
			return Observation{Outcome: OutcomeOK, LatencyMs: ms(time.Since(start)), Message: "Answers ping"}
		}
	}
}

// DNS asks the system resolver, or cfg.DNSServer through the same guarded
// dialer as the other checks: a DNS server pointed at a Docker proxy is refused.
func (c *Checker) DNS(ctx context.Context, cfg Config) Observation {
	r := net.DefaultResolver
	var refused atomic.Bool // the resolver hides why it couldn't dial; lookups may dial in parallel
	if cfg.DNSServer != "" {
		server := cfg.DNSServer
		if _, _, err := net.SplitHostPort(server); err != nil {
			server = net.JoinHostPort(server, "53")
		}
		d := c.dialer()
		r = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			conn, err := d.DialContext(ctx, network, server)
			if errors.Is(err, errDockerAPI) {
				refused.Store(true)
			}
			return conn, err
		}}
	}
	start := time.Now()
	var answers []string
	var err error
	switch strings.ToUpper(cfg.DNSRecordType) {
	case "AAAA":
		var ips []net.IP
		ips, err = r.LookupIP(ctx, "ip6", cfg.Target)
		for _, ip := range ips {
			answers = append(answers, ip.String())
		}
	case "CNAME":
		var c string
		c, err = r.LookupCNAME(ctx, cfg.Target)
		answers = append(answers, c)
	case "MX":
		var mx []*net.MX
		mx, err = r.LookupMX(ctx, cfg.Target)
		for _, m := range mx {
			answers = append(answers, m.Host)
		}
	case "TXT":
		answers, err = r.LookupTXT(ctx, cfg.Target)
	case "NS":
		var ns []*net.NS
		ns, err = r.LookupNS(ctx, cfg.Target)
		for _, n := range ns {
			answers = append(answers, n.Host)
		}
	default:
		var ips []net.IP
		ips, err = r.LookupIP(ctx, "ip4", cfg.Target)
		for _, ip := range ips {
			answers = append(answers, ip.String())
		}
	}
	if refused.Load() {
		err = errDockerAPI
	}
	if err != nil {
		o := netFailure(err, cfg.Timeout)
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			o.NetError = false // the resolver answered: the record really is missing
		}
		return o
	}
	o := Observation{LatencyMs: ms(time.Since(start))}
	joined := strings.Join(answers, ", ")
	if cfg.DNSExpected != "" && !strings.Contains(strings.ToLower(joined), strings.ToLower(cfg.DNSExpected)) {
		o.Outcome = OutcomeFail
		o.Message = fmt.Sprintf("Got %s; expected %s", joined, cfg.DNSExpected)
		return o
	}
	o.Outcome = OutcomeOK
	o.Message = "Resolves to " + joined
	return o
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
		return Observation{Outcome: OutcomeInconclusive, Message: "Can't query Docker: " + shortErr(err)}
	}
	o := ContainerObservation(in, &c.Restarts, cfg.ID, time.Now())
	o.LatencyMs = ms(time.Since(start))
	return o
}

// Plurals: each count gets its own format, and its own catalog entry.
func certExpiresMsg(days int) string {
	if days == 1 {
		return "Certificate expires in 1 day"
	}
	return fmt.Sprintf("Certificate expires in %d days", days)
}

func answersCertMsg(days int) string {
	if days == 1 {
		return "Answers fine, but the certificate expires in 1 day"
	}
	return fmt.Sprintf("Answers fine, but the certificate expires in %d days", days)
}

func certValidMsg(days int) string {
	if days == 1 {
		return "Certificate valid for 1 more day"
	}
	return fmt.Sprintf("Certificate valid for %d more days", days)
}

func (c *Checker) TLS(ctx context.Context, cfg Config) Observation {
	target := cfg.Target
	if u, err := url.Parse(target); err == nil && u.Host != "" {
		target = u.Host
	}
	host := target
	if h, _, err := net.SplitHostPort(target); err == nil {
		host = h
	} else {
		target = net.JoinHostPort(target, "443")
	}
	d := &tls.Dialer{NetDialer: c.dialer(), Config: &tls.Config{ServerName: host}}
	start := time.Now()
	conn, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		return netFailure(err, cfg.Timeout)
	}
	defer conn.Close()
	certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return Observation{Outcome: OutcomeFail, Message: "The server presents no certificate"}
	}
	exp := certs[0].NotAfter
	o := Observation{LatencyMs: ms(time.Since(start)), CertExpiresAt: &exp}
	left := time.Until(exp)
	days := int(left.Hours() / 24)
	warn := cfg.TLSWarnDays
	if warn == 0 {
		warn = 14
	}
	switch {
	case left < 0:
		o.Outcome, o.Message, o.Kind = OutcomeFail, "The certificate has expired", "cert_expiring"
	case left < certWarnBefore(certs[0], warn):
		o.Outcome, o.Message, o.Kind = OutcomeDegraded, certExpiresMsg(days), "cert_expiring"
	default:
		o.Outcome, o.Message = OutcomeOK, certValidMsg(days)
	}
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
	o := Ping(ctx, Config{Target: gw.String(), Timeout: 3})
	return o.Outcome != OutcomeFail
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

// certWarnBefore is how long before expiry a certificate is worth a warning.
// Short-lived ones (Caddy's internal CA issues 12 h certificates and renews
// them by itself) are always inside a window of days: for those, a sixth of
// their life, so only a renewal that is late counts.
func certWarnBefore(c *x509.Certificate, days int) time.Duration {
	w := time.Duration(days) * 24 * time.Hour
	if life := c.NotAfter.Sub(c.NotBefore) / 6; life < w {
		return life
	}
	return w
}
