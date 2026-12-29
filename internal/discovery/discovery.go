// Package discovery finds services in Docker and reverse proxies and puts new
// ones in the «Detected» tray.
package discovery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/catalog"
	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/proxy"
	"github.com/farravid/farranest/internal/settings"
)

type Candidate struct {
	Name, URL, Group, Icon, Source, SourceRef, Image string
	Ports                                            []string
	// CheckURL is what Farranest probes when it differs from URL: the upstream
	// behind a forward_auth proxy (http://…), a systemd port (tcp://host:port)
	// or a Docker published port as seen from Farranest's container.
	CheckURL string
	// NoCheck says why there is no HTTP check: a Docker port published only
	// on the host's loopback, only ports that aren't a web (then CheckURL is
	// tcp://host:port), or the farranest.check label.
	NoCheck   string
	Protected bool   // behind forward_auth (Authelia): the public URL shows a login page
	Unit      string // systemd unit
	Container string // docker container name, for the container-state monitor
}

// Provider is implemented by each source of services.
type Provider interface {
	Kind() string
	Discover(ctx context.Context) ([]Candidate, error)
}

type Discovered struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	URL       string    `json:"url"`
	Group     string    `json:"group"`
	Icon      string    `json:"icon"`
	Source    string    `json:"source"`
	SourceRef string    `json:"sourceRef"`
	Image     string    `json:"image,omitempty"`
	Ports     []string  `json:"ports"`
	FirstSeen time.Time `json:"firstSeen"`
	CheckURL  string    `json:"checkUrl,omitempty"`
	NoCheck   string    `json:"noCheck,omitempty"`
	Protected bool      `json:"protected,omitempty"`
	Unit      string    `json:"unit,omitempty"`
	Container string    `json:"container,omitempty"`
}

type ProviderStatus struct {
	Kind      string     `json:"kind"`
	Enabled   bool       `json:"enabled"`
	Endpoint  string     `json:"endpoint"`
	Status    string     `json:"status"` // ok | error | off
	LastRun   *time.Time `json:"lastRun"`
	Error     string     `json:"error,omitempty"`
	Found     int        `json:"found"`
	User      string     `json:"user,omitempty"`      // proxies that log in (npm)
	HasSecret bool       `json:"hasSecret,omitempty"` // the secret itself never leaves the server
}

// --- Docker ---

type Docker struct {
	Client   *dockerapi.Client
	HostName func() string // host used in URLs built from published ports
	// PublicURL is general.publicUrl, the hub's own link without a farranest.url label.
	PublicURL string
	// Hostname is this process's, which Docker sets to the start of the
	// container's ID unless the compose file says otherwise.
	Hostname string

	hub HubContainer // set once Discover has seen it
}

// HubContainer is the container this hub runs in, zero outside Docker.
type HubContainer struct {
	Ref  string `json:"ref"` // its SourceRef
	Name string `json:"name"`
	// Ports are the TCP ports it publishes, and IPs the addresses of this
	// host it publishes them on, when it isn't on all of them.
	Ports []int    `json:"ports,omitempty"`
	IPs   []string `json:"ips,omitempty"`
}

// Hub is the container this hub runs in.
func (d *Docker) Hub() HubContainer { return d.hub }

// findHub is the index of the container Farranest itself runs in, or -1. The
// host name says which one, unless the compose file sets another; in the
// network of a sidecar it is the sidecar's. Then the farranest.self label
// does, but its helpers (the socket proxies) carry it too, and a second
// Farranest on the same Docker carries it with the same image: between two,
// none is better than the wrong one.
func findHub(cs []dockerapi.Container, hostname string) int {
	image := func(c dockerapi.Container) bool { return IconSlug(c.Image) == "farranest" }
	self := func(c dockerapi.Container) bool { return c.Labels["farranest.self"] == "true" }
	if len(hostname) >= 12 {
		if i := slices.IndexFunc(cs, func(c dockerapi.Container) bool { return strings.HasPrefix(c.ID, hostname) }); i >= 0 {
			if image(cs[i]) {
				return i
			}
			guest := func(is func(dockerapi.Container) bool) int {
				return slices.IndexFunc(cs, func(c dockerapi.Container) bool {
					return c.HostConfig.NetworkMode == "container:"+cs[i].ID && is(c)
				})
			}
			if g := guest(image); g >= 0 {
				return g
			}
			if g := guest(self); g >= 0 && !self(cs[i]) {
				return g
			}
			return i
		}
	}
	found := -1
	for i, c := range cs {
		if self(c) && image(c) {
			if found >= 0 {
				return -1
			}
			found = i
		}
	}
	return found
}

