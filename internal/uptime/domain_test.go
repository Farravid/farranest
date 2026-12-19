package uptime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http/httpproxy"

	"github.com/farravid/farranest/internal/events"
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
	return &RDAP{Out: outbound.NewWithProxy(&httpproxy.Config{}), BootstrapURL: f.srv.URL + "/dns.json", insecure: true}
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
	// It waits for the monitor's interval, not the 20 s retry interval.
	if o.Retry != domainMaxAge {
		t.Fatalf("retry in %s, want 12 h", o.Retry)
	}
	o = c.Domain(context.Background(), Config{Type: "domain", Target: "example.es", Interval: 3600})
	if o.Retry != time.Hour {
		t.Fatalf("retry in %s, want the interval", o.Retry)
	}
	_, _, next := Step(NewState(), o, Policy{Retries: 3, Interval: time.Hour, RetryInterval: 20 * time.Second}, Env{})
	if next != time.Hour {
		t.Fatalf("next check in %s", next)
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
	c := &Checker{RDAP: f.client()}
	o := c.Domain(context.Background(), Config{Type: "domain", Target: "free.test"})
	if o.Outcome != OutcomeFail {
		t.Fatalf("got %s %q", o.Outcome, o.Message)
	}
	// The retries that confirm it ask the registry again: a 404 for a moment
	// must not turn into "Domain lost" from the cache.
	f.expires["free.test"] = "2031-03-04T05:06:07Z"
	if o := c.Domain(context.Background(), Config{Type: "domain", Target: "free.test"}); o.Outcome != OutcomeOK || f.dom.Load() != 2 {
		t.Fatalf("retry: %s %q, asked %d times", o.Outcome, o.Message, f.dom.Load())
	}
}

func TestRDAPCancelledCheckIsNotCached(t *testing.T) {
	f := newFakeRDAP(t)
	f.expires["example.com"] = "2031-03-04T05:06:07Z"
	r := f.client()
	r.Expiry(context.Background(), "x.com", time.Now()) // load the bootstrap file
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Expiry(ctx, "example.com", time.Now()); err == nil {
		t.Fatal("a cancelled check got an answer")
	}
	if _, err := r.Expiry(context.Background(), "example.com", time.Now()); err != nil {
		t.Fatalf("the cancelled check was cached: %v", err)
	}
}

// Checks of one domain share one request, and no lock is held while it is
// on the network.
func TestRDAPSharesRequestsWithoutBlocking(t *testing.T) {
	release := make(chan struct{})
	var asked atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dns.json" {
			fmt.Fprintf(w, `{"services":[[["com"],["%s/"]]]}`, srv.URL)
			return
		}
		asked.Add(1)
		<-release
		fmt.Fprint(w, `{"events":[{"eventAction":"expiration","eventDate":"2031-03-04T05:06:07Z"}]}`)
	}))
	t.Cleanup(srv.Close)
	r := &RDAP{Out: outbound.NewWithProxy(&httpproxy.Config{}), BootstrapURL: srv.URL + "/dns.json", insecure: true}
	done := make(chan error, 5)
	for range 5 {
		go func() {
			_, err := r.Expiry(context.Background(), "example.com", time.Now())
			done <- err
		}()
	}
	for asked.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	listed := make(chan struct{})
	go func() { r.Destinations(); close(listed) }()
	select {
	case <-listed:
	case <-time.After(2 * time.Second):
		t.Fatal("Destinations waited for a request on the network")
	}
	close(release)
	for range 5 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if asked.Load() != 1 {
		t.Fatalf("asked %d times, want 1", asked.Load())
	}
}

