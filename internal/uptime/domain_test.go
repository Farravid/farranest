package uptime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http/httpproxy"

	"github.com/farravid/farranest/internal/outbound"
)

// fakeRDAP is a registry answering for .com and .test, with the IANA
// bootstrap file on the same server.
type fakeRDAP struct {
	srv        *httptest.Server
	boot, dom  atomic.Int32
	expires    map[string]string // domain → expiration date; missing: 404
	failDomain atomic.Bool
}

func newFakeRDAP(t *testing.T) *fakeRDAP {
	f := &fakeRDAP{expires: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/dns.json":
			f.boot.Add(1)
			fmt.Fprintf(w, `{"version":"1.0","services":[[["com","test"],["%s/rdap/"]],[["uk"],["%s/uk/"]]]}`, f.srv.URL, f.srv.URL)
		case strings.HasPrefix(r.URL.Path, "/rdap/domain/"):
			f.dom.Add(1)
			if f.failDomain.Load() {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			d := strings.TrimPrefix(r.URL.Path, "/rdap/domain/")
			exp, ok := f.expires[d]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/rdap+json")
			events := `{"eventAction":"registration","eventDate":"2001-01-01T00:00:00Z"}`
			if exp != "" {
				events += `,{"eventAction":"expiration","eventDate":"` + exp + `"}`
			}
			fmt.Fprintf(w, `{"objectClassName":"domain","ldhName":%q,"events":[%s]}`, d, events)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeRDAP) client() *RDAP {
	return &RDAP{Out: outbound.NewWithProxy(&httpproxy.Config{}), BootstrapURL: f.srv.URL + "/dns.json"}
}

func TestDomainExpiryFromRDAPEvents(t *testing.T) {
	f := newFakeRDAP(t)
	now := time.Now()
	f.expires["example.com"] = now.Add(200 * 24 * time.Hour).UTC().Format(time.RFC3339)
	f.expires["soon.test"] = now.Add(20*24*time.Hour + time.Hour).UTC().Format(time.RFC3339)
	f.expires["final.test"] = now.Add(5*24*time.Hour + time.Hour).UTC().Format(time.RFC3339)
	f.expires["gone.test"] = now.Add(-24 * time.Hour).UTC().Format(time.RFC3339)
	c := &Checker{RDAP: f.client()}

	cases := []struct {
		target  string
		warn    int
		outcome Outcome
		stage   string
		msg     string
	}{
		{"https://www.example.com/login", 30, OutcomeOK, "", "The domain is registered until "},
		{"soon.test", 30, OutcomeDegraded, "", "The domain expires in 20 days, on "},
		{"soon.test", 14, OutcomeOK, "", "The domain is registered until "},
		{"final.test", 30, OutcomeDegraded, stageFinal, "The domain expires in 5 days, on "},
		// The second notice at 7 days holds even when the first is set closer.
		{"final.test", 3, OutcomeDegraded, stageFinal, "The domain expires in 5 days"},
		{"gone.test", 30, OutcomeFail, "", "The domain expired on "},
	}
	for _, tc := range cases {
		o := c.Domain(context.Background(), Config{Type: "domain", Target: tc.target, DomainWarnDays: tc.warn})
		if o.Outcome != tc.outcome || o.Stage != tc.stage || !strings.HasPrefix(o.Message, tc.msg) {
			t.Errorf("%s warn %d: got %s %q %q", tc.target, tc.warn, o.Outcome, o.Stage, o.Message)
		}
		if o.DomainExpiresAt == nil {
			t.Errorf("%s: no expiry date", tc.target)
		}
	}
}

func TestDomainWithoutRDAPIsUnknown(t *testing.T) {
	f := newFakeRDAP(t)
	c := &Checker{RDAP: f.client()}
	o := c.Domain(context.Background(), Config{Type: "domain", Target: "example.es"})
	if o.Outcome != OutcomeInconclusive || o.Message != "The .es registry has no RDAP service, so the expiry date can't be read" {
		t.Fatalf("got %s %q", o.Outcome, o.Message)
	}
	if o.status() != StatusUnknown {
		t.Fatalf("status %s, want unknown", o.status())
	}
}

func TestDomainNoExpiryEventIsUnknown(t *testing.T) {
	f := newFakeRDAP(t)
	f.expires["example.com"] = ""
	o := (&Checker{RDAP: f.client()}).Domain(context.Background(), Config{Type: "domain", Target: "example.com"})
	if o.Outcome != OutcomeInconclusive || !strings.Contains(o.Message, "does not publish") {
		t.Fatalf("got %s %q", o.Outcome, o.Message)
	}
}

func TestDomainNotRegisteredIsDown(t *testing.T) {
	f := newFakeRDAP(t)
	o := (&Checker{RDAP: f.client()}).Domain(context.Background(), Config{Type: "domain", Target: "free.test"})
	if o.Outcome != OutcomeFail {
		t.Fatalf("got %s %q", o.Outcome, o.Message)
	}
}

func TestRDAPAsksAtMostEvery12Hours(t *testing.T) {
	f := newFakeRDAP(t)
	f.expires["example.com"] = "2031-03-04T05:06:07Z"
	r := f.client()
	now := time.Now()
	for _, at := range []time.Duration{0, time.Minute, 11 * time.Hour} {
		exp, err := r.Expiry(context.Background(), "example.com", now.Add(at))
		if err != nil || exp.Format(time.RFC3339) != "2031-03-04T05:06:07Z" {
			t.Fatalf("at %s: %v %v", at, exp, err)
		}
	}
	if f.dom.Load() != 1 || f.boot.Load() != 1 {
		t.Fatalf("domain asked %d times, bootstrap %d; want 1 and 1", f.dom.Load(), f.boot.Load())
	}
	r.Expiry(context.Background(), "example.com", now.Add(12*time.Hour+time.Second))
	if f.dom.Load() != 2 || f.boot.Load() != 1 {
		t.Fatalf("after 12 h: domain asked %d times, bootstrap %d; want 2 and 1", f.dom.Load(), f.boot.Load())
	}
}

func TestRDAPFailureRetriesAfterAnHour(t *testing.T) {
	f := newFakeRDAP(t)
	f.expires["example.com"] = "2031-03-04T05:06:07Z"
	f.failDomain.Store(true)
	r := f.client()
	now := time.Now()
	c := &Checker{RDAP: r}
	o := c.Domain(context.Background(), Config{Type: "domain", Target: "example.com"})
	if o.Outcome != OutcomeInconclusive || o.Message != "The registry's RDAP server answered 429" {
		t.Fatalf("got %s %q", o.Outcome, o.Message)
	}
	f.failDomain.Store(false)
	if _, err := r.Expiry(context.Background(), "example.com", now.Add(30*time.Minute)); err == nil {
		t.Fatal("a failure must be kept for an hour, not retried at once")
	}
	if _, err := r.Expiry(context.Background(), "example.com", now.Add(61*time.Minute)); err != nil {
		t.Fatalf("after an hour: %v", err)
	}
	if f.dom.Load() != 2 {
		t.Fatalf("domain asked %d times, want 2", f.dom.Load())
	}
}

func TestRDAPAirgapIsUnknown(t *testing.T) {
	f := newFakeRDAP(t)
	r := f.client()
	r.Out.SetAirgap(true)
	o := (&Checker{RDAP: r}).Domain(context.Background(), Config{Type: "domain", Target: "example.com"})
	if o.Outcome != OutcomeInconclusive || !strings.Contains(o.Message, "Airgap") {
		t.Fatalf("got %s %q", o.Outcome, o.Message)
	}
	if f.boot.Load() != 0 {
		t.Fatal("airgap must not reach IANA")
	}
}

func TestRDAPDestinationsListServersAsked(t *testing.T) {
	f := newFakeRDAP(t)
	f.expires["example.com"] = "2031-03-04T05:06:07Z"
	r := f.client()
	if len(r.Destinations()) != 0 {
		t.Fatal("nothing asked yet, nothing listed")
	}
	r.Expiry(context.Background(), "example.com", time.Now())
	ds := r.Destinations()
	if len(ds) != 2 || !ds[0].Optional || !strings.Contains(ds[1].Purpose, "example.com") {
		t.Fatalf("got %+v", ds)
	}
}

func TestRegistrable(t *testing.T) {
	for in, want := range map[string]string{
		"www.example.com":     "example.com",
		"example.com":         "example.com",
		"a.b.example.co.uk":   "example.co.uk",
		"someone.github.io":   "github.io",
		"photos.example.test": "example.test",
	} {
		if got := registrable(in); got != want {
			t.Errorf("registrable(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestDomainNameValidation(t *testing.T) {
	for in, want := range map[string]string{
		"Example.COM.":                  "example.com",
		"https://www.example.com:8443/": "www.example.com",
		"bücher.example":                "xn--bcher-kva.example",
	} {
		if got, err := DomainName(in); err != nil || got != want {
			t.Errorf("DomainName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "localhost", "has space.com"} {
		if _, err := DomainName(in); err == nil {
			t.Errorf("DomainName(%q) accepted", in)
		}
	}
	cfg := Config{Name: "d", Type: "domain", Target: "example.com"}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil || cfg.DomainWarnDays != 30 || cfg.Interval != 43200 {
		t.Fatalf("defaults: %v warn %d interval %d", err, cfg.DomainWarnDays, cfg.Interval)
	}
}

// The first warning goes out when the domain enters the window, the second
// at 7 days, and nothing in between or after.
func TestDomainNoticesAtWarningAndAtSevenDays(t *testing.T) {
	p := Policy{Retries: 1, Interval: 12 * time.Hour, Notify: true}
	exp := time.Date(2030, 6, 30, 0, 0, 0, 0, time.UTC)
	s := NewState()
	var notices []string
	for _, daysLeft := range []int{60, 40, 30, 20, 10, 8, 7, 6, 3} {
		now := exp.Add(-time.Duration(daysLeft) * 24 * time.Hour)
		o := domainObservation(exp, 30, now)
		o.At = now
		var eff []Effect
		s, eff, _ = Step(s, o, p, Env{})
		for _, e := range eff {
			if e.Kind == EffectNotify {
				notices = append(notices, fmt.Sprintf("%d:%s", daysLeft, e.Notify))
			}
		}
	}
	if got := strings.Join(notices, " "); got != "30:degraded 7:degraded" {
		t.Fatalf("notices %q", got)
	}
	// Renewed: one recovery notice; the stage starts over for next year.
	now := exp.Add(-24 * time.Hour)
	o := domainObservation(exp.AddDate(1, 0, 0), 30, now)
	o.At = now
	s, eff, _ := Step(s, o, p, Env{})
	if len(eff) != 2 || eff[1].Notify != NotifyRecovered || s.Stage != "" {
		t.Fatalf("renewal: %+v stage %q", eff, s.Stage)
	}
}

// A domain first seen already 5 days from expiry gets one notice, not two.
func TestDomainFirstSeenInsideFinalWeek(t *testing.T) {
	p := Policy{Retries: 1, Interval: 12 * time.Hour, Notify: true}
	exp := time.Date(2030, 6, 30, 0, 0, 0, 0, time.UTC)
	s := NewState()
	n := 0
	for _, daysLeft := range []int{5, 4, 3} {
		now := exp.Add(-time.Duration(daysLeft) * 24 * time.Hour)
		o := domainObservation(exp, 30, now)
		o.At = now
		var eff []Effect
		s, eff, _ = Step(s, o, p, Env{})
		for _, e := range eff {
			if e.Kind == EffectNotify {
				n++
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d notices, want 1", n)
	}
}
