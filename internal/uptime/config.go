package uptime

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var Types = []string{"http", "tcp", "ping", "dns", "docker", "tls", "domain", "push", "machine", "threshold", "smart", "job", "units", "proxies", "pve"}

// System monitors (machine reachability, thresholds, disk health) are created
// and owned by Farranest itself; the API hides them from /monitors unless asked
// (?all=1).
func systemType(t string) bool {
	return t == "machine" || t == "threshold" || t == "smart" || t == "job" || t == "units" || t == "proxies" || t == "pve"
}

// Config is a monitor's configuration, stored as JSON and sent as-is to the UI.
type Config struct {
	ID             int64  `json:"id"`
	Name           string `json:"name"`
	Type           string `json:"type"`
	Target         string `json:"target"`
	Interval       int    `json:"interval"`      // seconds
	Timeout        int    `json:"timeout"`       // seconds
	Retries        int    `json:"retries"`       // consecutive failures before alerting
	Grace          int    `json:"grace"`         // push only: seconds after the interval before a missing signal counts as a failure
	RetryInterval  int    `json:"retryInterval"` // seconds, doubled on each retry
	ExpectedStatus string `json:"expectedStatus"`
	DegradedCodes  []int  `json:"degradedCodes"`
	Keyword        string `json:"keyword,omitempty"`
	KeywordMode    string `json:"keywordMode,omitempty"` // present | absent
	JSONPath       string `json:"jsonPath,omitempty"`
	JSONExpected   string `json:"jsonExpected,omitempty"`
	DNSRecordType  string `json:"dnsRecordType,omitempty"`
	DNSServer      string `json:"dnsServer,omitempty"`
	DNSExpected    string `json:"dnsExpected,omitempty"`
	TLSWarnDays    int    `json:"tlsWarnDays,omitempty"`
	DomainWarnDays int    `json:"domainWarnDays,omitempty"` // domain: first notice this many days before the registration ends (a second one goes out at 7)
	IgnoreTLS      bool   `json:"ignoreTls"`
	AllowLoginPage bool   `json:"allowLoginPage"` // the expected answer is a login page (don't treat it as a proxy wall)
	// HTTP request. Empty Method is GET. AuthSecret (basic password or bearer
	// token) and the values of Secret headers are stored sealed: see request.go.
	Method     string       `json:"method,omitempty"`
	Headers    []HTTPHeader `json:"headers,omitempty"`
	Body       string       `json:"body,omitempty"`
	Auth       string       `json:"auth,omitempty"` // "" | basic | bearer
	AuthUser   string       `json:"authUser,omitempty"`
	AuthSecret string       `json:"authSecret,omitempty"`
	ParentIDs  []int64      `json:"parentIds"`
	ServiceID  *int64       `json:"serviceId"`
	Paused     bool         `json:"paused"`
	Notify     bool         `json:"notify"`
	Tags       []string     `json:"tags"`
	// Group is the heading the monitor goes under in the list; empty, that of
	// its service or its compose project.
	Group string `json:"group,omitempty"`
	// Phase 2. MachineID ties a monitor to a machine: the machine itself
	// ("machine"), one of its thresholds, one of its disks ("smart", Target
	// is the disk id), one of its backup or update jobs ("job", Target is
	// the job's id) or a container on a remote agent.
	MachineID int64   `json:"machineId,omitempty"`
	Metric    string  `json:"metric,omitempty"`   // threshold: cpu, mem, swap, disk, cpuTemp, gpuTemp, gpuMem
	Above     float64 `json:"above,omitempty"`    // threshold: alert when the window average is above this
	Window    int     `json:"window,omitempty"`   // threshold: minutes averaged
	Severity  string  `json:"severity,omitempty"` // threshold: warning (degraded) | critical (down)
	System    bool    `json:"system,omitempty"`
	// Phase 8: an archived monitor is kept (with its history) but is never
	// checked, never alerts and is left out of lists and summaries.
	ArchivedAt *time.Time `json:"archivedAt"`
}

func (c Config) IsSystem() bool { return c.System || systemType(c.Type) }

// Inactive: paused or archived, so it isn't checked.
func (c Config) Inactive() bool { return c.Paused || c.ArchivedAt != nil }

func (c *Config) ApplyDefaults() {
	if c.Interval == 0 {
		c.Interval = 60
		if c.Type == "domain" {
			c.Interval = 43200 // the registry is asked at most every 12 h anyway
		}
	}
	if c.Timeout == 0 {
		c.Timeout = 10
	}
	if c.Retries == 0 {
		c.Retries = 3
	}
	if c.RetryInterval == 0 {
		c.RetryInterval = 20
	}
	if c.Type == "push" && c.Grace == 0 {
		c.Grace = 300
	}
	if c.ExpectedStatus == "" {
		c.ExpectedStatus = "200-299"
	}
	if c.DegradedCodes == nil {
		c.DegradedCodes = []int{429, 503}
	}
	if c.KeywordMode == "" && c.Keyword != "" {
		c.KeywordMode = "present"
	}
	if c.Type == "dns" && c.DNSRecordType == "" {
		c.DNSRecordType = "A"
	}
	if c.TLSWarnDays == 0 && (c.Type == "tls" || c.Type == "http") {
		c.TLSWarnDays = 14
	}
	if c.DomainWarnDays == 0 && c.Type == "domain" {
		c.DomainWarnDays = domainWarnDefault
	}
	if c.ParentIDs == nil {
		c.ParentIDs = []int64{}
	}
	if c.Tags == nil {
		c.Tags = []string{}
	}
	c.clearRequest()
}

