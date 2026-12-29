// Package netcheck runs one HTTP, TCP, ping, DNS or TLS check. The hub and
// farranest-agent share it: whoever runs the check, the verdict comes from the
// same code. It knows nothing of monitors, retries or incidents (internal/uptime).
package netcheck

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
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
)

type Outcome string

const (
	OK           Outcome = "ok"
	Degraded     Outcome = "degraded"
	Fail         Outcome = "fail"
	Inconclusive Outcome = "inconclusive" // the check could not be made: it says nothing about the target
)

// Header is a header an HTTP check sends. The value of a Secret one is sealed
// in a stored monitor, plain in a Spec sent to an agent.
type Header struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Secret bool   `json:"secret,omitempty"`
}

// Spec is one check: the part of a monitor's configuration that says what to
// ask and what to expect.
type Spec struct {
	Type           string   `json:"type"` // http | tcp | ping | dns | tls
	Target         string   `json:"target"`
	Timeout        int      `json:"timeout"` // seconds
	ExpectedStatus string   `json:"expectedStatus,omitempty"`
	DegradedCodes  []int    `json:"degradedCodes,omitempty"`
	Keyword        string   `json:"keyword,omitempty"`
	KeywordMode    string   `json:"keywordMode,omitempty"` // present | absent
	JSONPath       string   `json:"jsonPath,omitempty"`
	JSONExpected   string   `json:"jsonExpected,omitempty"`
	DNSRecordType  string   `json:"dnsRecordType,omitempty"`
	DNSServer      string   `json:"dnsServer,omitempty"`
	DNSExpected    string   `json:"dnsExpected,omitempty"`
	TLSWarnDays    int      `json:"tlsWarnDays,omitempty"`
	IgnoreTLS      bool     `json:"ignoreTls,omitempty"`
	AllowLoginPage bool     `json:"allowLoginPage,omitempty"`
	Method         string   `json:"method,omitempty"`
	Headers        []Header `json:"headers,omitempty"`
	Body           string   `json:"body,omitempty"`
	Auth           string   `json:"auth,omitempty"`
	AuthUser       string   `json:"authUser,omitempty"`
	AuthSecret     string   `json:"authSecret,omitempty"`
	// NoRedirects: a redirect is the answer, and nothing else is asked for.
	NoRedirects bool `json:"noRedirects,omitempty"`
}

const (
	MaxBody    = 64 << 10
	MaxHeaders = 50
	MaxTimeout = 120 // seconds
)

// Result is what a check found. It never carries the response itself.
type Result struct {
	Outcome       Outcome    `json:"outcome"`
	LatencyMs     *float64   `json:"latencyMs,omitempty"`
	Message       string     `json:"message"`
	NetError      bool       `json:"netError,omitempty"` // connection, DNS or timeout
	CertExpiresAt *time.Time `json:"certExpiresAt,omitempty"`
	CertIssuedAt  *time.Time `json:"certIssuedAt,omitempty"`
	Kind          string     `json:"kind,omitempty"` // see uptime.Result.Kind
}

// Fields a sealed secret of a check is bound to.
const (
	FieldAuthSecret = "monitors.auth"
	FieldHeader     = "monitors.header"
)

type Checker struct {
	Transport *http.Transport
	// Forbidden lists the Docker API endpoints (tcp://host:port) that no
	// check may connect to.
	Forbidden func() []string
	// Reveal opens a sealed secret of an HTTP check ("" when it can't).
	Reveal func(field, sealed string) string
}

func New() *Checker {
	c := &Checker{}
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

// Run makes the check within its timeout.
func (c *Checker) Run(ctx context.Context, s Spec) Result {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(s.Timeout)*time.Second)
	defer cancel()
	switch s.Type {
	case "http":
		return c.HTTP(ctx, s)
	case "tcp":
		return c.TCP(ctx, s)
	case "ping":
		return Ping(ctx, s)
	case "dns":
		return c.DNS(ctx, s)
	case "tls":
		return c.TLS(ctx, s)
	}
	return Result{Outcome: Inconclusive, Message: "Unknown check type"}
}

func ms(d time.Duration) *float64 {
	v := float64(d.Microseconds()) / 1000
	return &v
}

