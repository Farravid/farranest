// Package settings stores Farranest's configuration sections in the kv table.
// Secret fields are sealed with the secrets box and never leave in API output.
package settings

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/store"
)

type General struct {
	PublicURL       string `json:"publicUrl"`
	Timezone        string `json:"timezone"`
	SelfCheckTarget string `json:"selfCheckTarget"` // host:port Farranest dials to tell its own network failure from a service failure
	// Language of what Farranest writes outside the web (notices, digests,
	// AI answers): "en" or "es". The web follows each person's own choice.
	Language string `json:"language"`
}

// Lang is Language with the default applied: English unless set to Spanish.
func (g General) Lang() string {
	if g.Language == "es" {
		return "es"
	}
	return "en"
}

type Weather struct {
	Enabled   bool    `json:"enabled"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Label     string  `json:"label"`
	Units     string  `json:"units"` // metric | imperial
}

// AI is Settings › AI: the switch for all of it, and the named connections
// the agents choose from (ARCHITECTURE.md, «Conexiones de IA»).
type AI struct {
	Enabled bool     `json:"enabled"`
	Default string   `json:"default"` // id of the connection every agent uses unless it chose another
	Conns   []AIConn `json:"connections"`
	// Source: "person" (set in Settings) or "auto" (Farranest found a server on
	// the network: the default connection); AutoFrom says where («Ollama
	// en torre»).
	Source   string `json:"source,omitempty"`
	AutoFrom string `json:"autoFrom,omitempty"`
}

// AIConn is one AI server Farranest can call, with a name a person chose.
type AIConn struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Provider string  `json:"provider"` // openai | anthropic | claude-code
	BaseURL  string  `json:"baseUrl"`  // "" for anthropic (its API) and claude-code
	Model    string  `json:"model"`
	Key      string  `json:"key,omitempty"` // sealed; for claude-code, the token of `claude setup-token`
	Test     *AITest `json:"test,omitempty"`
}

// AITest is the last «Probar» of a connection.
type AITest struct {
	OK        bool      `json:"ok"`
	At        time.Time `json:"at"`
	Model     string    `json:"model"`
	LatencyMs int64     `json:"latencyMs"`
	Tools     bool      `json:"tools"`
	Error     string    `json:"error,omitempty"`
}

// Conn finds a connection by id.
func (a AI) Conn(id string) (AIConn, bool) {
	for _, c := range a.Conns {
		if c.ID == id {
			return c, true
		}
	}
	return AIConn{}, false
}

// NewConnID is an id no connection has.
func (a AI) NewConnID() string {
	for n := len(a.Conns) + 1; ; n++ {
		id := "c" + strconv.Itoa(n)
		if _, ok := a.Conn(id); !ok {
			return id
		}
	}
}

// ConnName is what a person would call a server: «Local» at home, else
// the provider; with a number when the name is taken.
func (a AI) ConnName(provider, baseURL string) string {
	name := map[string]string{"anthropic": "Anthropic", "claude-code": "Claude"}[provider]
	if name == "" {
		name = "OpenAI"
		if u, err := url.Parse(baseURL); err == nil && outbound.IsLocal(u.Hostname()) {
			name = "Local"
		}
	}
	taken := func(n string) bool {
		for _, c := range a.Conns {
			if strings.EqualFold(c.Name, n) {
				return true
			}
		}
		return false
	}
	out := name
	for i := 2; taken(out); i++ {
		out = name + " " + strconv.Itoa(i)
	}
	return out
}

// Clone copies the connections so an edited copy never aliases the stored ones.
func (a AI) Clone() AI {
	c := a
	c.Conns = append([]AIConn{}, a.Conns...)
	return c
}

type OIDC struct {
	Enabled bool `json:"enabled"`
	// KnownOnly refuses an identity that has no account here instead of
	// creating one. It is false when absent, so settings stored before it
	// existed (and undo copies of them) keep creating accounts; Load sets it
	// on a new install.
	KnownOnly bool   `json:"knownOnly"`
	Issuer    string `json:"issuer"`
	ClientID  string `json:"clientId"`
	Secret    string `json:"secret,omitempty"` // sealed
}

type Proxy struct {
	Enabled   bool   `json:"enabled"`
	Header    string `json:"header"`
	TrustedIP string `json:"trustedIp"`
	// Secret, when set, must come in ProxySecretHeader with every request
	// signed in by the header: the IP alone is shared with any local process
	// when the proxy runs on the same host.
	Secret string `json:"secret,omitempty"` // sealed
}

// ProxySecretHeader carries Proxy.Secret from the reverse proxy.
const ProxySecretHeader = "X-Farranest-Proxy-Secret"

type Auth struct {
	OIDC  OIDC  `json:"oidc"`
	Proxy Proxy `json:"proxy"`
}

type Docker struct {
	Endpoint string `json:"endpoint"`
}

type Ntfy struct {
	Enabled      bool   `json:"enabled"`
	Server       string `json:"server"`
	Topic        string `json:"topic"`
	Token        string `json:"token,omitempty"` // sealed
	ClickBaseURL string `json:"clickBaseUrl"`
	Route
}

// Route is what one channel receives and how its messages read.
type Route struct {
	// MinSeverity is the lowest severity the channel gets: info, warning or
	// critical ("" = info, everything).
	MinSeverity string `json:"minSeverity,omitempty"`
	// TitleTemplate and BodyTemplate are text/template sources ("" = the
	// default text). The webhook has no templates: its body is JSON for agents.
	TitleTemplate string `json:"titleTemplate,omitempty"`
	BodyTemplate  string `json:"bodyTemplate,omitempty"`
}

type Webhook struct {
	Enabled     bool   `json:"enabled"`
	URL         string `json:"url"`
	Secret      string `json:"secret,omitempty"` // sealed
	IncludeLogs bool   `json:"includeLogs"`      // add the container's last log lines to alert.opened
	LogLines    int    `json:"logLines"`         // 1..200
	MinSeverity string `json:"minSeverity,omitempty"`
}

type Heartbeat struct {
	Enabled  bool   `json:"enabled"`
	URL      string `json:"url"`
	Interval int    `json:"interval"` // seconds
}

// ShoutrrrConf is one shoutrrr channel; URL is sealed because it carries the
// service's credentials.
type ShoutrrrConf struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	URL     string `json:"url"` // sealed
	Enabled bool   `json:"enabled"`
	Route
}

type Notifications struct {
	Ntfy      Ntfy           `json:"ntfy"`
	Webhook   Webhook        `json:"webhook"`
	Heartbeat Heartbeat      `json:"heartbeat"`
	Shoutrrr  []ShoutrrrConf `json:"shoutrrr,omitempty"`
	Quiet     QuietHours     `json:"quietHours"`
	// MaintenanceNotices: a notice when a planned maintenance window starts
	// and ends (on by default).
	MaintenanceNotices bool `json:"maintenanceNotices"`
	// MonthlyReport: a summary of the previous month on the 1st (off by default).
	MonthlyReport bool `json:"monthlyReport"`
}

// QuietHours is a daily span, in General.Timezone, when only critical
// notices reach people; the rest go out as one summary when it ends.
type QuietHours struct {
	Enabled bool   `json:"enabled"`
	From    string `json:"from"` // "22:00"
	To      string `json:"to"`   // "07:00"; earlier than From = it crosses midnight
}

// Active reports whether t falls inside the quiet hours.
func (q QuietHours) Active(t time.Time, tz string) bool {
	from, ok1 := clockMinutes(q.From)
	to, ok2 := clockMinutes(q.To)
	if !q.Enabled || !ok1 || !ok2 || from == to {
		return false
	}
	if loc, err := time.LoadLocation(tz); err == nil {
		t = t.In(loc)
	}
	m := t.Hour()*60 + t.Minute()
	if from < to {
		return m >= from && m < to
	}
	return m >= from || m < to
}

// clockMinutes reads "HH:MM" as minutes after midnight.
func clockMinutes(s string) (int, bool) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

// ValidClock accepts "HH:MM".
func ValidClock(s string) bool { _, ok := clockMinutes(s); return ok }

type ProviderConf struct {
	Enabled  bool   `json:"enabled"`
	Endpoint string `json:"endpoint"`
}

// ProxyConf is one reverse proxy the routes are read from, at most one per Kind.
type ProxyConf struct {
	Kind     string `json:"kind"` // a proxy.Kind
	Enabled  bool   `json:"enabled"`
	Endpoint string `json:"endpoint"`
	User     string `json:"user,omitempty"`
	Secret   string `json:"secret,omitempty"` // sealed
}

type Discovery struct {
	Docker  ProviderConf `json:"docker"`
	Proxies []ProxyConf  `json:"proxies"`
	Systemd ProviderConf `json:"systemd"` // endpoint: path of hostscan.json
}

// Proxy is the configuration of one proxy kind; zero when it has none.
func (d Discovery) Proxy(kind string) ProxyConf {
	for _, p := range d.Proxies {
		if p.Kind == kind {
			return p
		}
	}
	return ProxyConf{Kind: kind}
}

// Network is phase 4: what farranest-scanner sweeps and when Farranest alerts.
type Network struct {
	Subnets      []string `json:"subnets"`   // CIDRs; empty = the scanner's own private networks
	Interval     int      `json:"interval"`  // seconds, 60..3600
	DNSServer    string   `json:"dnsServer"` // for reverse DNS; "" = system resolver
	AlertUnknown bool     `json:"alertUnknown"`
	AlertRandom  bool     `json:"alertRandom"` // also alert for devices with a random MAC
	// AwayMinutes: a watched device alerts once it has been gone this long.
	AwayMinutes int `json:"awayMinutes"`
}

// UpdateWindow is when automatic updates may run: days 1 (Monday)..7 (Sunday),
// from/to "HH:MM" local time; to < from crosses midnight.
type UpdateWindow struct {
	Days []int  `json:"days"`
	From string `json:"from"`
	To   string `json:"to"`
}

// UpdateRepo maps a folder on the host (compose working dirs) to a repo path.
type UpdateRepo struct {
	Repo     string `json:"repo"`     // owner/name on the git host
	Branch   string `json:"branch"`   // main
	HostPath string `json:"hostPath"` // /srv/stacks
	RepoPath string `json:"repoPath"` // stacks
}

type RegistryCred struct {
	Host     string `json:"host"`
	Username string `json:"username"`
	Password string `json:"password,omitempty"` // sealed
}

// GitProviders are the values of Git.Provider: "gitea" is any Gitea-compatible host.
const (
	GitProviderGitea  = "gitea"
	GitProviderGitHub = "github"
)

// GitHubAPI is the URL used when the provider is GitHub and none is set.
const GitHubAPI = "https://api.github.com"

type Git struct {
	Provider string       `json:"provider"`        // gitea | github
	URL      string       `json:"url"`             // API root for github (empty: api.github.com)
	Token    string       `json:"token,omitempty"` // sealed
	Repos    []UpdateRepo `json:"repos"`
}

type ReleaseNotesConf struct {
	GitHub      bool   `json:"github"`
	GitHubToken string `json:"githubToken,omitempty"` // sealed
}

// Updates is phase 5 (ARCHITECTURE.md, "Phase 5: Updates"). Off by
// default: checking registries is an outbound connection a person turns on.
type Updates struct {
	Enabled              bool             `json:"enabled"`
	CheckEveryMinutes    int              `json:"checkEveryMinutes"`
	Windows              []UpdateWindow   `json:"windows"`
	MinAgeDays           int              `json:"minAgeDays"`
	VerifySeconds        int              `json:"verifySeconds"`
	DeployTimeoutSeconds int              `json:"deployTimeoutSeconds"`
	DefaultMode          string           `json:"defaultMode"` // commit | pr | pr_automerge
	Git                  Git              `json:"git"`
	Registries           []RegistryCred   `json:"registries"`
	ReleaseNotes         ReleaseNotesConf `json:"releaseNotes"`
	InPlace              bool             `json:"inPlace"` // the updater socket proxy is set up
}

func DefaultUpdates() Updates {
	return Updates{CheckEveryMinutes: 360, Windows: []UpdateWindow{{Days: []int{1, 2, 3, 4, 5, 6, 7}, From: "03:00", To: "06:00"}},
		MinAgeDays: 3, VerifySeconds: 600, DeployTimeoutSeconds: 900, DefaultMode: "commit",
		Git: Git{Provider: GitProviderGitea, Repos: []UpdateRepo{}}, Registries: []RegistryCred{}, ReleaseNotes: ReleaseNotesConf{GitHub: true}}
}

// Clone copies the slices so an edited copy never aliases the stored one.
func (u Updates) Clone() Updates {
	c := u
	c.Windows = make([]UpdateWindow, len(u.Windows))
	for i, w := range u.Windows {
		w.Days = append([]int{}, w.Days...)
		c.Windows[i] = w
	}
	c.Git.Repos = append([]UpdateRepo{}, u.Git.Repos...)
	c.Registries = append([]RegistryCred{}, u.Registries...)
	return c
}

// Metrics is the Prometheus endpoint, GET /api/v1/metrics. Off by default:
// a person turns it on and gives Prometheus a key with the read scope.
type Metrics struct {
	Enabled bool `json:"enabled"`
}

// SelfBackup is the schedule of automatic copies of Farranest's own
// database (Settings › Backup and restore). Off by default.
type SelfBackup struct {
	Enabled    bool   `json:"enabled"`
	Dir        string `json:"dir"` // absolute; "" = backups/ in the data directory
	EveryHours int    `json:"everyHours"`
	Keep       int    `json:"keep"`
}

// Proxmox is the read-only connection to a Proxmox VE API (Settings ›
// Proxmox VE). The token needs only the PVEAuditor role; Farranest refuses
// one that can change anything.
type Proxmox struct {
	Enabled bool   `json:"enabled"`
	URL     string `json:"url"`              // https://pve.home.arpa:8006
	TokenID string `json:"tokenId"`          // user@realm!tokenid
	Secret  string `json:"secret,omitempty"` // sealed: the token's UUID
	// Fingerprint pins the server certificate (SHA-256, as Proxmox shows it
	// under Node › Certificates); CA is a PEM bundle to verify it with.
	// Neither: the system's roots.
	Fingerprint string `json:"fingerprint"`
	CA          string `json:"ca"`
}

// StatusPage is the public status page (Settings › Status page), served on
// its own port. Off by default, and only what a person puts in Items shows.
type StatusPage struct {
	Enabled bool         `json:"enabled"`
	Title   string       `json:"title"`
	Items   []StatusItem `json:"items"`
}

// StatusItem is a monitor on the status page, under the name visitors read.
type StatusItem struct {
	MonitorID int64  `json:"monitorId"`
	Name      string `json:"name"`
	Group     string `json:"group"`
	// Since is when a person chose it: a later monitor that got the same id
	// is not the one they published.
	Since time.Time `json:"since"`
}

type Setup struct {
	Completed bool `json:"completed"`
}

// Pilot is the autopilot's policy (ARCHITECTURE.md, "Phase 8: Autopilot").
// Only a person changes it, from the web.
type Pilot struct {
	Paused          bool              `json:"paused"`
	MaxPerHour      int               `json:"maxPerHour"`
	Policies        map[string]string `json:"policies"` // action id → auto | ask | never
	UseAI           bool              `json:"useAI"`
	AllowExternalAI bool              `json:"allowExternalAI"`
	Digest          PilotDigest       `json:"digest"`
}

type PilotDigest struct {
	Daily   bool   `json:"daily"`
	Weekly  bool   `json:"weekly"`
	At      string `json:"at"`      // local time, "08:00"
	Weekday int    `json:"weekday"` // weekly digest: 1 (Monday) .. 7 (Sunday)
}

// PilotActions are the autopilot's action ids, in the order the web lists them.
var PilotActions = []string{"services.accept", "services.classify", "devices.name", "thresholds.tune", "updates.patch", "runbooks.on_alert", "guests.start", "updates.revert", "monitors.fix", "config.edit", "command.run", "monitors.archive"}

func DefaultPilot() Pilot {
	// A new install does nothing on its own: paused, and every rule asks
	// until a person turns it to automatic.
	p := Pilot{Paused: true, MaxPerHour: 10, Policies: map[string]string{}, UseAI: true, Digest: PilotDigest{Daily: true, Weekly: true, At: "08:00", Weekday: 1}}
	for _, a := range PilotActions {
		p.Policies[a] = "ask"
	}
	return p
}

// Clone copies the policy map so an edited copy never aliases the stored one.
func (p Pilot) Clone() Pilot {
	c := p
	c.Policies = make(map[string]string, len(p.Policies))
	for k, v := range p.Policies {
		c.Policies[k] = v
	}
	return c
}

// Mode is the policy for one action. A missing entry is auto, except for what
// the watchdog learned to do after people had set its autonomy: nobody has
// said yes to that, so it asks.
func (p Pilot) Mode(action string) string {
	if m := p.Policies[action]; m != "" {
		return m
	}
	switch action {
	case "guests.start", "updates.revert", "monitors.fix":
		return "ask"
	}
	return "auto"
}

// Skills is which skills a person turned off, by name (internal/knowledge).
type Skills struct {
	Off []string `json:"off"`
}

// All is the full configuration. Secrets inside are sealed.
type All struct {
	General General `json:"general"`
	Airgap  bool    `json:"airgap"`
	// VersionCheck: ask GitHub once a day for a newer release. Off until a person turns it on.
	VersionCheck  bool          `json:"versionCheck"`
	Weather       Weather       `json:"weather"`
	AI            AI            `json:"ai"`
	Auth          Auth          `json:"auth"`
	Docker        Docker        `json:"docker"`
	Notifications Notifications `json:"notifications"`
	Discovery     Discovery     `json:"discovery"`
	Network       Network       `json:"network"`
	Updates       Updates       `json:"updates"`
	Pilot         Pilot         `json:"pilot"`
	Metrics       Metrics       `json:"metrics"`
	SelfBackup    SelfBackup    `json:"selfBackup"`
	Proxmox       Proxmox       `json:"proxmox"`
	StatusPage    StatusPage    `json:"statusPage"`
	Skills        Skills        `json:"skills"`
	Setup         Setup         `json:"setup"`
}

func Defaults(dockerHost string) All {
	return All{
		General:       General{Timezone: "Etc/UTC", Language: "en"},
		Weather:       Weather{Units: "metric"},
		AI:            AI{Conns: []AIConn{}},
		Auth:          Auth{Proxy: Proxy{Header: "Remote-User"}},
		Docker:        Docker{Endpoint: dockerHost},
		Notifications: Notifications{Ntfy: Ntfy{Server: "https://ntfy.sh"}, Webhook: Webhook{IncludeLogs: true, LogLines: 30}, Heartbeat: Heartbeat{Interval: 60}, Quiet: QuietHours{From: "22:00", To: "07:00"}, MaintenanceNotices: true},
		Network:       Network{Subnets: []string{}, Interval: 300, AlertUnknown: true, AlertRandom: true, AwayMinutes: 30},
		Updates:       DefaultUpdates(),
		Pilot:         DefaultPilot(),
		SelfBackup:    SelfBackup{EveryHours: 24, Keep: 7},
		Discovery: Discovery{
			Docker:  ProviderConf{Enabled: true, Endpoint: dockerHost},
			Systemd: ProviderConf{Endpoint: "/host/farranest/hostscan.json"},
		},
	}
}

// Service caches the settings in memory; writes go through Update.
type Service struct {
	st  *store.Store
	Box *secrets.Box
	mu  sync.RWMutex
	cur All
	sub []func(All)
	// managed is what the configuration file decides (see managed.go).
	managed Managed
}

const key = "settings"

func Load(ctx context.Context, st *store.Store, box *secrets.Box, dockerHost string) (*Service, error) {
	s := &Service{st: st, Box: box, cur: Defaults(dockerHost)}
	found, err := st.GetJSON(ctx, key, &s.cur)
	if err != nil {
		return nil, err
	}
	if !found { // never saved, so OIDC has never been on here
		s.cur.Auth.OIDC.KnownOnly = true
	}
	if s.cur.Network.Interval == 0 { // stored before phase 4
		s.cur.Network = Defaults(dockerHost).Network
	}
	if s.cur.Network.Subnets == nil {
		s.cur.Network.Subnets = []string{}
	}
	if s.cur.Network.AwayMinutes == 0 { // stored before device presence
		s.cur.Network.AwayMinutes = 30
	}
	if s.cur.Updates.CheckEveryMinutes == 0 { // stored before phase 5
		s.cur.Updates = DefaultUpdates()
	}
	s.cur.Updates = s.cur.Updates.Clone()
	if s.cur.Pilot.MaxPerHour == 0 { // stored before phase 8
		s.cur.Pilot = DefaultPilot()
	}
	s.cur.Pilot = s.cur.Pilot.Clone()
	if s.cur.SelfBackup.EveryHours == 0 { // stored before automatic copies
		s.cur.SelfBackup = Defaults(dockerHost).SelfBackup
	}
	s.cur.AI = s.cur.AI.Clone()
	return s, nil
}

func (s *Service) Get() All {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cur
}

// OnChange registers a callback run after every successful update.
func (s *Service) OnChange(f func(All)) { s.mu.Lock(); s.sub = append(s.sub, f); s.mu.Unlock() }

// Update applies fn to a copy and persists it. It returns the previous value for undo.
// A change to what the configuration file manages is ErrManaged.
func (s *Service) Update(ctx context.Context, fn func(*All) error) (prev All, err error) {
	return s.update(ctx, func(a *All) error {
		if err := fn(a); err != nil {
			return err
		}
		if !s.managed.same(a.Notifications, s.cur.Notifications) {
			return ErrManaged
		}
		return nil
	})
}

func (s *Service) update(ctx context.Context, fn func(*All) error) (prev All, err error) {
	s.mu.Lock()
	prev = s.cur
	next := s.cur.clone()
	if err = fn(&next); err != nil {
		s.mu.Unlock()
		return prev, err
	}
	if err = s.st.PutJSON(ctx, key, next); err != nil {
		s.mu.Unlock()
		return prev, err
	}
	s.cur = next
	subs := append([]func(All){}, s.sub...)
	s.mu.Unlock()
	for _, f := range subs {
		f(next)
	}
	return prev, nil
}

// clone copies the lists an update edits in place.
func (a All) clone() All {
	a.Network.Subnets = append([]string{}, a.Network.Subnets...)
	a.Updates = a.Updates.Clone()
	a.Pilot = a.Pilot.Clone()
	a.AI = a.AI.Clone()
	a.Discovery.Proxies = slices.Clone(a.Discovery.Proxies)
	return a
}

// Replace overwrites the whole configuration (used by undo), except what the
// configuration file manages.
func (s *Service) Replace(ctx context.Context, a All) error {
	_, err := s.update(ctx, func(x *All) error {
		a.Notifications = s.managed.keep(a.Notifications, s.cur.Notifications)
		*x = a
		return nil
	})
	return err
}

// Secrets fields: each sealed setting is sealed for its own field, so a value
// moved to another one in the database does not open there.
const (
	FieldAIKey            = "settings.ai.key"
	FieldOIDCSecret       = "settings.auth.oidc.secret"
	FieldAuthProxySecret  = "settings.auth.proxy.secret"
	FieldNtfyToken        = "settings.notifications.ntfy.token"
	FieldWebhookSecret    = "settings.notifications.webhook.secret"
	FieldShoutrrrURL      = "settings.notifications.shoutrrr.url"
	FieldProxySecret      = "settings.discovery.proxies.secret"
	FieldRegistryPassword = "settings.updates.registries.password"
	FieldGitToken         = "settings.updates.git.token"
	FieldGitHubToken      = "settings.updates.releaseNotes.githubToken"
	FieldProxmoxSecret    = "settings.proxmox.secret"
)

// Reveal decrypts a sealed field; errors yield "".
func (s *Service) Reveal(field, sealed string) string {
	v, err := s.Box.Open(field, sealed)
	if err != nil {
		return ""
	}
	// Keys saved before Seal trimmed may carry the newline copied with them.
	return strings.TrimSpace(v)
}

// Seal trims first: a key copied from `cat` brings its newline, and the
// server then answers 401.
func (s *Service) Seal(field, plain string) (string, error) {
	return s.Box.Seal(field, strings.TrimSpace(plain))
}

// sealedRef is one sealed value inside an All: its secrets field, which item
// it belongs to (so two copies of the settings can be matched) and where it is.
type sealedRef struct {
	field, item string
	v           *string
}

// sealed lists the sealed values of a. Lists are cloned first, so a copy of
// the settings never writes into the slices of another.
func sealed(a *All) []sealedRef {
	a.AI.Conns = slices.Clone(a.AI.Conns)
	a.Notifications.Shoutrrr = slices.Clone(a.Notifications.Shoutrrr)
	a.Discovery.Proxies = slices.Clone(a.Discovery.Proxies)
	a.Updates.Registries = slices.Clone(a.Updates.Registries)
	out := []sealedRef{
		{FieldOIDCSecret, "", &a.Auth.OIDC.Secret},
		{FieldAuthProxySecret, "", &a.Auth.Proxy.Secret},
		{FieldNtfyToken, "", &a.Notifications.Ntfy.Token},
		{FieldWebhookSecret, "", &a.Notifications.Webhook.Secret},
		{FieldGitToken, "", &a.Updates.Git.Token},
		{FieldGitHubToken, "", &a.Updates.ReleaseNotes.GitHubToken},
		{FieldProxmoxSecret, "", &a.Proxmox.Secret},
	}
	for i := range a.AI.Conns {
		out = append(out, sealedRef{FieldAIKey, a.AI.Conns[i].ID, &a.AI.Conns[i].Key})
	}
	for i := range a.Notifications.Shoutrrr {
		out = append(out, sealedRef{FieldShoutrrrURL, a.Notifications.Shoutrrr[i].ID, &a.Notifications.Shoutrrr[i].URL})
	}
	for i := range a.Discovery.Proxies {
		p := &a.Discovery.Proxies[i]
		out = append(out, sealedRef{FieldProxySecret, p.Kind + "|" + p.Endpoint + "|" + p.User, &p.Secret})
	}
	for i := range a.Updates.Registries {
		r := &a.Updates.Registries[i]
		out = append(out, sealedRef{FieldRegistryPassword, r.Host + "|" + r.Username, &r.Password})
	}
	return out
}

// ResealAll rewrites in a, as the current format and key, every sealed value
// that is not. Values the box cannot open stay as they are and are counted.
// It is also used on copies of the settings kept for undo.
func ResealAll(box *secrets.Box, a *All) (changed bool, unreadable int) {
	for _, r := range sealed(a) {
		out, ch, err := box.Reseal(r.field, *r.v)
		switch {
		case err != nil:
			unreadable++
		case ch:
			*r.v, changed = out, true
		}
	}
	return changed, unreadable
}

// KeepUnreadable makes next (settings about to be restored by an undo) keep
// the current value of every sealed field whose saved value no longer opens
// (it came from an older key or format): a token that looks set but sends
// nothing is worse than the one in use. It returns those fields.
func (s *Service) KeepUnreadable(next *All) (kept, cleared []string) {
	cur := s.Get()
	// An entry matches only if it is the one entry with that field and
	// identity (two identical ones get nothing): never another's secret.
	now := map[string]string{}
	seen := map[string]int{}
	for _, r := range sealed(&cur) {
		k := r.field + "|" + r.item
		now[k] = *r.v
		if seen[k]++; seen[k] > 1 {
			now[k] = ""
		}
	}
	for _, r := range sealed(next) {
		if *r.v == "" {
			continue
		}
		if _, err := s.Box.Open(r.field, *r.v); err == nil {
			continue
		}
		if *r.v = now[r.field+"|"+r.item]; *r.v == "" {
			cleared = append(cleared, r.field)
		} else {
			kept = append(kept, r.field)
		}
	}
	return kept, cleared
}

// ResealLegacy rewrites, as the current format and key, every sealed setting
// that is not. It returns how many could not be opened: they stay as they
// are, unreadable, as they already were.
func (s *Service) ResealLegacy(ctx context.Context) (unreadable int, err error) {
	_, err = s.Update(ctx, func(a *All) error {
		changed, n := ResealAll(s.Box, a)
		unreadable = n
		if !changed {
			return errNothing
		}
		return nil
	})
	if errors.Is(err, errNothing) {
		err = nil
	}
	return unreadable, err
}

var errNothing = errors.New("nothing to reseal")
