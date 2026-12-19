// Package newversion looks for a newer Farranest release on GitHub. It is off
// until the person turns it on, asks at most once a day, sends nothing but the
// request and does nothing in airgap or demo mode.
package newversion

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LatestURL is GitHub's «latest release» endpoint (never a prerelease).
const LatestURL = "https://api.github.com/repos/Farravid/farranest/releases/latest"

const interval = 24 * time.Hour

type Status struct {
	Enabled bool   `json:"enabled"`
	Newer   bool   `json:"newer"`
	Latest  string `json:"latest,omitempty"`
	URL     string `json:"url,omitempty"`
}

type Checker struct {
	Current   string
	URL       string
	Client    *http.Client
	Enabled   func() bool
	Airgapped func() bool
	Demo      bool

	mu      sync.Mutex
	latest  string
	notes   string
	checked time.Time
}

func (c *Checker) active() bool { return !c.Demo && c.Enabled() && !c.Airgapped() }

// Check asks GitHub once. A repository without releases (404) is not an error.
func (c *Checker) Check(ctx context.Context) error {
	if !c.active() {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, "GET", c.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "farranest")
	resp, err := c.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	c.mu.Lock()
	c.checked = time.Now()
	c.mu.Unlock()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("releases: %s", resp.Status)
	}
	var r struct {
		Tag string `json:"tag_name"`
		URL string `json:"html_url"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&r); err != nil {
		return err
	}
	c.mu.Lock()
	c.latest, c.notes = strings.TrimPrefix(r.Tag, "v"), r.URL
	c.mu.Unlock()
	return nil
}

// Status is what the web shows; empty while the check is off or cut.
func (c *Checker) Status() Status {
	if !c.active() {
		return Status{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return Status{Enabled: true, Newer: Newer(c.Current, c.latest), Latest: c.latest, URL: c.notes}
}

// Run checks when due (once a day, as soon as the person turns it on) until ctx ends.
func (c *Checker) Run(ctx context.Context, logf func(msg string, err error)) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		c.mu.Lock()
		due := time.Since(c.checked) >= interval
		c.mu.Unlock()
		if due && c.active() {
			if err := c.Check(ctx); err != nil {
				logf("version check failed", err)
				c.mu.Lock()
				c.checked = time.Now() // try again tomorrow, not every minute
				c.mu.Unlock()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type semver struct {
	nums [3]int
	pre  []string
}

func parse(s string) (semver, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	core, pre, _ := strings.Cut(s, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return semver{}, false
	}
	var v semver
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return semver{}, false
		}
		v.nums[i] = n
	}
	if pre != "" {
		v.pre = strings.Split(pre, ".")
	}
	return v, true
}

// Newer reports whether latest is a higher semver than current. A prerelease
// (0.1.0-dev) is lower than its release; anything unparsable is never newer.
func Newer(current, latest string) bool {
	a, ok1 := parse(current)
	b, ok2 := parse(latest)
	if !ok1 || !ok2 {
		return false
	}
	for i := range a.nums {
		if a.nums[i] != b.nums[i] {
			return b.nums[i] > a.nums[i]
		}
	}
	if len(a.pre) == 0 || len(b.pre) == 0 {
		return len(a.pre) > 0 && len(b.pre) == 0
	}
	for i := 0; i < len(a.pre) && i < len(b.pre); i++ {
		x, y := a.pre[i], b.pre[i]
		if x == y {
			continue
		}
		xn, xe := strconv.Atoi(x)
		yn, ye := strconv.Atoi(y)
		switch {
		case xe == nil && ye == nil:
			return yn > xn
		case xe == nil:
			return false // numbers sort below names
		case ye == nil:
			return true
		}
		return y > x
	}
	return len(b.pre) > len(a.pre)
}