// netFailure turns a dial/transport error into a plain-language result.
func netFailure(err error, timeout int) Result {
	var dnsErr *net.DNSError
	var certErr *tls.CertificateVerificationError
	var unk x509.UnknownAuthorityError
	var host x509.HostnameError
	switch {
	case errors.Is(err, errDockerAPI):
		return Result{Outcome: Fail, Message: "Farranest does not check its own Docker proxies: they would give this check the environment (passwords) of the containers"}
	case errors.As(err, &certErr), errors.As(err, &unk), errors.As(err, &host):
		return Result{Outcome: Fail, Message: "The TLS certificate is not valid: " + ShortErr(err)}
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		return Result{Outcome: Fail, NetError: true, Message: "The name does not exist in DNS"}
	case errors.As(err, &dnsErr):
		return Result{Outcome: Fail, NetError: true, Message: "The name could not be resolved"}
	case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
		return Result{Outcome: Fail, NetError: true, Message: fmt.Sprintf("No response within %d s", timeout)}
	case quotesAnswer(err):
		return Result{Outcome: Fail, NetError: true, Message: "The answer is not valid HTTP"}
	case strings.Contains(err.Error(), "connection refused"):
		return Result{Outcome: Fail, NetError: true, Message: "Connection refused: the port is closed"}
	case strings.Contains(err.Error(), "no route to host"), strings.Contains(err.Error(), "network is unreachable"):
		return Result{Outcome: Fail, NetError: true, Message: "No route to the machine"}
	}
	return Result{Outcome: Fail, NetError: true, Message: ShortErr(err)}
}