// A registry may only redirect to HTTPS on the internet.
func TestRDAPRedirectsStayOnPublicHTTPS(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dns.json":
			fmt.Fprintf(w, `{"services":[[["com"],["http://plain.example/","%s/"]],[["net"],["http://only-plain.example/"]]]}`, srv.URL)
		case "/domain/lan.com":
			http.Redirect(w, r, "https://192.168.1.10/domain/lan.com", http.StatusFound)
		case "/domain/plain.com":
			http.Redirect(w, r, "http://rdap.example.net/domain/plain.com", http.StatusFound)
		default:
			fmt.Fprint(w, `{"events":[{"eventAction":"expiration","eventDate":"2031-03-04T05:06:07Z"}]}`)
		}
	}))
	t.Cleanup(srv.Close)
	out := outbound.NewWithProxy(&httpproxy.Config{})
	out.Client.Transport.(*http.Transport).TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig
	r := &RDAP{Out: out, BootstrapURL: srv.URL + "/dns.json"}
	if _, err := r.Expiry(context.Background(), "ok.com", time.Now()); err != nil {
		t.Fatalf("https registry: %v", err)
	}
	for _, d := range []string{"lan.com", "plain.com"} {
		_, err := r.Expiry(context.Background(), d, time.Now())
		var unk *domainUnknown
		if !errors.As(err, &unk) || unk.final || !strings.Contains(unk.reason, "could not be reached") {
			t.Fatalf("%s: %v", d, err)
		}
	}
	// A TLD whose registry only offers plain HTTP has no usable RDAP.
	if _, err := r.Expiry(context.Background(), "example.net", time.Now()); err == nil || !strings.Contains(err.Error(), "no RDAP service") {
		t.Fatalf("plain-HTTP registry: %v", err)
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
	if o.Outcome != OutcomeInconclusive || o.Message != "The registry's RDAP server answered 429" || o.Retry != time.Hour {
		t.Fatalf("got %s %q retry %s", o.Outcome, o.Message, o.Retry)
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
	if o.Outcome != OutcomeInconclusive || !strings.Contains(o.Message, "Air-gapped") {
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
		"www.example.com":      "example.com",
		"example.com":          "example.com",
		"a.b.example.co.uk":    "example.co.uk",
		"someone.github.io":    "github.io",
		"a.cdn.cloudflare.net": "cloudflare.net",
		"x.eu.ngrok.io":        "ngrok.io",
		"foo.s3.amazonaws.com": "amazonaws.com",
		"photos.example.test":  "example.test",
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
	for _, in := range []string{"", "localhost", "has space.com", "192.0.2.1", "https://192.0.2.1/", "a..example.com", ".example.com", "[2001:db8::1]"} {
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

// Crossing 7 days inside a maintenance window, or while a parent is down, is
// told once the silence ends instead of being lost.
func TestDomainFinalNoticeOwedAfterSilence(t *testing.T) {
	p := Policy{Retries: 1, Interval: 12 * time.Hour, Notify: true}
	exp := time.Date(2030, 6, 30, 0, 0, 0, 0, time.UTC)
	type step struct {
		days int
		env  Env
	}
	maint, parent := Env{InMaintenance: true}, Env{DownParent: 9}
	for name, c := range map[string]struct {
		steps []step
		want  string
	}{
		// Warned at 20 days; the 7-day mark passes inside the window.
		"maintenance": {[]step{{20, Env{}}, {6, maint}, {5, maint}, {4, Env{}}, {3, Env{}}}, "20:degraded 4:degraded"},
		// Went bad while its parent was down: one notice when the parent is back.
		"parent down": {[]step{{20, parent}, {6, parent}, {5, parent}, {4, Env{}}, {3, Env{}}}, "4:degraded"},
	} {
		s := NewState()
		var notices []string
		for _, step := range c.steps {
			now := exp.Add(-time.Duration(step.days) * 24 * time.Hour)
			o := domainObservation(exp, 30, now)
			o.At = now
			var eff []Effect
			s, eff, _ = Step(s, o, p, step.env)
			for _, e := range eff {
				if e.Kind == EffectNotify {
					notices = append(notices, fmt.Sprintf("%d:%s", step.days, e.Notify))
				}
			}
		}
		if got := strings.Join(notices, " "); got != c.want {
			t.Errorf("%s: notices %q", name, got)
		}
	}
}

// The stage and expiry date survive a restart, so a restart does not repeat
// the 7-day notice; changing the warning starts over without "renewed".
func TestDomainStateSurvivesRestartAndWarningChange(t *testing.T) {
	te := newTestEngine(t)
	ctx := context.Background()
	v, err := te.Create(ctx, Config{Name: "example.com", Type: "domain", Target: "example.com", Retries: 1, Notify: true})
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(5 * 24 * time.Hour)
	o := domainObservation(exp, 30, time.Now())
	te.Apply(v.ID, o)

	e2 := &Engine{DB: te.DB, Hub: events.NewHub(), Notifier: te.sent, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), PublicURL: func() string { return "" }}
	cctx, cancel := context.WithCancel(ctx)
	if err := e2.Start(cctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	r := e2.mons[v.ID]
	if r.state.Stage != stageFinal || r.state.DomainExpires == nil || !r.state.DomainExpires.Equal(exp) || r.state.Status != StatusDegraded {
		t.Fatalf("reloaded state: %+v", r.state)
	}
	before := len(te.sent.about(v.ID))
	e2.Apply(v.ID, domainObservation(exp, 30, time.Now()))
	if len(te.sent.about(v.ID)) != before {
		t.Fatal("a restart repeated the 7-day notice")
	}

	cfg, _, _ := e2.Snapshot(v.ID)
	cfg.DomainWarnDays = 3
	if _, err := e2.Update(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	e2.Apply(v.ID, domainObservation(exp.Add(30*24*time.Hour), 3, time.Now()))
	for _, n := range te.sent.about(v.ID)[before:] {
		if n.Kind == string(NotifyRecovered) {
			t.Fatalf("changing the warning sent %q", n.Title)
		}
	}
}
