// Command farranest runs the Farranest hub: web UI, API, scheduler and notifications.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/farravid/farranest"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/auth"
	"github.com/farravid/farranest/internal/backup"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/config"
	"github.com/farravid/farranest/internal/configfile"
	"github.com/farravid/farranest/internal/demo"
	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/hostscan"
	"github.com/farravid/farranest/internal/httpapi"
	"github.com/farravid/farranest/internal/knowledge"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/memory"
	"github.com/farravid/farranest/internal/network"
	"github.com/farravid/farranest/internal/newversion"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/outside"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/proxmox"
	"github.com/farravid/farranest/internal/proxy"
	"github.com/farravid/farranest/internal/proxycheck"
	"github.com/farravid/farranest/internal/report"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/runbooks"
	"github.com/farravid/farranest/internal/schedule"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/statuspage"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
	"github.com/farravid/farranest/internal/widgets"
)

var version = "0.1.0-dev"

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "serve":
		if err := serve(); err != nil {
			fmt.Fprintln(os.Stderr, "farranest:", err)
			os.Exit(1)
		}
	case "healthcheck":
		os.Exit(healthcheck())
	case "restore":
		os.Exit(restore(os.Args[2:]))
	case "hash-password":
		fmt.Fprint(os.Stderr, "Password: ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		h, err := auth.HashPassword(strings.TrimRight(line, "\r\n"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(h)
	case "config":
		os.Exit(checkConfig(os.Args[2:], os.Stdout, os.Stderr))
	case "hostscan":
		os.Exit(runHostscan(os.Args[2:]))
	case "scanner":
		fmt.Fprintln(os.Stderr, "The network scanner is a separate binary: farranest-scanner (the farranest-scanner service in the compose file).")
		os.Exit(2)
	case "agent":
		fmt.Fprintln(os.Stderr, "The agent is a separate binary: farranest-agent (deploy/agent/install.sh).")
		os.Exit(2)
	case "version", "--version":
		fmt.Println(version)
	default:
		fmt.Fprintf(os.Stderr, "usage: farranest [serve|healthcheck|restore FILE|config validate FILE|hash-password|hostscan --out PATH|version]\n")
		os.Exit(2)
	}
}

// checkConfig checks a configuration file without applying it or needing a
// running Farranest: for a person before they commit it, or for their CI.
func checkConfig(args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 || args[0] != "validate" {
		fmt.Fprintln(stderr, "usage: farranest config validate FILE")
		return 2
	}
	f, problems := configfile.Read(args[1], nil)
	for _, p := range problems {
		at := args[1]
		if p.Line > 0 {
			at = fmt.Sprintf("%s:%d", at, p.Line)
		}
		if p.Entry != "" {
			at += ": " + p.Entry
		}
		fmt.Fprintf(stderr, "%s: %s\n", at, p.Message)
	}
	if len(problems) > 0 {
		return 1
	}
	fmt.Fprintf(stdout, "%s is valid: %s\n", args[1], f.Summary())
	return 0
}

// restore replaces the database with a copy made by Settings › Backup and
// restore. It runs with the hub stopped and the hub's environment (data
// directory and FARRANEST_SECRET_KEY), so it can check the key before
// replacing anything.
func restore(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: farranest restore FILE")
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "farranest restore:", err)
		return 1
	}
	if cfg.EphemeralKey {
		fmt.Fprintln(os.Stderr, "farranest restore: set FARRANEST_SECRET_KEY to the key of the Farranest that made the copy")
		return 1
	}
	box, err := secrets.New(cfg.Keys, cfg.PreviousKeys...)
	if err != nil {
		fmt.Fprintln(os.Stderr, "farranest restore:", err)
		return 1
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		fmt.Fprintln(os.Stderr, "farranest restore:", err)
		return 1
	}
	m, prev, err := backup.Restore(context.Background(), cfg.DataDir, args[0], version, box, time.Now())
	if err != nil {
		fmt.Fprintln(os.Stderr, "farranest restore:", err)
		return 1
	}
	fmt.Printf("Restored the copy made by Farranest %s on %s.\n", m.Version, m.CreatedAt.Format(time.RFC3339))
	if prev != "" {
		fmt.Printf("The database it replaced is kept in %s.\n", prev)
	}
	fmt.Println("Sessions were cleared: everyone signs in again. Users, passwords and API keys are now those of the copy; revoke again any key revoked after it was made.")
	fmt.Println("Start Farranest again; it updates the database if the copy is from an older version.")
	return 0
}