// hubContainer is what the routes are compared with.
func hubContainer(c dockerapi.Container, ref string) HubContainer {
	h := HubContainer{Ref: ref, Name: strings.TrimPrefix(firstOr(c.Names, c.ID[:12]), "/")}
	for _, p := range c.Ports {
		if p.PublicPort == 0 || p.Type != "tcp" {
			continue
		}
		if !slices.Contains(h.Ports, p.PublicPort) {
			h.Ports = append(h.Ports, p.PublicPort)
		}
		if ip := net.ParseIP(p.IP); ip != nil && !ip.IsUnspecified() && !ip.IsLoopback() && !slices.Contains(h.IPs, p.IP) {
			h.IPs = append(h.IPs, p.IP)
		}
	}
	return h
}

func (d *Docker) Kind() string { return "docker" }

// IconSlug guesses an icon key from an image name: "lscr.io/linuxserver/sonarr:latest" → "sonarr".
func IconSlug(image string) string {
	s := image
	if i := strings.Index(s, "@"); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	if i := strings.Index(s, ":"); i >= 0 {
		s = s[:i]
	}
	return strings.ToLower(s)
}

func titleCase(s string) string {
	s = strings.NewReplacer("-", " ", "_", " ").Replace(s)
	words := strings.Fields(s)
	for i, w := range words {
		words[i] = strings.ToUpper(w[:1]) + w[1:]
	}
	return strings.Join(words, " ")
}

