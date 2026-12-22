package uptime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
	"golang.org/x/sync/singleflight"

	"github.com/farravid/farranest/internal/netcheck"
	"github.com/farravid/farranest/internal/outbound"
)

const (
	// IANABootstrapURL lists which RDAP server answers for each TLD (RFC 9224).
	IANABootstrapURL = "https://data.iana.org/rdap/dns.json"

	// A registry is asked about a domain at most this often, whatever the
	// monitor's interval, retries or "check now": expiry dates move once a
	// year and registries rate-limit RDAP.
	domainMaxAge    = 12 * time.Hour
	bootstrapMaxAge = 24 * time.Hour
	// A check that could not tell (registry unreachable, rate limited) is
	// tried again after this long.
	domainRetry = time.Hour

	domainWarnDefault = 30
	// domainFinalDays is when the second notice goes out, whatever the first
	// warning was set to.
	domainFinalDays = 7

	KindDomainExpiring = "domain_expiring"
	stageFinal         = "final"
)

// errDomainNotFound: the registry answered that it has no such domain.
var errDomainNotFound = errors.New("domain not found")

// domainUnknown is why an expiry date could not be read. It is not a failure
// of the domain: the monitor shows "unknown" with this reason.
type domainUnknown struct {
	reason string
	final  bool // the registry answered; asking again soon would say the same
}

func (e *domainUnknown) Error() string { return e.reason }

func unknownf(format string, a ...any) error {
	return &domainUnknown{reason: fmt.Sprintf(format, a...)}
}

// RDAP reads domain expiry dates from the registries' RDAP servers, found
// through IANA's bootstrap file. Both are internet destinations, so requests
// go through the outbound registry: listed on the Outgoing connections page,
// sent through the configured proxy and cut by air-gapped mode.
type RDAP struct {
	Out          *outbound.Registry
	BootstrapURL string // empty: IANABootstrapURL
	// insecure lets tests use a plain-HTTP registry on loopback.
	insecure bool

	// No lock is held while asking the network: concurrent checks of one
	// domain (or of the bootstrap file) share a single request.
	group     singleflight.Group
	mu        sync.Mutex
	client    *http.Client
	services  []rdapService
	bootAt    time.Time
	bootTried bool
	answers   map[string]rdapAnswer
	servers   map[string]map[string]bool // RDAP host → domains asked there
}

type rdapService struct {
	tlds []string
	base string
}

type rdapAnswer struct {
	expires time.Time
	err     error
	at      time.Time
}

// DomainName turns what a person types (a name, a hostname or a URL) into the
// ASCII hostname to look up. IP addresses and empty labels are refused.
func DomainName(target string) (string, error) {
	h := strings.TrimSpace(target)
	if u, err := url.Parse(h); err == nil && u.Host != "" {
		h = u.Hostname()
	}
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	h, err := idna.Lookup.ToASCII(h)
	if err != nil || !strings.Contains(h, ".") || strings.ContainsAny(h, " /:[]") || net.ParseIP(h) != nil {
		return "", errors.New("invalid_domain")
	}
	for _, l := range strings.Split(h, ".") {
		if l == "" {
			return "", errors.New("invalid_domain")
		}
	}
	return h, nil
}

// registrable is the name a registry knows: the registered domain under the
// ICANN part of the public suffix list. Private suffixes (github.io,
// cdn.cloudflare.net, s3.amazonaws.com) are subdomains of a domain someone
// registered under an ICANN suffix, and that domain is the one that expires.
func registrable(host string) string {
	labels := strings.Split(host, ".")
	for i := 1; i < len(labels); i++ {
		cand := strings.Join(labels[i:], ".")
		if ps, icann := publicsuffix.PublicSuffix(cand); icann && ps == cand {
			return labels[i-1] + "." + cand
		}
	}
	// A TLD the list doesn't know: the last two labels.
	return strings.Join(labels[max(len(labels)-2, 0):], ".")
}