// quotesAnswer: Go quotes the part of an HTTP answer it could not read (a
// status line, a header, a Content-Length, a Location), and a check never
// gives back an answer.
func quotesAnswer(err error) bool {
	var ue *url.Error
	return errors.As(err, &ue) && strings.Contains(ue.Err.Error(), `"`)
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func ShortErr(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i > 0 && len(s) > 120 {
		s = s[i+2:]
	}
	return s
}

// loginPortals are pages that answer 200 for a protected service while the
// service itself may be dead. A product name counts in the addresses visited
// and the page title only: a dashboard or a wiki names it in its links. A mark
// of the login page itself counts anywhere in the body.
var loginPortals = []struct {
	name, needle string
	inBody       bool
}{
	{"Authelia", "authelia", false},
	{"Authentik", "authentik", false},
	{"Cloudflare Access", "cloudflareaccess.com", true},
	{"oauth2-proxy", "oauth2-proxy", false},
	{"oauth2-proxy", "/oauth2/start", true},
	{"Pomerium", "pomerium", false},
	{"Keycloak", "kc-form-login", true},
	{"Tinyauth", "tinyauth", false},
}

// Only the first: an inline SVG icon has a <title> of its own.
var pageTitle = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

// detectPortal looks at every address the redirects went through (a portal
// can send on elsewhere) and at the final body.
func detectPortal(urls []*url.URL, body []byte) string {
	var b strings.Builder
	for _, u := range urls {
		b.WriteString(u.String() + "\n")
	}
	if m := pageTitle.FindSubmatch(body); m != nil {
		b.Write(m[1])
	}
	named, page := strings.ToLower(b.String()), strings.ToLower(string(body))
	for _, p := range loginPortals {
		if strings.Contains(named, p.needle) || p.inBody && strings.Contains(page, p.needle) {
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

func (c *Checker) HTTP(ctx context.Context, cfg Spec) Result {
	orig, err := url.Parse(cfg.Target)
	if err != nil {
		return Result{Outcome: Fail, Message: "The URL is not valid"}
	}
	tr := c.Transport
	if cfg.IgnoreTLS {
		tr = tr.Clone()
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	req, secretHeaders, err := c.request(ctx, cfg)
	if err != nil {
		return Result{Outcome: Inconclusive, Message: err.Error()}
	}
	var visited []*url.URL
	client := &http.Client{Transport: tr, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if cfg.NoRedirects {
			return http.ErrUseLastResponse
		}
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
		var ue *url.Error
		if errors.As(err, &ue) && len(visited) > 0 {
			ue.URL = orig.Redacted() // where a redirect went is part of an answer
		}
		return netFailure(err, cfg.Timeout)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	o := Result{LatencyMs: ms(time.Since(start))}
	var warnBefore time.Duration
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		cert := resp.TLS.PeerCertificates[0]
		o.CertExpiresAt, o.CertIssuedAt = &cert.NotAfter, &cert.NotBefore
		warnBefore = certWarnBefore(cert, cfg.TLSWarnDays)
	}
	code := resp.StatusCode
	if cfg.NoRedirects && code/100 == 3 && resp.Header.Get("Location") != "" {
		o.Outcome = OK
		o.Message = fmt.Sprintf("Answers %d: it redirects elsewhere, and that was not followed", code)
		return o
	}
	final := resp.Request.URL
	portal := detectPortal(append(visited, final), body)
	if portal != "" && strings.Contains(strings.ToLower(cfg.Target), strings.ToLower(portal)) {
		portal = "" // the check watches the portal itself
	}
	for _, d := range cfg.DegradedCodes {
		if d == code {
			o.Outcome = Degraded
			o.Message = fmt.Sprintf("Answers %d (%s): the service is up, but limited", code, http.StatusText(code))
			return o
		}
	}
	if !Accepts(cfg.ExpectedStatus, code) {
		o.Outcome = Fail
		o.Message = fmt.Sprintf("Answers %d (%s); expected %s", code, http.StatusText(code), cfg.ExpectedStatus)
		return o
	}
	login := "" // AllowLoginPage and the login wall answered: say so, the app behind it isn't seen
	switch {
	case !cfg.AllowLoginPage && portal != "":
		o.Outcome = Fail
		o.Message = fmt.Sprintf("Answers with the %s login page instead of the service", portal)
		return o
	case !cfg.AllowLoginPage && !sameSite(final.Host, orig.Host):
		o.Outcome = Fail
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
			o.Outcome = Fail
			o.Message = fmt.Sprintf("The response contains '%s', which should not appear", cfg.Keyword)
			return o
		}
		if cfg.KeywordMode != "absent" && !found {
			o.Outcome = Fail
			o.Message = fmt.Sprintf("'%s' is missing from the response", cfg.Keyword)
			return o
		}
	}
	if cfg.JSONPath != "" {
		var doc any
		if err := json.Unmarshal(body, &doc); err != nil {
			o.Outcome = Fail
			o.Message = "The response is not valid JSON"
			return o
		}
		v, ok := JSONLookup(doc, cfg.JSONPath)
		if !ok {
			o.Outcome = Fail
			o.Message = fmt.Sprintf("%s is missing from the JSON", cfg.JSONPath)
			return o
		}
		if cfg.JSONExpected != "" && fmt.Sprint(v) != cfg.JSONExpected && !jsonAsWritten(body, cfg.JSONPath, cfg.JSONExpected) {
			o.Outcome = Fail
			// The value itself stays out: whatever the response holds
			// (a token, a password) would reach every viewer of the history.
			o.Message = fmt.Sprintf("%s is not '%s'", cfg.JSONPath, cfg.JSONExpected)
			return o
		}
	}
	if o.CertExpiresAt != nil && warnBefore > 0 {
		if left := time.Until(*o.CertExpiresAt); left < warnBefore {
			days := left.Hours() / 24
			o.Outcome = Degraded
			o.Message = answersCertMsg(int(days))
			if left < 0 { // accepted only with IgnoreTLS
				o.Message = "Answers fine, but the certificate has expired"
			}
			return o
		}
	}
	o.Outcome = OK
	o.Message = fmt.Sprintf("Answers %d", code)
	if login != "" {
		o.Message = fmt.Sprintf("Answers with a login page (%s): the route works, but from here the app itself can't be seen", login)
	}
	return o
}

var ErrCantReveal = errors.New("A saved password, token or secret header of this monitor can't be decrypted (did FARRANEST_SECRET_KEY change?): enter it again")

// request builds the HTTP check's request: method, headers, body and
// authentication, with its secrets opened. It returns the names of the
// headers that carry a secret, so a redirect to another site drops them.
func (c *Checker) request(ctx context.Context, cfg Spec) (*http.Request, []string, error) {
	reveal := func(field, sealed string) (string, error) {
		v := ""
		if c.Reveal != nil {
			v = c.Reveal(field, sealed)
		}
		if v == "" {
			return "", ErrCantReveal
		}
		return v, nil
	}
	method := cfg.Method
	if method == "" {
		method = http.MethodGet
	}
	var body io.Reader
	if cfg.Body != "" && MethodHasBody(method) {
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

// jsonAsWritten compares with numbers as the response writes them: as float64,
// 1234567 prints as 1.234567e+06.
func jsonAsWritten(body []byte, path, want string) bool {
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	var doc any
	if d.Decode(&doc) != nil {
		return false
	}
	v, ok := JSONLookup(doc, path)
	return ok && fmt.Sprint(v) == want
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

func (c *Checker) TCP(ctx context.Context, cfg Spec) Result {
	d := c.dialer()
	start := time.Now()
	conn, err := d.DialContext(ctx, "tcp", cfg.Target)
	if err != nil {
		return netFailure(err, cfg.Timeout)
	}
	conn.Close()
	return Result{Outcome: OK, LatencyMs: ms(time.Since(start)), Message: "The port accepts connections"}
}

// Ping uses unprivileged ICMP sockets, so the web container needs no NET_RAW.
func Ping(ctx context.Context, cfg Spec) Result {
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", cfg.Target)
	if err != nil || len(ips) == 0 {
		if err == nil {
			err = errors.New("no IPv4 address")
		}
		return netFailure(err, cfg.Timeout)
	}
	c, err := icmp.ListenPacket("udp4", "0.0.0.0")
	if err != nil {
		return Result{Outcome: Inconclusive, Message: "This system does not allow unprivileged ping (net.ipv4.ping_group_range)"}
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
				return Result{Outcome: Fail, NetError: true, Message: fmt.Sprintf("No ping reply within %d s", cfg.Timeout)}
			}
			return netFailure(err, cfg.Timeout)
		}
		rm, err := icmp.ParseMessage(1, buf[:n])
		if err == nil && rm.Type == ipv4.ICMPTypeEchoReply {
			return Result{Outcome: OK, LatencyMs: ms(time.Since(start)), Message: "Answers ping"}
		}
	}
}

// DNS asks the system resolver, or cfg.DNSServer through the same guarded
// dialer as the other checks: a DNS server pointed at a Docker proxy is refused.
func (c *Checker) DNS(ctx context.Context, cfg Spec) Result {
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
	o := Result{LatencyMs: ms(time.Since(start))}
	joined := strings.Join(answers, ", ")
	if cfg.DNSExpected != "" && !strings.Contains(strings.ToLower(joined), strings.ToLower(cfg.DNSExpected)) {
		o.Outcome = Fail
		o.Message = fmt.Sprintf("Got %s; expected %s", joined, cfg.DNSExpected)
		return o
	}
	o.Outcome = OK
	o.Message = "Resolves to " + joined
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

func (c *Checker) TLS(ctx context.Context, cfg Spec) Result {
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
		return Result{Outcome: Fail, Message: "The server presents no certificate"}
	}
	exp := certs[0].NotAfter
	o := Result{LatencyMs: ms(time.Since(start)), CertExpiresAt: &exp, CertIssuedAt: &certs[0].NotBefore}
	left := time.Until(exp)
	days := int(left.Hours() / 24)
	warn := cfg.TLSWarnDays
	if warn == 0 {
		warn = 14
	}
	switch {
	case left < 0:
		o.Outcome, o.Message, o.Kind = Fail, "The certificate has expired", "cert_expiring"
	case left < certWarnBefore(certs[0], warn):
		o.Outcome, o.Message, o.Kind = Degraded, certExpiresMsg(days), "cert_expiring"
	default:
		o.Outcome, o.Message = OK, certValidMsg(days)
	}
	return o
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

type statusRange struct{ lo, hi int }

func ParseRanges(s string) ([]statusRange, error) {
	var out []statusRange
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		lo, hi, found := strings.Cut(part, "-")
		a, err := strconv.Atoi(strings.TrimSpace(lo))
		if err != nil {
			return nil, err
		}
		b := a
		if found {
			if b, err = strconv.Atoi(strings.TrimSpace(hi)); err != nil {
				return nil, err
			}
		}
		if a < 100 || b > 599 || a > b {
			return nil, errors.New("range")
		}
		out = append(out, statusRange{a, b})
	}
	if len(out) == 0 {
		return nil, errors.New("empty")
	}
	return out, nil
}

// Accepts: a monitor that expects these codes passes with this one.
func Accepts(expected string, code int) bool {
	rs, err := ParseRanges(expected)
	if err != nil {
		rs = []statusRange{{200, 299}}
	}
	for _, r := range rs {
		if code >= r.lo && code <= r.hi {
			return true
		}
	}
	return false
}

// MethodHasBody: GET and HEAD send no body; servers may ignore or refuse one.
func MethodHasBody(m string) bool { return m != "" && m != http.MethodGet && m != http.MethodHead }