func (d *Docker) Discover(ctx context.Context) ([]Candidate, error) {
	cs, err := d.Client.Containers(ctx)
	if err != nil {
		return nil, err
	}
	host := "localhost"
	if d.HostName != nil && d.HostName() != "" {
		host = d.HostName()
	}
	var out []Candidate
	d.hub = HubContainer{}
	own := findHub(cs, d.Hostname)
	for i, c := range cs {
		l := c.Labels
		hub := i == own
		ref := strings.TrimPrefix(firstOr(c.Names, c.ID[:12]), "/")
		if p, s := l["com.docker.compose.project"], l["com.docker.compose.service"]; p != "" && s != "" {
			ref = p + "/" + s
		}
		if hub {
			d.hub = hubContainer(c, ref)
		}
		if strings.EqualFold(l["farranest.enable"], "false") || l["farranest.self"] == "true" && !hub {
			continue
		}
		var ports []string
		for _, p := range c.Ports {
			if p.PublicPort != 0 {
				ports = append(ports, fmt.Sprintf("%d/%s", p.PublicPort, p.Type))
			}
		}
		sort.Strings(ports)
		ports = dedupe(ports)
		u := l["farranest.url"]
		check, noCheck := u, ""
		web, other := webPort(c.Ports, c.Image, l["farranest.port"])
		switch {
		case u != "":
		case web != 0:
			scheme := "http"
			if web == 443 || web == 8443 {
				scheme = "https"
			}
			u = fmt.Sprintf("%s://%s:%d", scheme, host, web)
			check, noCheck = checkTarget(scheme, web, c.Ports)
		case other != 0:
			// No web port: the card keeps a link, like systemd ports do, and
			// Farranest checks that the port takes connections.
			u = fmt.Sprintf("http://%s:%d", host, other)
			if check, noCheck = checkTarget("tcp", other, c.Ports); check != "" {
				noCheck = fmt.Sprintf("No HTTP check: port %d is not a web port. Farranest checks that it accepts connections (TCP) and the container monitor watches it.", other)
			}
		}
		// A link behind a login or an address list answers Farranest with that,
		// not with the app: the label moves the check somewhere else.
		if v := strings.TrimSpace(l["farranest.check"]); strings.EqualFold(v, "false") {
			check, noCheck = "", "No HTTP check: the farranest.check label turns it off. The container monitor watches it."
		} else if strings.HasPrefix(v, "http://") || strings.HasPrefix(v, "https://") || strings.HasPrefix(v, "tcp://") {
			check, noCheck = v, ""
		}
		if hub {
			// If it stopped, nobody would be left to say so.
			check, noCheck = "", "No check: Farranest cannot tell you that it is down itself."
			if l["farranest.url"] == "" && d.PublicURL != "" {
				u = d.PublicURL
			}
		}
		if u == "" && l["farranest.name"] == "" {
			continue // nothing to open and not asked for explicitly
		}
		name := l["farranest.name"]
		if name == "" && hub {
			name = "Farranest"
		}
		if name == "" {
			name = titleCase(l["com.docker.compose.service"])
			// «web», «app», «server»… say nothing: the project names the app (karakeep/web → Karakeep).
			if genericNames[strings.ToLower(l["com.docker.compose.service"])] && l["com.docker.compose.project"] != "" {
				name = titleCase(l["com.docker.compose.project"])
			}
		}
		if name == "" {
			name = titleCase(strings.TrimPrefix(firstOr(c.Names, ""), "/"))
		}
		name = catalog.Name(name)
		known, group, _ := catalog.Classify(name, ref, IconSlug(c.Image))
		if hub {
			known, group = "farranest", catalog.Infra
		}
		icon := l["farranest.icon"]
		if icon == "" {
			icon = known
		}
		if icon == "" {
			icon = IconSlug(c.Image)
		}
		// The group says what the service does, not which compose project it is in.
		if g := l["farranest.group"]; g != "" {
			group = g
		}
		out = append(out, Candidate{Name: name, URL: u, Group: group, Icon: icon, Source: "docker", SourceRef: ref, Image: c.Image, Ports: ports,
			CheckURL: check, NoCheck: noCheck, Container: strings.TrimPrefix(firstOr(c.Names, c.ID[:12]), "/")})
	}
	uniqueNames(out)
	return out, nil
}

// uniqueNames: two generic services of one project (shop/web and
// shop/api) would both be «Shop»; they keep the service's name
// after the project's.
func uniqueNames(cs []Candidate) {
	seen := map[string]int{}
	for _, c := range cs {
		seen[c.Name]++
	}
	for i, c := range cs {
		project, svc, ok := strings.Cut(c.SourceRef, "/")
		if ok && seen[c.Name] > 1 && genericNames[strings.ToLower(svc)] && c.Name == titleCase(project) {
			cs[i].Name = titleCase(project) + " " + titleCase(svc)
		}
	}
}

// genericNames are compose service names that don't name the app.
var genericNames = map[string]bool{"web": true, "app": true, "server": true, "frontend": true, "backend": true,
	"main": true, "ui": true, "api": true, "www": true, "http": true}

// GenericName: a compose service name that doesn't name the app.
func GenericName(s string) bool { return genericNames[strings.ToLower(s)] }

// notHTTP are ports that speak something other than HTTP, so an HTTP check
// against them always fails: FTP, SSH, SMTP, DNS, POP3, IMAP, SMTPS,
// submission, DNS over TLS, IMAPS, POP3S, MQTT, MySQL/MariaDB, PostgreSQL,
// AMQP, Redis, MQTT over TLS and MongoDB. A short list of the usual ones,
// not a guess at every port.
var notHTTP = map[int]bool{21: true, 22: true, 25: true, 53: true, 110: true, 143: true, 465: true, 587: true, 853: true,
	993: true, 995: true, 1883: true, 3306: true, 5432: true, 5672: true, 6379: true, 8883: true, 27017: true}