func (r *RDAP) bootstrapURL() string {
	if r.BootstrapURL != "" {
		return r.BootstrapURL
	}
	return IANABootstrapURL
}

// Expiry returns when domain's registration ends. The error is
// errDomainNotFound, or a *domainUnknown saying why it cannot be told.
func (r *RDAP) Expiry(ctx context.Context, domain string, now time.Time) (time.Time, error) {
	r.mu.Lock()
	a, ok := r.answers[domain]
	r.mu.Unlock()
	if ok && now.Sub(a.at) < a.maxAge() {
		return a.expires, a.err
	}
	v, _, _ := r.group.Do(domain, func() (any, error) {
		exp, err := r.lookup(ctx, domain, now)
		a := rdapAnswer{expires: exp, err: err, at: now}
		// "No such domain" is asked again on every check, so the retries that
		// confirm a failure really ask; a check that timed out or was
		// cancelled says nothing about the registry.
		if !errors.Is(err, errDomainNotFound) && ctx.Err() == nil {
			r.mu.Lock()
			if r.answers == nil {
				r.answers = map[string]rdapAnswer{}
			}
			r.answers[domain] = a
			r.mu.Unlock()
		}
		return a, nil
	})
	a = v.(rdapAnswer)
	return a.expires, a.err
}

func (r *RDAP) lookup(ctx context.Context, domain string, now time.Time) (time.Time, error) {
	svcs, err := r.loadBootstrap(ctx, now)
	if err != nil {
		return time.Time{}, err
	}
	base := serverFor(svcs, domain)
	if base == "" {
		tld := domain[strings.LastIndex(domain, ".")+1:]
		return time.Time{}, &domainUnknown{reason: fmt.Sprintf("The .%s registry has no RDAP service, so the expiry date can't be read", tld), final: true}
	}
	return r.query(ctx, base, domain)
}

// maxAge: a date, or "no RDAP" / "no date", holds for 12 h. A registry that
// could not be asked is tried again in an hour.
func (a rdapAnswer) maxAge() time.Duration {
	var unk *domainUnknown
	if errors.As(a.err, &unk) && !unk.final {
		return domainRetry
	}
	return domainMaxAge
}

func (r *RDAP) loadBootstrap(ctx context.Context, now time.Time) ([]rdapService, error) {
	r.mu.Lock()
	svcs := r.services
	fresh := svcs != nil && now.Sub(r.bootAt) < bootstrapMaxAge
	r.bootTried = true
	r.mu.Unlock()
	if fresh {
		return svcs, nil
	}
	v, err, _ := r.group.Do("\x00bootstrap", func() (any, error) { return r.fetchBootstrap(ctx) })
	if err != nil {
		if svcs != nil {
			return svcs, nil // a stale list still names the right servers
		}
		if errors.Is(err, outbound.ErrAirgap) {
			return nil, unknownf("Air-gapped mode is on, so the domain's registry is not asked")
		}
		return nil, unknownf("The list of RDAP servers (IANA) could not be read: %s", netcheck.ShortErr(err))
	}
	list := v.([]rdapService)
	r.mu.Lock()
	r.services, r.bootAt = list, now
	r.mu.Unlock()
	return list, nil
}

func (r *RDAP) fetchBootstrap(ctx context.Context) ([]rdapService, error) {
	req, _ := http.NewRequest(http.MethodGet, r.bootstrapURL(), nil)
	req.Header.Set("Accept", "application/json")
	var doc struct {
		Services [][][]string `json:"services"`
	}
	if err := r.getJSON(ctx, "rdap:bootstrap", req, &doc); err != nil {
		return nil, err
	}
	var list []rdapService
	for _, s := range doc.Services {
		if len(s) != 2 {
			continue
		}
		base := ""
		for _, u := range s[1] {
			if strings.HasPrefix(u, "https://") || r.insecure && base == "" {
				base = u
			}
		}
		if base == "" {
			continue // plain HTTP only: the answer could be altered on the way
		}
		svc := rdapService{base: strings.TrimRight(base, "/") + "/"}
		for _, t := range s[0] {
			svc.tlds = append(svc.tlds, strings.ToLower(t))
		}
		list = append(list, svc)
	}
	if len(list) == 0 {
		return nil, errors.New("empty list")
	}
	return list, nil
}