// runHostscan runs on the host (systemd timer, as root) and writes the list of
// systemd services listening on a port for the systemd discovery provider.
func runHostscan(args []string) int {
	fs := flag.NewFlagSet("hostscan", flag.ContinueOnError)
	out := fs.String("out", "/var/lib/farranest/hostscan.json", "where to write the report")
	proc := fs.String("proc", "/proc", "root of /proc")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rep, err := hostscan.Scan(*proc)
	if err != nil {
		fmt.Fprintln(os.Stderr, "farranest hostscan:", err)
		return 1
	}
	if err := hostscan.WriteAtomic(*out, rep); err != nil {
		fmt.Fprintln(os.Stderr, "farranest hostscan:", err)
		return 1
	}
	fmt.Printf("%d services with listening ports → %s\n", len(rep.Units), *out)
	return 0
}

// healthcheck lets the distroless image run a Docker HEALTHCHECK without a shell.
func healthcheck() int {
	addr := os.Getenv("FARRANEST_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 1
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + net.JoinHostPort(host, port) + "/api/v1/healthz")
	if err != nil {
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return 1
	}
	return 0
}

func serve() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(log)
	if cfg.EphemeralKey {
		log.Warn("demo mode without FARRANEST_SECRET_KEY: using a temporary key; stored secrets will not survive a restart")
	}
	if len(cfg.WideTrustedProxies) > 0 {
		log.Warn("FARRANEST_TRUSTED_PROXIES has wide networks: any address in them can set X-Forwarded-For and pose as another client to the login limits and the audit log; use the proxy's own IP", "networks", cfg.WideTrustedProxies)
	}
	if cfg.ShortKey {
		log.Warn("FARRANEST_SECRET_KEY has fewer than 32 characters: it still works, but change it for 32 random bytes (openssl rand -base64 32), with the current one in FARRANEST_SECRET_KEY_PREVIOUS for one start; see the configuration docs")
	}
	if !cfg.CookieSecure {
		log.Warn("FARRANEST_COOKIE_SECURE=false: session cookies travel over plain HTTP; use only for local testing")
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	lock, err := store.Lock(cfg.DataDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	backup.CleanTemp(cfg.DataDir)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	box, err := secrets.New(cfg.Keys, cfg.PreviousKeys...)
	if err != nil {
		return err
	}
	set, err := settings.Load(ctx, st, box, cfg.DockerHost)
	if err != nil {
		return err
	}
	if err := resealSecrets(ctx, st, box, set, cfg.Demo, log); err != nil {
		return err
	}
	if err := warnAmbiguousActors(ctx, st.DB, log); err != nil {
		return err
	}
	// The AI agents' profiles: their prompts and connections (page "Agentes").
	prof := &perfiles.Store{DB: st.DB, Lang: func() string { return set.Get().General.Lang() }}
	if err := prof.Load(ctx); err != nil {
		return fmt.Errorf("agent profiles: %w", err)
	}
	hub := events.NewHub()
	out := outbound.New()
	out.SetAirgap(set.Get().Airgap)
	set.OnChange(func(a settings.All) { out.SetAirgap(a.Airgap) })

	if cfg.Demo {
		seeded, err := demo.Seed(ctx, st.DB, set, time.Now())
		if err != nil {
			return fmt.Errorf("demo seed: %w", err)
		}
		if seeded {
			log.Info("demo data created")
		} else {
			log.Info("demo mode: keeping existing data")
		}
	}

	docker := dockerapi.New(set.Get().Docker.Endpoint)
	set.OnChange(func(a settings.All) { docker.SetEndpoint(a.Docker.Endpoint) })
	disp := notify.NewDispatcher(set, out, cfg.Demo, log)
	disp.Store = st
	auditLog := audit.New(st.DB, hub)
	authMgr := auth.NewManager(st.DB, box, cfg.CookieSecure, cfg.Keys.MAC())

	checker := uptime.NewChecker(docker)
	checker.Forbidden = func() []string {
		return []string{set.Get().Docker.Endpoint, cfg.DockerHost, cfg.DockerOpsHost, cfg.DockerPruneHost, cfg.DockerUpdaterHost}
	}
	checker.RDAP = &uptime.RDAP{Out: out}
	out.AddSource(checker.RDAP.Destinations)
	checker.Reveal = set.Reveal
	probe := checker.Probe
	if cfg.Demo {
		probe = demo.Prober()
	}
	// The proxy self-check needs no wiring when there are no proxies (demo, unix socket).
	proxies := proxyEndpoints(cfg, set)
	base := probe
	probe = func(ctx context.Context, c uptime.Config) uptime.Observation {
		if c.Type == "proxies" {
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			o := proxycheck.Observe(ctx, proxies)
			o.At = time.Now()
			return o
		}
		return base(ctx, c)
	}
	// Proxmox VE: read every 30 s; its monitors read the last answer.
	px := &proxmox.Service{DB: st.DB, Settings: set, Out: out, Hub: hub, Log: log}
	if cfg.Demo {
		demo.ProxmoxDemo(ctx, set, px)
	}
	out.AddSource(px.Destinations)
	var pxMu sync.Mutex
	pxConf := set.Get().Proxmox
	set.OnChange(func(a settings.All) {
		// Only its own section reads the token's privileges again at once.
		pxMu.Lock()
		changed := a.Proxmox != pxConf
		pxConf = a.Proxmox
		pxMu.Unlock()
		if changed {
			px.Trigger()
		}
	})
	withPVE := probe
	probe = func(ctx context.Context, c uptime.Config) uptime.Observation {
		if c.Type == "pve" {
			return px.Observe(c)
		}
		return withPVE(ctx, c)
	}
	rev := review.New(st.DB, hub)
	agents := newAgents(set, prof, out)
	fl := &fleet.Fleet{DB: st.DB, Hub: hub, Audit: auditLog, Review: rev, Settings: set, Box: box, Log: log, Demo: cfg.Demo, Agents: agents, AgentDist: cfg.AgentDist, DockerAPI: checker.Forbidden, Restarts: &checker.Restarts}
	location := func() *time.Location { return schedule.Location(set.Get().General.Timezone) }
	engine := &uptime.Engine{
		Location: location,
		DB:       st.DB, Hub: hub, Notifier: disp, Probe: fl.Prober(probe), Log: log,
		Self:         &uptime.SelfCheck{Target: func() string { return set.Get().General.SelfCheckTarget }, Host: fl.LocalNetwork},
		PublicURL:    func() string { return set.Get().General.PublicURL },
		HostPower:    fl.HostPower,
		Seal:         set.Seal,
		Reveal:       set.Reveal,
		CanCheckFrom: fl.CanCheckFrom,
	}
	if cfg.Demo {
		engine.Self = nil
	}
	if err := engine.Start(ctx); err != nil {
		return err
	}
	fl.Engine = engine
	if !cfg.Demo && proxycheck.Configured(proxies) {
		ensureProxyMonitor(ctx, engine, log)
	}
	if !cfg.Demo {
		var ops *dockerapi.Client
		if cfg.DockerOpsHost != "" {
			ops = dockerapi.New(cfg.DockerOpsHost)
		}
		fl.Host = fleet.NewHostDocker(docker, ops)
	}
	if err := fl.Start(ctx); err != nil {
		return err
	}
	px.Engine, px.Audit = engine, auditLog
	px.Machines = func() []proxmox.MachineRef { return machineRefs(fl.Named()) }
	if cfg.Demo {
		if err := demo.SeedFleet(ctx, fl, time.Now()); err != nil {
			return fmt.Errorf("demo machines: %w", err)
		}
	}
	listenRetry(ctx, log, "local agent", cfg.AgentSocket,
		"This host's agent pairs through it once sudo sh deploy/agent/install.sh --local has set up its folder; agents on other machines are not affected.",
		func() error { return fl.ListenUnix(ctx, cfg.AgentSocket) }, time.Second, 30*time.Second)
	out.AddSource(engine.Destinations)

	disc := &discovery.Runner{DB: st.DB, Hub: hub, Settings: set, Docker: docker, Out: out, Log: log, Demo: cfg.Demo,
		ProxyDeps: proxy.Deps{HTTP: gated(out, "discovery:proxy", false, 15*time.Second)}}
	if !cfg.Demo {
		if err := disc.Restore(ctx); err != nil {
			log.Warn("proxy routes of the last run", "err", err)
		}
	}
	out.AddSource(disc.Destinations)
	weather := &widgets.Weather{Settings: set, Out: out}
	out.AddSource(weather.Outbound)
	out.AddSource(func() []outbound.Destination {
		a := set.Get()
		d := aiDestinations(set)
		if a.Auth.OIDC.Enabled {
			d = append(d, outbound.Destination{ID: "oidc", Destination: outbound.Host(a.Auth.OIDC.Issuer), Purpose: "Sign-in with OIDC", Module: "auth", Enabled: true})
		}
		return d
	})
	if cfg.Demo {
		weather.Demo = demo.Weather
		demo.ProviderStatus(disc)
		go demo.RunPushes(ctx, engine)
	}

	nv := &newversion.Checker{
		Current: version, URL: newversion.LatestURL, Client: gated(out, "newversion", true, 15*time.Second), Demo: cfg.Demo,
		Enabled: func() bool { return set.Get().VersionCheck }, Airgapped: func() bool { return set.Get().Airgap },
	}
	out.AddSource(func() []outbound.Destination {
		return []outbound.Destination{{ID: "newversion", Destination: "api.github.com", Purpose: "Check for a new Farranest version (once a day)", Module: "system", Optional: true, Enabled: set.Get().VersionCheck && !cfg.Demo, URL: newversion.LatestURL}}
	})

	confFile := &configfile.Service{Path: cfg.ConfigPath, Store: st, Engine: engine, Settings: set, Notify: disp.Send, Audit: auditLog, Hub: hub, Log: log,
		Machines: func() []configfile.Machine {
			var out []configfile.Machine
			local := fl.LocalID()
			for _, m := range fl.Named() {
				out = append(out, configfile.Machine{ID: m.ID, MonitorID: m.MonitorID, Name: m.Name, Local: m.ID == local})
			}
			return out
		}}
	if err := confFile.Start(ctx); err != nil {
		return err
	}

	marks := &handsoff.Marks{DB: st.DB, Containers: func() []handsoff.Container { return markable(fl.Containers(0)) }}
	srv := &httpapi.Server{
		Stopping: ctx, HandsOff: marks,
		Cfg: cfg, Store: st, Settings: set, Auth: authMgr, Audit: auditLog, Hub: hub, Engine: engine,
		Discovery: disc, Notify: disp, Out: out, Weather: weather, Fleet: fl, Review: rev,
		Proxmox: px, ConfigFile: confFile, Dist: farranest.Dist(), AgentScript: farranest.AgentScript, Version: version, NewVersion: nv, Log: log,
	}
	status, err := statuspage.New(&statuspage.Server{Addr: cfg.StatusAddr, DB: st.DB, Views: engine.Views, Settings: set.Get, Log: log}, farranest.StatusAssets())
	if err != nil {
		return err
	}
	defer status.Close()
	srv.StatusPage = status
	know := &knowledge.Store{Docs: farranest.Docs(), Dir: filepath.Join(cfg.DataDir, "skills"), Off: func() []string { return set.Get().Skills.Off }}
	if cfg.Demo {
		if err := demo.SeedSkills(know); err != nil {
			return err
		}
	}
	srv.Knowledge = know
	mem := &memory.Memory{DB: st.DB, Agents: agents, Publish: hub.Publish, Log: log}
	srv.Memory = mem
	disp.Payloads = srv.AlertPayloads
	srv.Backup = &backup.Auto{DB: st.DB, DataDir: cfg.DataDir, Version: version, Box: box, Log: log,
		Conf: func() settings.SelfBackup { return set.Get().SelfBackup }}
	srv.Report = &report.Monthly{Store: st, Engine: engine, Backups: func() []fleet.JobView { return fl.Jobs("backup") }, Settings: set, Notify: disp, Log: log}
	if !cfg.Demo && cfg.DockerPruneHost != "" {
		srv.Prune = dockerapi.New(cfg.DockerPruneHost)
	}
	disc.After = func(ctx context.Context) {
		srv.FixDockerChecks(ctx)
		srv.FixLoginChecks(ctx)
		srv.LinkProxyRoutes(ctx)
		srv.AutoIncorporate(ctx)
	}

	// Phase 5: updates. Registries are only asked once the person turns it on.
	d := deps{cfg: cfg, st: st, set: set, agents: agents, prof: prof, mem: mem, out: out, fl: fl, disc: disc, engine: engine, px: px,
		doer: srv, hub: hub, disp: disp, audit: auditLog, rev: rev, marks: marks, log: log}
	upds := newUpdates(ctx, d)
	srv.Updates = upds
	srv.Edits = newEdits(cfg.ReadOnly, fl, engine, upds, auditLog, disp, log)

	// Phase 4: devices on the LAN, fed by farranest-scanner over its own socket.
	netw := &network.Service{DB: st.DB, Hub: hub, Notify: disp, Review: rev, Audit: auditLog, Settings: set, Log: log,
		PublicURL: func() string { return set.Get().General.PublicURL }, InMaintenance: engine.MaintenanceAll}
	if err := netw.Start(ctx); err != nil {
		return err
	}
	if cfg.Demo {
		demo.RunNetwork(ctx, netw)
	} else {
		listenRetry(ctx, log, "farranest-scanner", cfg.ScannerSocket,
			"Its folder must be writable by user 65532: the compose file's farranest-scanner volume is.",
			func() error { return netw.ListenUnix(ctx, cfg.ScannerSocket) }, time.Second, 30*time.Second)
	}
	srv.Network = netw
	d.netw = netw

	// Phase 3: runbooks and MCP act only through srv.Do (docs/architecture/api.md).
	rn := &runbooks.Runner{DB: st.DB, Doer: srv, Log: log, Location: location,
		Publish: hub.Publish,
		Audit: func(ctx context.Context, actor, action, target, summary string) {
			auditLog.Record(ctx, actor, action, target, summary, nil)
		}}
	rn.ReadOnly = cfg.ReadOnly
	mcpSrv := &mcp.Server{Doer: srv, Version: version, PublicURL: func() string { return set.Get().General.PublicURL }, Catalog: know.Catalog, HandsOff: marks}
	outsideSvc := &outside.Service{House: mcpSrv, DB: st.DB, Box: box, Out: out, PublicURL: func() string { return set.Get().General.PublicURL }}
	out.AddSource(outsideSvc.Destinations)
	if cfg.Demo {
		outsideSvc.Demo = demo.OutsideAnswer
		demo.SeedOutside(ctx, outsideSvc)
	}
	srv.Outside = outsideSvc
	srv.Agents = prof
	// The chat agent's tools are the MCP tools of whoever asks.
	srv.AgentTools = func(c caller.Caller) []string {
		var names []string
		for _, d := range mcpSrv.Defs(c) {
			names = append(names, d.Name)
		}
		return names
	}
	// Phase 6: the in-panel chat uses the same MCP tools as the person chatting.
	d.tools = outsideSvc
	chatSvc, chatStart := newChat(ctx, d)
	chatSvc.StopCommand = srv.StopChatCommand
	srv.TestAI = aiTester(d)
	// Phase 7: the homelab map.
	hl := newHomelab(d)
	d.homelab = hl
	mapSvc := newMap(d)
	srv.Map = mapSvc
	// Phase 8: the autopilot. Flows that act on their own ask it first.
	pl := newPilot(ctx, d)
	d.pl = pl
	srv.Pilot = pl
	upds.Gate = pl
	pl.Running = upds.PilotRunActive
	vig := newVigilante(d)
	house := newReview(d)
	srv.HouseReview = house
	if cfg.Demo {
		demo.SeedHouseReview(ctx, st, time.Now())
		demo.SeedNotes(ctx, st.DB, time.Now())
	}
	fixDocker := disc.After
	disc.After = func(ctx context.Context) {
		fixDocker(ctx)
		pl.RestoreReturned(ctx)
	}
	srv.AddRoutes(partRoutes(rn, mcpSrv, chatSvc, hl, pl)...)
	// Everything that calls srv.Do starts after the last AddRoutes: the first
	// call builds the route table, and routes added later would never be served.
	rn.Start(ctx)
	if err := srv.Edits.Start(ctx); err != nil {
		return err
	}
	srv.RecoverApprovals(ctx)
	chatSvc.Recover(ctx)
	chatStart(ctx)
	hl.Start(ctx)
	go mapSvc.Start(ctx)
	pl.Start(ctx)
	// After the pilot closed its interrupted items (it needs who decided).
	rev.Reopen(ctx)
	vig.Start(ctx)
	go mem.Start(ctx)
	go house.Start(ctx)

	go disp.Run(ctx)
	go srv.Backup.Run(ctx)
	go srv.Report.Run(ctx)
	go nv.Run(ctx, func(msg string, err error) { log.Info(msg, "err", err) })
	go disp.RunHeartbeat(ctx)
	go disc.Run(ctx)
	go px.Run(ctx)

	hs := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		// No WriteTimeout: the SSE stream stays open.
	}
	upds.Start(ctx)
	if cfg.Demo {
		// The demo's first check as soon as atlas's containers are in.
		go func() {
			for i := 0; i < 40 && len(fl.Containers(0)) == 0; i++ {
				time.Sleep(250 * time.Millisecond)
			}
			upds.CheckNow()
			demo.SeedCommand(ctx, st.DB, rev, srv, time.Now())
		}()
	}
	ln, err := listen(cfg.Addr, set, status)
	if err != nil {
		return err
	}
	errc := make(chan error, 1)
	go func() {
		log.Info("farranest listening", "addr", cfg.Addr, "demo", cfg.Demo, "readOnly", cfg.ReadOnly, "version", version)
		errc <- hs.Serve(ln)
	}()
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Docker kills Farranest 10 s after the signal. A container being recreated
	// has its old one stopped: let it finish, or put it back.
	began := time.Now()
	uctx, ucancel := context.WithDeadline(context.Background(), began.Add(8*time.Second))
	defer ucancel()
	hs.Shutdown(sctx)
	chatSvc.Wait(sctx)
	updated := make(chan struct{})
	go func() {
		upds.Wait()
		close(updated)
	}()
	select {
	case <-updated:
	case <-uctx.Done():
		log.Warn("stopping with an update under way: the next start goes on with it")
	}
	// After the updates, which send notices too.
	nctx, stop := context.WithTimeout(context.Background(), min(3*time.Second, time.Until(began.Add(9500*time.Millisecond))))
	defer stop()
	disp.Stop(nctx)
	return nil
}