// webPorts are the usual web ports, preferred over whatever Docker lists first.
var webPorts = []int{80, 443, 8080, 8443, 3000, 8000, 8081, 8888}

// NotHTTPPort says a published port is known not to answer a plain HTTP
// check. MinIO's 9000 is its S3 API, which answers 403 to an anonymous GET.
func NotHTTPPort(port int, image string) bool {
	return notHTTP[port] || port == 9000 && IconSlug(image) == "minio"
}

// webPort picks the published TCP port of the web interface: the one in the
// farranest.port label (host or container port), else a usual web port, else the
// first one Docker lists that isn't known to be something else. Without one,
// other is the first published TCP port, for a TCP check.
func webPort(ports []dockerapi.Port, image, label string) (web, other int) {
	var tcp []int
	want, _ := strconv.Atoi(label)
	for _, p := range ports {
		if p.PublicPort == 0 || p.Type != "tcp" {
			continue
		}
		if want != 0 && (p.PublicPort == want || p.PrivatePort == want) {
			return p.PublicPort, 0
		}
		tcp = append(tcp, p.PublicPort)
	}
	for _, w := range webPorts {
		if slices.Contains(tcp, w) && !NotHTTPPort(w, image) {
			return w, 0
		}
	}
	for _, p := range tcp {
		if !NotHTTPPort(p, image) {
			return p, 0
		}
	}
	if len(tcp) > 0 {
		return 0, tcp[0]
	}
	return 0, 0
}

// checkTarget is where Farranest, from its own container on a bridge network,
// reaches a published port. The card link uses the host name a browser knows;
// for Farranest, localhost is its own container. Docker lists one entry per
// address the port is bound to:
//   - every interface (IP empty, 0.0.0.0 or ::): the host, through
//     host.docker.internal (compose maps it to the bridge gateway);
//   - one address: that address, the only one Docker forwards;
//   - only the host's loopback: unreachable, so no HTTP check and the reason.
func checkTarget(scheme string, port int, ports []dockerapi.Port) (check, noCheck string) {
	bound, loopback := "", ""
	for _, p := range ports {
		if p.PublicPort != port || p.Type != "tcp" {
			continue
		}
		ip := net.ParseIP(p.IP)
		switch {
		case p.IP == "" || ip != nil && ip.IsUnspecified():
			return fmt.Sprintf("%s://%s:%d", scheme, CheckHost, port), ""
		case ip != nil && ip.IsLoopback():
			loopback = p.IP
		case ip != nil && bound == "":
			bound = p.IP
		}
	}
	if bound != "" {
		return fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(bound, strconv.Itoa(port))), ""
	}
	return "", fmt.Sprintf("No HTTP check: port %d is published only on %s of the host, and Farranest, from its container, cannot reach it there. The container monitor watches it (state, health, restarts and memory).", port, loopback)
}

func firstOr(s []string, def string) string {
	if len(s) > 0 {
		return s[0]
	}
	return def
}

