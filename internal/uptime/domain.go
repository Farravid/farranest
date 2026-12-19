package uptime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"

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
// go through the outbound registry: listed on the Outbound connections page,
// sent through the configured proxy and cut by airgap mode.
type RDAP struct {
	Out          *outbound.Registry
	BootstrapURL string // empty: IANABootstrapURL

	mu        sync.Mutex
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
// ASCII hostname to look up.
func DomainName(target string) (string, error) {
	h := strings.TrimSpace(target)
	if u, err := url.Parse(h); err == nil && u.Host != "" {
		h = u.Hostname()
	}
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	h, err := idna.Lookup.ToASCII(h)
	if err != nil || !strings.Contains(h, ".") || strings.ContainsAny(h, " /:") {
		return "", errors.New("invalid_domain")
	}
	return h, nil
}

// registrable is the name the registry knows: example.com for
// www.example.com. A privately managed suffix (github.io) is itself a
// registered domain, and that one is what expires.
func registrable(host string) string {
	if suffix, icann := publicsuffix.PublicSuffix(host); !icann && strings.Contains(suffix, ".") {
		return suffix
	}
	if d, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return d
	}
	return host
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
	defer r.mu.Unlock()
	if a, ok := r.answers[domain]; ok && now.Sub(a.at) < a.maxAge() {
		return a.expires, a.err
	}
	exp, err := r.lookupLocked(ctx, domain, now)
	if r.answers == nil {
		r.answers = map[string]rdapAnswer{}
	}
	r.answers[domain] = rdapAnswer{expires: exp, err: err, at: now}
	return exp, err
}

func (r *RDAP) lookupLocked(ctx context.Context, domain string, now time.Time) (time.Time, error) {
	if err := r.loadBootstrapLocked(ctx, now); err != nil {
		return time.Time{}, err
	}
	base := r.serverLocked(domain)
	if base == "" {
		tld := domain[strings.LastIndex(domain, ".")+1:]
		return time.Time{}, &domainUnknown{reason: fmt.Sprintf("The .%s registry has no RDAP service, so the expiry date can't be read", tld), final: true}
	}
	return r.queryLocked(ctx, base, domain)
}

// maxAge: what the registry said holds for 12 h, also "no such domain" or
// "no date". A registry that could not be asked is tried again in an hour,
// so a monitor retrying every few seconds never hammers it.
func (a rdapAnswer) maxAge() time.Duration {
	var unk *domainUnknown
	if errors.As(a.err, &unk) && !unk.final {
		return domainRetry
	}
	return domainMaxAge
}

func (r *RDAP) loadBootstrapLocked(ctx context.Context, now time.Time) error {
	if r.services != nil && now.Sub(r.bootAt) < bootstrapMaxAge {
		return nil
	}
	r.bootTried = true
	req, _ := http.NewRequest(http.MethodGet, r.bootstrapURL(), nil)
	req.Header.Set("Accept", "application/json")
	var doc struct {
		Services [][][]string `json:"services"`
	}
	err := r.getJSON(ctx, "rdap:bootstrap", req, &doc)
	if err == nil && len(doc.Services) == 0 {
		err = errors.New("empty list")
	}
	if err != nil {
		if r.services != nil {
			return nil // a stale list still names the right servers
		}
		if errors.Is(err, outbound.ErrAirgap) {
			return unknownf("Airgap mode is on, so the domain's registry is not asked")
		}
		return unknownf("The list of RDAP servers (IANA) could not be read: %s", shortErr(err))
	}
	r.services = r.services[:0]
	for _, s := range doc.Services {
		if len(s) != 2 || len(s[1]) == 0 {
			continue
		}
		base := s[1][0]
		for _, u := range s[1] {
			if strings.HasPrefix(u, "https://") {
				base = u
				break
			}
		}
		svc := rdapService{base: strings.TrimRight(base, "/") + "/"}
		for _, t := range s[0] {
			svc.tlds = append(svc.tlds, strings.ToLower(t))
		}
		r.services = append(r.services, svc)
	}
	r.bootAt = now
	return nil
}

// serverLocked picks the entry with the longest suffix of domain.
func (r *RDAP) serverLocked(domain string) string {
	best, base := 0, ""
	for _, s := range r.services {
		for _, t := range s.tlds {
			if (domain == t || strings.HasSuffix(domain, "."+t)) && len(t) > best {
				best, base = len(t), s.base
			}
		}
	}
	return base
}

func (r *RDAP) queryLocked(ctx context.Context, base, domain string) (time.Time, error) {
	req, err := http.NewRequest(http.MethodGet, base+"domain/"+domain, nil)
	if err != nil {
		return time.Time{}, unknownf("The registry's RDAP address is not valid")
	}
	req.Header.Set("Accept", "application/rdap+json")
	host := req.URL.Host
	if r.servers == nil {
		r.servers = map[string]map[string]bool{}
	}
	if r.servers[host] == nil {
		r.servers[host] = map[string]bool{}
	}
	r.servers[host][domain] = true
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
		return time.Time{}, unknownf("Airgap mode is on, so the domain's registry is not asked")
	case errors.As(err, &status) && status == http.StatusNotFound:
		return time.Time{}, errDomainNotFound
	case errors.As(err, &status):
		return time.Time{}, unknownf("The registry's RDAP server answered %d", int(status))
	case errors.Is(err, errNotJSON):
		return time.Time{}, unknownf("The registry's answer is not valid RDAP")
	case err != nil:
		return time.Time{}, unknownf("The registry's RDAP server could not be reached: %s", shortErr(err))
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

var errNotJSON = errors.New("not JSON")

func (r *RDAP) getJSON(ctx context.Context, id string, req *http.Request, into any) error {
	req.Header.Set("User-Agent", "Farranest/1 (uptime)")
	resp, err := r.Out.Do(ctx, id, true, req)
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
	host, err := DomainName(cfg.Target)
	if err != nil {
		return Observation{Outcome: OutcomeInconclusive, Message: "The domain name is not valid"}
	}
	now := time.Now()
	exp, err := c.RDAP.Expiry(ctx, registrable(host), now)
	var unk *domainUnknown
	switch {
	case errors.Is(err, errDomainNotFound):
		return Observation{Outcome: OutcomeFail, Message: "The registry has no domain with this name"}
	case errors.As(err, &unk):
		return Observation{Outcome: OutcomeInconclusive, Message: unk.reason}
	case err != nil:
		return Observation{Outcome: OutcomeInconclusive, Message: shortErr(err)}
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