// listen opens the panel's port and only then lets the public status page open
// its own: with the same port in both settings the page is the one that fails,
// which Settings shows, and the panel still starts.
func listen(addr string, set *settings.Service, status *statuspage.Server) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	set.OnChange(func(settings.All) { status.Apply() })
	status.Apply()
	return ln, nil
}

// arraySchema turns the runbooks package's "X[]" into the registry's "[]X".
func arraySchema(name string) string {
	if strings.HasSuffix(name, "[]") {
		return "[]" + strings.TrimSuffix(name, "[]")
	}
	return name
}

// proxyEndpoints are the proxies the self-check probes. The updater proxy has a
// default address but is an optional compose profile: probing it while in-place
// updates are off would leave the check inconclusive on every default install.
func proxyEndpoints(cfg *config.Config, set *settings.Service) proxycheck.Endpoints {
	return proxycheck.Endpoints{
		Read:  func() string { return set.Get().Docker.Endpoint },
		Ops:   func() string { return cfg.DockerOpsHost },
		Prune: func() string { return cfg.DockerPruneHost },
		Updater: func() string {
			if !set.Get().Updates.InPlace {
				return ""
			}
			return cfg.DockerUpdaterHost
		},
	}
}

// ensureProxyMonitor creates the monitor that probes the Docker socket proxies
// (internal/proxycheck): 30 minutes apart, confirmed by a second reading.
func ensureProxyMonitor(ctx context.Context, engine *uptime.Engine, log *slog.Logger) {
	for _, v := range engine.Views() {
		if v.Type == "proxies" {
			return
		}
	}
	_, err := engine.Create(ctx, uptime.Config{
		Name: "Docker proxy permissions", Type: "proxies", Target: "docker", System: true, Notify: true,
		Interval: 1800, Retries: 2, RetryInterval: 60,
	})
	if err != nil {
		log.Warn("Docker proxies monitor", "err", err)
	}
}