func dedupe(s []string) []string {
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// proxyIcon is the icon and group of a proxy route from its name and host.
func proxyIcon(label, host string) (icon, group string) {
	icon, group, ok := catalog.Classify(label, host)
	if !ok {
		icon = strings.ToLower(label)
	}
	return icon, group
}

// --- runner ---

type Runner struct {
	DB       *sql.DB
	Hub      *events.Hub
	Settings *settings.Service
	Docker   *dockerapi.Client
	Out      *outbound.Registry
	Log      *slog.Logger
	Demo     bool
	// ProxyDeps is what the proxy adapters use: HTTP comes from outbound,
	// and tests pass ReadFile.
	ProxyDeps proxy.Deps
	// After runs once each scan is done: the hub incorporates what is new
	// (principle «Farranest configures itself»).
	After func(ctx context.Context)

	mu     sync.Mutex
	status map[string]ProviderStatus
	routes map[proxy.Kind][]ProxyRoute // last routes per proxy (homelab map)
	readAt map[proxy.Kind]time.Time    // when each was last read
	hub    HubContainer
	kick   chan struct{}
}

func (r *Runner) providers() []Provider {
	s := r.Settings.Get()
	host := func() string {
		if u, err := url.Parse(r.Settings.Get().General.PublicURL); err == nil {
			return u.Hostname()
		}
		return ""
	}
	hostname, _ := os.Hostname()
	var out []Provider
	if s.Discovery.Docker.Enabled {
		out = append(out, &Docker{Client: r.Docker, HostName: host, PublicURL: s.General.PublicURL, Hostname: hostname})
	}
	for _, k := range proxy.Kinds {
		c := r.proxyConf(s.Discovery, k)
		if on, _ := r.enabled(string(k), c.Enabled, c.Endpoint); !on {
			continue
		}
		pc := proxy.Conf{Kind: k, Endpoint: c.Endpoint, User: c.User}
		pc.Secret = r.Settings.Reveal(settings.FieldProxySecret, c.Secret)
		src, err := proxy.New(pc, r.proxyDeps())
		out = append(out, &proxyProvider{kind: k, src: src, err: err})
	}
	if on, _ := r.enabled("systemd", s.Discovery.Systemd.Enabled, s.Discovery.Systemd.Endpoint); on {
		out = append(out, &Systemd{Path: s.Discovery.Systemd.Endpoint, HostName: host})
	}
	return out
}

// proxyConf is one proxy's settings, with the image's default endpoint.
func (r *Runner) proxyConf(d settings.Discovery, k proxy.Kind) settings.ProxyConf {
	c := d.Proxy(string(k))
	if c.Endpoint == "" {
		c.Endpoint = defaultEndpoint[k]
	}
	return c
}

// proxyDeps is ProxyDeps with Docker as the default source of labels.
func (r *Runner) proxyDeps() proxy.Deps {
	d := r.ProxyDeps
	if d.Containers == nil && r.Docker != nil {
		d.Containers = r.Docker.Containers
	}
	return d
}

// seesLabels: some running container carries labels the label adapter of kind reads.
func (r *Runner) seesLabels(kind string) (bool, error) {
	list := r.proxyDeps().Containers
	if list == nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cs, err := list(ctx)
	return err == nil && proxy.HasLabels(proxy.Kind(kind), cs), err
}

// enabled: a provider a person switched on, or one that finds its input by
// itself (a mounted Caddyfile or systemd directory, proxy labels on a
// container), unless a person switched it off (remembered as ignored). Proxies
// reached over HTTP need a person to give the address, so they never switch
// on alone. err: it could not look for the input, so off here means unknown.
func (r *Runner) enabled(kind string, on bool, endpoint string) (_ bool, err error) {
	if on {
		return true, nil
	}
	var n int
	r.DB.QueryRow(`SELECT count(*) FROM ignored WHERE resource='provider' AND ref=?`, kind).Scan(&n)
	if n > 0 {
		return false, nil
	}
	switch kind {
	case string(proxy.Caddyfile), "systemd":
		if endpoint == "" {
			return false, nil
		}
		_, err := os.Stat(endpoint)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return err == nil, err
	case string(proxy.CaddyLabels), string(proxy.TraefikLabels):
		return r.seesLabels(kind)
	}
	return false, nil
}

func (r *Runner) Destinations() []outbound.Destination {
	d := r.Settings.Get().Discovery
	out := []outbound.Destination{
		{ID: "discovery:docker", Destination: outbound.Host(strings.Replace(d.Docker.Endpoint, "tcp://", "http://", 1)), Purpose: "Read Docker containers (read-only, through a socket proxy)", Module: "home", Enabled: d.Docker.Enabled},
	}
	for _, k := range []proxy.Kind{proxy.TraefikAPI, proxy.NPM} {
		if c := d.Proxy(string(k)); c.Endpoint != "" {
			out = append(out, outbound.Destination{ID: "discovery:" + string(k), Destination: outbound.Host(c.Endpoint), Purpose: fmt.Sprintf("Read the reverse proxy routes (%s)", k), Module: "home", Enabled: c.Enabled})
		}
	}
	return out
}

func (r *Runner) Run(ctx context.Context) {
	r.mu.Lock()
	if r.kick == nil {
		r.kick = make(chan struct{}, 1)
	}
	kick := r.kick
	r.mu.Unlock()
	t := time.NewTicker(2 * time.Minute)
	defer t.Stop()
	for {
		if !r.Demo {
			r.Scan(ctx)
		}
		if r.After != nil {
			r.After(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-kick:
		}
	}
}

// Trigger asks for a scan now.
func (r *Runner) Trigger() {
	r.mu.Lock()
	if r.kick == nil {
		r.kick = make(chan struct{}, 1)
	}
	k := r.kick
	r.mu.Unlock()
	select {
	case k <- struct{}{}:
	default:
	}
}

func (r *Runner) Scan(ctx context.Context) {
	newOnes := 0
	ps := r.providers()
	// A proxy switched off stops giving routes; one that fails, or that
	// Farranest could not look for (Docker did not answer), keeps its last.
	disc := r.Settings.Get().Discovery
	for _, k := range proxy.Kinds {
		if slices.ContainsFunc(ps, func(p Provider) bool { return p.Kind() == string(k) }) {
			continue
		}
		c := r.proxyConf(disc, k)
		if _, err := r.enabled(string(k), c.Enabled, c.Endpoint); err == nil {
			r.dropRoutes(k)
		}
	}
	for _, p := range ps {
		c, cancel := context.WithTimeout(ctx, 15*time.Second)
		cands, err := p.Discover(c)
		cancel()
		now := time.Now()
		st := ProviderStatus{Kind: p.Kind(), Status: "ok", LastRun: &now, Found: len(cands)}
		if err != nil {
			st.Status, st.Error = "error", err.Error()
			r.Log.Debug("discovery", "provider", p.Kind(), "err", err)
		}
		r.Out.Touch("discovery:" + p.Kind())
		r.mu.Lock()
		if r.status == nil {
			r.status = map[string]ProviderStatus{}
		}
		r.status[p.Kind()] = st
		r.mu.Unlock()
		if rs, ok := p.(routeSource); ok && err == nil {
			r.SetRoutes(proxy.Kind(p.Kind()), rs.Routes())
		}
		if d, ok := p.(*Docker); ok && err == nil {
			r.SetHub(d.Hub())
		}
		for _, cand := range cands {
			if r.upsert(ctx, cand, now) {
				newOnes++
			}
		}
	}
	r.save(ctx)
	if newOnes > 0 {
		r.Hub.Publish("discovered", map[string]int{"new": newOnes})
	}
}

// upsert adds a candidate to the tray unless it is already a service or was
// dismissed. For a service it still refreshes the row: FixDockerChecks reads
// how its port is published now.
func (r *Runner) upsert(ctx context.Context, c Candidate, now time.Time) bool {
	ports, _ := json.Marshal(c.Ports)
	if c.Ports == nil {
		ports = []byte("[]")
	}
	var n int
	r.DB.QueryRowContext(ctx, `SELECT count(*) FROM services WHERE source=? AND source_ref=?`, c.Source, c.SourceRef).Scan(&n)
	if n > 0 {
		r.DB.ExecContext(ctx, `UPDATE discovered SET last_seen=?, url=?, image=?, ports=?, check_url=?, no_check=?, protected=?, unit=?, container=? WHERE source=? AND source_ref=?`,
			now.UnixMilli(), c.URL, c.Image, string(ports), c.CheckURL, c.NoCheck, c.Protected, c.Unit, c.Container, c.Source, c.SourceRef)
		return false
	}
	_, err := r.DB.ExecContext(ctx, `INSERT INTO discovered(name,url,grp,icon,source,source_ref,image,ports,first_seen,last_seen,check_url,no_check,protected,unit,container) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(source,source_ref) DO UPDATE SET last_seen=excluded.last_seen, url=excluded.url, image=excluded.image, ports=excluded.ports, check_url=excluded.check_url, no_check=excluded.no_check, protected=excluded.protected, unit=excluded.unit, container=excluded.container`,
		c.Name, c.URL, c.Group, c.Icon, c.Source, c.SourceRef, c.Image, string(ports), now.UnixMilli(), now.UnixMilli(), c.CheckURL, c.NoCheck, c.Protected, c.Unit, c.Container)
	if err != nil {
		return false
	}
	var first int64
	r.DB.QueryRowContext(ctx, `SELECT first_seen FROM discovered WHERE source=? AND source_ref=?`, c.Source, c.SourceRef).Scan(&first)
	return first == now.UnixMilli()
}

// ProviderKinds is Docker, systemd and every proxy kind: one card each.
var ProviderKinds = providerKinds()

func providerKinds() []string {
	out := []string{"docker", "systemd"}
	for _, k := range proxy.Kinds {
		out = append(out, string(k))
	}
	return out
}

func (r *Runner) Status() []ProviderStatus {
	s := r.Settings.Get().Discovery
	conf := map[string]settings.ProxyConf{
		"docker":  {Enabled: s.Docker.Enabled, Endpoint: s.Docker.Endpoint},
		"systemd": {Enabled: s.Systemd.Enabled, Endpoint: s.Systemd.Endpoint},
	}
	for _, k := range proxy.Kinds {
		conf[string(k)] = r.proxyConf(s, k)
	}
	// Looking for a proxy's labels asks Docker: not while holding the lock
	// that every page's services wait for.
	enabled := map[string]bool{}
	for _, k := range ProviderKinds {
		enabled[k], _ = r.enabled(k, conf[k].Enabled, conf[k].Endpoint)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []ProviderStatus
	for _, k := range ProviderKinds {
		st, ok := r.status[k]
		if !ok {
			st = ProviderStatus{Kind: k}
		}
		c := conf[k]
		st.Endpoint, st.User, st.HasSecret = c.Endpoint, c.User, c.Secret != ""
		st.Enabled = enabled[k]
		if !st.Enabled {
			st.Status = "off"
		} else if st.Status == "" {
			st.Status = "ok"
		}
		out = append(out, st)
	}
	return out
}

// SetStatus lets the demo report provider health without scanning.
func (r *Runner) SetStatus(st ProviderStatus) {
	r.mu.Lock()
	if r.status == nil {
		r.status = map[string]ProviderStatus{}
	}
	r.status[st.Kind] = st
	r.mu.Unlock()
}

// listKeep: what no scan has found for this long is gone. Long enough for a
// proxy or Docker that is down a few days not to empty the tray.
const listKeep = 7 * 24 * time.Hour

func List(ctx context.Context, db *sql.DB) ([]Discovered, error) {
	rows, err := db.QueryContext(ctx, `SELECT id,name,url,grp,icon,source,source_ref,image,ports,first_seen,check_url,no_check,protected,unit,container FROM discovered WHERE state='pending' AND last_seen>? ORDER BY first_seen DESC`, time.Now().Add(-listKeep).UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Discovered{}
	for rows.Next() {
		var d Discovered
		var ports string
		var first int64
		if err := rows.Scan(&d.ID, &d.Name, &d.URL, &d.Group, &d.Icon, &d.Source, &d.SourceRef, &d.Image, &ports, &first, &d.CheckURL, &d.NoCheck, &d.Protected, &d.Unit, &d.Container); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(ports), &d.Ports)
		if d.Ports == nil {
			d.Ports = []string{}
		}
		d.FirstSeen = time.UnixMilli(first)
		out = append(out, d)
	}
	return out, rows.Err()
}