// serverFor picks the entry with the longest suffix of domain.
func serverFor(svcs []rdapService, domain string) string {
	best, base := 0, ""
	for _, s := range svcs {
		for _, t := range s.tlds {
			if (domain == t || strings.HasSuffix(domain, "."+t)) && len(t) > best {
				best, base = len(t), s.base
			}
		}
	}
	return base
}

func (r *RDAP) query(ctx context.Context, base, domain string) (time.Time, error) {
	req, err := http.NewRequest(http.MethodGet, base+"domain/"+domain, nil)
	if err != nil {
		return time.Time{}, unknownf("The registry's RDAP address is not valid")
	}
	req.Header.Set("Accept", "application/rdap+json")
	host := req.URL.Host
	r.mu.Lock()
	if r.servers == nil {
		r.servers = map[string]map[string]bool{}
	}
	if r.servers[host] == nil {
		r.servers[host] = map[string]bool{}
	}
	r.servers[host][domain] = true
	r.mu.Unlock()
	var doc struct {
		Events []struct {
			Action string `json:"eventAction"`
			Date   string `json:"eventDate"`
		} `json:"events"`
	}
	err = r.getJSON(ctx, "rdap:"+host, req, &doc)
	var status httpStatus
	switch {
	case errors.Is(err, outbound.ErrAirgap):
		return time.Time{}, unknownf("Air-gapped mode is on, so the domain's registry is not asked")
	case errors.As(err, &status) && status == http.StatusNotFound:
		return time.Time{}, errDomainNotFound
	case errors.As(err, &status):
		return time.Time{}, unknownf("The registry's RDAP server answered %d", int(status))
	case errors.Is(err, errNotJSON):
		return time.Time{}, unknownf("The registry's answer is not valid RDAP")
	case err != nil:
		return time.Time{}, unknownf("The registry's RDAP server could not be reached: %s", netcheck.ShortErr(err))
	}
	for _, ev := range doc.Events {
		if !strings.EqualFold(ev.Action, "expiration") {
			continue
		}
		for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
			if t, err := time.Parse(layout, ev.Date); err == nil {
				return t, nil
			}
		}
	}
	return time.Time{}, &domainUnknown{reason: "The registry does not publish this domain's expiry date", final: true}
}

type httpStatus int

func (s httpStatus) Error() string { return fmt.Sprintf("HTTP %d", int(s)) }

var (
	errNotJSON      = errors.New("not JSON")
	errBadRedirect  = errors.New("redirect to a plain-HTTP or local address refused")
	errTooRedirects = errors.New("too many redirects")
)

// checkRedirect follows a registry only to HTTPS on the internet: a
// redirect to plain HTTP or to an address on the person's own network (the
// same test as outbound.IsLocal) is refused.
func (r *RDAP) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errTooRedirects
	}
	if r.insecure {
		return nil
	}
	if req.URL.Scheme != "https" || outbound.IsLocal(req.URL.Hostname()) {
		return errBadRedirect
	}
	return nil
}

func (r *RDAP) httpClient() *http.Client {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.client == nil {
		r.client = &http.Client{Transport: r.Out.Client.Transport, Timeout: r.Out.Client.Timeout, CheckRedirect: r.checkRedirect}
	}
	return r.client
}