func (c *Config) Validate() error {
	c.Name = strings.TrimSpace(c.Name)
	c.Target = strings.TrimSpace(c.Target)
	c.Group = strings.TrimSpace(c.Group)
	if c.Name == "" {
		return errors.New("name_required")
	}
	ok := false
	for _, t := range Types {
		ok = ok || t == c.Type
	}
	if !ok {
		return fmt.Errorf("invalid_type")
	}
	if c.Type != "push" && c.Target == "" {
		return errors.New("target_required")
	}
	switch c.Type {
	case "machine", "smart", "job", "units":
		if c.MachineID <= 0 {
			return errors.New("machine_required")
		}
	case "threshold":
		if c.MachineID <= 0 || c.Metric == "" || c.Above <= 0 || c.Window < 1 || c.Window > 240 {
			return errors.New("invalid_threshold")
		}
		if c.Severity != "warning" && c.Severity != "critical" {
			return errors.New("invalid_threshold")
		}
	}
	if c.Type == "http" {
		u, err := url.Parse(c.Target)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("invalid_url")
		}
		if err := c.validateRequest(); err != nil {
			return err
		}
	}
	if c.Type == "domain" {
		if _, err := DomainName(c.Target); err != nil {
			return err
		}
		if c.DomainWarnDays < 1 || c.DomainWarnDays > 365 {
			return errors.New("invalid_domain_warn")
		}
	}
	if c.Interval < 10 || c.Interval > 86400 {
		return errors.New("invalid_interval")
	}
	if c.Timeout < 1 || c.Timeout > 120 {
		return errors.New("invalid_timeout")
	}
	if c.Retries < 1 || c.Retries > 20 {
		return errors.New("invalid_retries")
	}
	if c.Grace < 0 || c.Grace > 86400 {
		return errors.New("invalid_grace")
	}
	if c.RetryInterval < 5 {
		return errors.New("invalid_retry_interval")
	}
	if _, err := parseRanges(c.ExpectedStatus); err != nil {
		return errors.New("invalid_expected_status")
	}
	for _, p := range c.ParentIDs {
		if p == c.ID && c.ID != 0 {
			return errors.New("self_dependency")
		}
	}
	return nil
}

// Window the machine's load metrics must stay over their threshold before it
// is an incident, and how soon after one ended a new one reopens it: CPU, RAM,
// swap and temperature go over and under all day (a CPU at 90 °C opened 22
// incidents in two weeks) and a person only needs to hear about it once.
const (
	loadConfirm  = 15 * time.Minute
	loadReopenIn = 30 * time.Minute
)

// loadMetric: a threshold on a machine's CPU, RAM, swap or temperature (not
// disks, whose fill level only grows, nor GPU memory).
func (c Config) loadMetric() bool {
	if c.Type != "threshold" {
		return false
	}
	switch c.Metric {
	case "cpu", "mem", "swap", "cpuTemp", "gpuTemp":
		return true
	}
	return false
}

func (c Config) Policy() Policy {
	var confirm time.Duration
	if c.loadMetric() {
		confirm = loadConfirm
	}
	return Policy{
		ConfirmFor:    confirm,
		Retries:       c.Retries,
		Interval:      time.Duration(c.Interval) * time.Second,
		RetryInterval: time.Duration(c.RetryInterval) * time.Second,
		FlapThreshold: 6,
		FlapWindow:    30 * time.Minute,
		Notify:        c.Notify,
	}
}

type statusRange struct{ lo, hi int }

func parseRanges(s string) ([]statusRange, error) {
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

func statusMatches(expected string, code int) bool {
	rs, err := parseRanges(expected)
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

// Window is a maintenance window. Empty MonitorIDs means every monitor.
type Window struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	MonitorIDs []int64   `json:"monitorIds"`
	StartsAt   time.Time `json:"startsAt"`
	EndsAt     time.Time `json:"endsAt"`
	Recurrence string    `json:"recurrence"` // none | daily | weekly
	Reason     string    `json:"reason"`
	Active     bool      `json:"active"`
	CreatedBy  string    `json:"createdBy"`
	// Quiet: Farranest opened it around its own action (an update, a restart):
	// no notice when it starts and ends.
	Quiet bool `json:"quiet,omitempty"`
	// The run that covers now or, if none does, the next one (set by ListWindows).
	NextStartsAt time.Time `json:"nextStartsAt"`
	NextEndsAt   time.Time `json:"nextEndsAt"`
}

// ActiveAt reports whether the window covers now, following its recurrence.
func (w Window) ActiveAt(now time.Time) bool {
	start, _, ok := w.Occurrence(now)
	return ok && !now.Before(start)
}

// Occurrence returns the run of the window that covers now or, if none does,
// the next one. ok is false when no run is left (a one-off that has ended).
func (w Window) Occurrence(now time.Time) (start, end time.Time, ok bool) {
	dur := w.EndsAt.Sub(w.StartsAt)
	days := map[string]int{"daily": 1, "weekly": 7}[w.Recurrence]
	if dur <= 0 {
		return w.StartsAt, w.EndsAt, false
	}
	if days == 0 || now.Before(w.StartsAt) {
		return w.StartsAt, w.EndsAt, now.Before(w.EndsAt)
	}
	// Repeats keep the wall-clock time in now's zone (TZ): a window at 04:00
	// stays at 04:00 after a DST change instead of moving to 05:00.
	first := w.StartsAt.In(now.Location())
	k := int(now.Sub(first) / (time.Duration(days) * 24 * time.Hour))
	for n := max(k-1, 0); ; n++ {
		start = first.AddDate(0, 0, n*days)
		if now.Before(start.Add(dur)) {
			return start, start.Add(dur), true
		}
	}
}

func (w Window) Covers(id int64) bool {
	if len(w.MonitorIDs) == 0 {
		return true
	}
	for _, m := range w.MonitorIDs {
		if m == id {
			return true
		}
	}
	return false
}
