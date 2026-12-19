package newversion

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		current, latest string
		want            bool
	}{
		{"0.1.0", "v0.2.0", true},
		{"0.1.0", "v0.1.0", false},
		{"0.2.0", "v0.1.9", false},
		{"0.1.0-dev", "v0.1.0", true},      // the release of what is running
		{"0.1.0-dev", "v0.1.0-rc.1", true}, // semver orders prerelease names alphabetically
		{"0.1.0-rc.1", "v0.1.0-rc.2", true},
		{"0.1.0-rc.2", "v0.1.0-rc.10", true},
		{"0.1.0", "v0.1.0-rc.1", false},
		{"0.9.0", "v0.10.0", true},
		{"0.1.0", "v1.0.0", true},
		{"dev", "v0.1.0", false}, // unknown running version: say nothing
		{"0.1.0", "latest", false},
		{"0.1.0", "", false},
	} {
		if got := Newer(c.current, c.latest); got != c.want {
			t.Errorf("Newer(%q, %q) = %v, want %v", c.current, c.latest, got, c.want)
		}
	}
}

type fake struct {
	srv  *httptest.Server
	hits atomic.Int32
}

func newFake(t *testing.T, status int, body string) *fake {
	f := &fake{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("the request must carry no credentials")
		}
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func checker(f *fake, current string, enabled, airgap, demo bool) *Checker {
	return &Checker{
		Current: current, URL: f.srv.URL, Client: f.srv.Client(), Demo: demo,
		Enabled: func() bool { return enabled }, Airgapped: func() bool { return airgap },
	}
}

const release = `{"tag_name":"v0.2.0","html_url":"https://github.com/Farravid/farranest/releases/tag/v0.2.0","prerelease":false}`

func TestCheckReportsNewerRelease(t *testing.T) {
	f := newFake(t, 200, release)
	c := checker(f, "0.1.0-dev", true, false, false)
	if err := c.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := c.Status()
	if !s.Enabled || !s.Newer || s.Latest != "0.2.0" || s.URL != "https://github.com/Farravid/farranest/releases/tag/v0.2.0" {
		t.Errorf("status = %+v", s)
	}
}

func TestCheckSameVersionIsQuiet(t *testing.T) {
	f := newFake(t, 200, release)
	c := checker(f, "0.2.0", true, false, false)
	c.Check(context.Background())
	if s := c.Status(); s.Newer {
		t.Errorf("status = %+v", s)
	}
}

func TestOffMakesNoRequest(t *testing.T) {
	f := newFake(t, 200, release)
	c := checker(f, "0.1.0", false, false, false)
	c.Check(context.Background())
	if f.hits.Load() != 0 || c.Status().Newer || c.Status().Enabled {
		t.Errorf("hits=%d status=%+v", f.hits.Load(), c.Status())
	}
}

func TestAirgapAndDemoMakeNoRequest(t *testing.T) {
	for name, c := range map[string]func(*fake) *Checker{
		"airgap": func(f *fake) *Checker { return checker(f, "0.1.0", true, true, false) },
		"demo":   func(f *fake) *Checker { return checker(f, "0.1.0", true, false, true) },
	} {
		f := newFake(t, 200, release)
		ck := c(f)
		ck.Check(context.Background())
		if f.hits.Load() != 0 || ck.Status().Newer {
			t.Errorf("%s: hits=%d status=%+v", name, f.hits.Load(), ck.Status())
		}
	}
}

func TestFailureKeepsLastKnownAndReturnsError(t *testing.T) {
	f := newFake(t, 200, release)
	c := checker(f, "0.1.0", true, false, false)
	c.Check(context.Background())
	f.srv.Close() // network gone
	if err := c.Check(context.Background()); err == nil {
		t.Error("expected an error to log")
	}
	if !c.Status().Newer {
		t.Error("a failed check must not erase the last answer")
	}
}

func TestNoReleasesYet(t *testing.T) {
	f := newFake(t, 404, `{"message":"Not Found"}`)
	c := checker(f, "0.1.0-dev", true, false, false)
	if err := c.Check(context.Background()); err != nil {
		t.Errorf("404 means no release yet, not a failure: %v", err)
	}
	if c.Status().Newer {
		t.Error("newer without a release")
	}
}

func TestTurningOffClearsNotice(t *testing.T) {
	f := newFake(t, 200, release)
	on := true
	c := checker(f, "0.1.0", true, false, false)
	c.Enabled = func() bool { return on }
	c.Check(context.Background())
	on = false
	if c.Status().Newer {
		t.Error("notice still shown after turning the check off")
	}
}