// getJSON sends req as the outbound registry would (Do), with RDAP's own
// redirect rule.
func (r *RDAP) getJSON(ctx context.Context, id string, req *http.Request, into any) error {
	if !r.Out.Allowed(true) {
		return outbound.ErrAirgap
	}
	req.Header.Set("User-Agent", "Farranest/1 (uptime)")
	resp, err := r.httpClient().Do(req.WithContext(ctx))
	r.Out.Touch(id)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return httpStatus(resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if json.Unmarshal(body, into) != nil {
		return errNotJSON
	}
	return nil
}

// Destinations lists the bootstrap file and the registries asked so far.
func (r *RDAP) Destinations() []outbound.Destination {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []outbound.Destination
	if r.bootTried {
		out = append(out, outbound.Destination{ID: "rdap:bootstrap", Destination: outbound.Host(r.bootstrapURL()), Purpose: "Find the registry of a domain (domain expiry monitors)", Module: "uptime", Optional: true, Enabled: true, URL: r.bootstrapURL()})
	}
	for host, domains := range r.servers {
		var names []string
		for d := range domains {
			names = append(names, d)
		}
		sort.Strings(names)
		out = append(out, outbound.Destination{ID: "rdap:" + host, Destination: host, Purpose: "Read the expiry date of " + strings.Join(names, ", "), Module: "uptime", Optional: true, Enabled: true, URL: "https://" + host})
	}
	return out
}

func domainExpiresMsg(days int, on string) string {
	switch days {
	case 0:
		return fmt.Sprintf("The domain expires in less than a day, on %s", on)
	case 1:
		return fmt.Sprintf("The domain expires in 1 day, on %s", on)
	}
	return fmt.Sprintf("The domain expires in %d days, on %s", days, on)
}

// Domain checks how long a domain stays registered.
func (c *Checker) Domain(ctx context.Context, cfg Config) Observation {
	if c.RDAP == nil {
		return Observation{Outcome: OutcomeInconclusive, Message: "Domain expiry checks are not available here"}
	}
	// An answer that can't tell waits for the monitor's interval (12 h by
	// default), or at most an hour when asking again may help.
	every := time.Duration(cfg.Interval) * time.Second
	if every <= 0 {
		every = domainMaxAge
	}
	host, err := DomainName(cfg.Target)
	if err != nil {
		return Observation{Outcome: OutcomeInconclusive, Message: "The domain name is not valid", Retry: every}
	}
	now := time.Now()
	exp, err := c.RDAP.Expiry(ctx, registrable(host), now)
	var unk *domainUnknown
	switch {
	case errors.Is(err, errDomainNotFound):
		return Observation{Outcome: OutcomeFail, Message: "The registry has no domain with this name"}
	case errors.As(err, &unk) && unk.final:
		return Observation{Outcome: OutcomeInconclusive, Message: unk.reason, Retry: every}
	case errors.As(err, &unk):
		return Observation{Outcome: OutcomeInconclusive, Message: unk.reason, Retry: min(every, domainRetry)}
	case err != nil:
		return Observation{Outcome: OutcomeInconclusive, Message: netcheck.ShortErr(err), Retry: min(every, domainRetry)}
	}
	return domainObservation(exp, cfg.DomainWarnDays, now)
}

func domainObservation(exp time.Time, warnDays int, now time.Time) Observation {
	if warnDays == 0 {
		warnDays = domainWarnDefault
	}
	o := Observation{DomainExpiresAt: &exp}
	left := exp.Sub(now)
	days := int(left.Hours() / 24)
	on := exp.UTC().Format("2006-01-02")
	switch {
	case left <= 0:
		o.Outcome, o.Message, o.Kind = OutcomeFail, "The domain expired on "+on, KindDomainExpiring
	case days <= max(warnDays, domainFinalDays):
		o.Outcome, o.Message, o.Kind = OutcomeDegraded, domainExpiresMsg(days, on), KindDomainExpiring
		if days <= domainFinalDays {
			o.Stage = stageFinal
		}
	default:
		o.Outcome, o.Message = OutcomeOK, "The domain is registered until "+on
	}
	return o
}
