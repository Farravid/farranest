// Package demo fills an empty database with a believable homelab and replaces
// real probes with a simulator (FARRANEST_DEMO=1). Nothing leaves the machine.
package demo

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/auth"
	"github.com/farravid/farranest/internal/catalog"
	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/proxy"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/uptime"
	"github.com/farravid/farranest/internal/widgets"
)

// HermesKey is the demo API key for the agent (scopes read, logs, restart, update).
const HermesKey = "farranest_hermes01_demo-hermes-key"

const (
	User     = "admin"
	Password = "farranest-demo"
)

type profile struct {
	group, name, icon, url, typ, target, keyword string
	latency                                      float64
	behaviour                                    string // ok, degraded, down, maintenance, blips, tls-expiring, retired
	parent                                       string
	description                                  string
	service                                      bool
	login                                        string // what a person said on the card about its sign-in
	// ref is the service's compose project/service on atlas's simulated
	// Docker (newHost); "" for an app that is not a container there, which
	// the demo adds by hand. The pilot archives a Docker service whose ref
	// Docker no longer lists, so every ref must exist in newHost.
	ref             string
	pushToken       string
	interval, grace int
	// from is the machine whose agent makes the check; SeedFleet sets it, once
	// the machine exists.
	from string
}

var profiles = []profile{
	{group: catalog.Media, name: "Jellyfin", icon: "jellyfin", url: "https://jellyfin.home.arpa", keyword: "Jellyfin", latency: 38, behaviour: "ok", description: "Movies and TV shows", service: true, ref: "media/jellyfin"},
	{group: catalog.Media, name: "Sonarr", icon: "sonarr", url: "https://sonarr.home.arpa", latency: 52, behaviour: "ok", description: "TV shows", service: true, ref: "media/sonarr"},
	{group: catalog.Media, name: "Radarr", icon: "radarr", url: "https://radarr.home.arpa", latency: 61, behaviour: "degraded", description: "Movies", service: true, ref: "media/radarr"},
	{group: catalog.Media, name: "Prowlarr", icon: "prowlarr", url: "https://prowlarr.home.arpa", latency: 44, behaviour: "ok", description: "Indexers", service: true, ref: "media/prowlarr"},
	{group: catalog.Media, name: "qBittorrent", icon: "qbittorrent", url: "https://qbittorrent.home.arpa", latency: 29, behaviour: "blips", description: "Downloads", service: true, ref: "media/qbittorrent"},
	{group: catalog.Media, name: "Navidrome", icon: "navidrome", url: "https://music.home.arpa", latency: 33, behaviour: "maintenance", description: "Music", service: true, ref: "media/navidrome"},
	{group: catalog.Files, name: "Immich", icon: "immich", url: "https://photos.home.arpa", latency: 75, behaviour: "ok", description: "Phone photos", service: true, ref: "photos/immich-server"},
	{group: catalog.Files, name: "Nextcloud", icon: "nextcloud", url: "https://cloud.home.arpa", latency: 140, behaviour: "ok", description: "Files and calendar", login: "Authelia", service: true, ref: "files/nextcloud"},
	{group: catalog.Files, name: "Paperless-ngx", icon: "paperless-ngx", url: "https://paperless.home.arpa", keyword: "Paperless", latency: 58, behaviour: "down", description: "Scanned documents", service: true, ref: "files/paperless"},
	{group: catalog.Files, name: "Syncthing", icon: "syncthing", url: "https://syncthing.home.arpa", latency: 22, behaviour: "ok", description: "File sync", service: true, ref: "files/syncthing"},
	{group: catalog.Network, name: "AdGuard Home", icon: "adguard", url: "https://adguard.home.arpa", latency: 12, behaviour: "ok", description: "DNS and ad blocking", service: true, ref: "network/adguardhome"},
	{group: catalog.Network, name: "Caddy", icon: "caddy", url: "https://caddy.home.arpa", latency: 9, behaviour: "ok", description: "Reverse proxy", service: true, ref: "network/caddy"},
	{group: catalog.Network, name: "UniFi Network", icon: "unifi", url: "https://unifi.home.arpa:8443", latency: 47, behaviour: "ok", description: "Wi-Fi and switches", service: true},
	{group: catalog.Home, name: "Home Assistant", icon: "home-assistant", url: "https://ha.home.arpa", latency: 31, behaviour: "ok", parent: "Proxmox VE", description: "Automations", service: true, ref: "home/homeassistant"},
	{group: catalog.Home, name: "Zigbee2MQTT", icon: "zigbee2mqtt", url: "https://z2m.home.arpa", latency: 26, behaviour: "ok", description: "Zigbee sensors", service: true, ref: "home/zigbee2mqtt"},
	{group: catalog.Home, name: "Mosquitto", icon: "mosquitto", url: "", typ: "tcp", target: "mqtt.home.arpa:1883", latency: 3, behaviour: "ok", description: "MQTT broker", service: true, ref: "home/mosquitto"},
	{group: catalog.Infra, name: "Proxmox VE", icon: "proxmox", url: "https://pve.home.arpa:8006", latency: 18, behaviour: "ok", description: "Virtualization", service: true},
	{group: catalog.Infra, name: "TrueNAS", icon: "truenas", url: "https://nas.home.arpa", latency: 64, behaviour: "ok", description: "Storage", service: true},
	{group: catalog.Infra, name: "Forgejo", icon: "forgejo", url: "https://git.home.arpa", latency: 41, behaviour: "ok", description: "Git repositories", service: true, ref: "infra/forgejo"},
	{group: catalog.Security, name: "Vaultwarden", icon: "vaultwarden", url: "https://vault.home.arpa", latency: 27, behaviour: "ok", description: "Passwords", service: true, ref: "infra/vaultwarden"},
	{group: catalog.Infra, name: "Grafana", icon: "grafana", url: "https://grafana.home.arpa", latency: 88, behaviour: "ok", description: "Dashboards", service: true, ref: "infra/grafana"},
	{name: "Nightly backup (restic)", typ: "push", latency: 0, behaviour: "ok", pushToken: "demo-restic-nightly", interval: 86400, grace: 3600},
	{name: "Hermes (AI agent)", typ: "push", latency: 0, behaviour: "ok", pushToken: "demo-hermes-heartbeat", interval: 300, grace: 120},
	{name: "*.home.arpa certificate", typ: "tls", target: "home.arpa:443", latency: 21, behaviour: "tls-expiring"},
	{name: "Local DNS", typ: "dns", target: "home.arpa", latency: 2, behaviour: "ok"},
	// Its container was removed a few minutes ago: retired, no alert.
	{group: catalog.Tools, name: "Mealie", icon: "mealie", url: "https://recipes.home.arpa", typ: "docker", target: "mealie", latency: 4, behaviour: "retired", description: "Recipes", service: true, ref: "tools/mealie"},
	{name: "example.com domain", typ: "domain", target: "example.com", behaviour: "ok"},
	// Both listen on their machine's loopback only. Tower is switched off.
	{name: "Ollama API", url: "http://127.0.0.1:11434/api/version", latency: 4, behaviour: "ok", from: "atlas"},
	{name: "Sunshine on tower", typ: "tcp", target: "127.0.0.1:47990", latency: 1, behaviour: "ok", from: "tower"},
}

// demoStatusItems is the public status page of the demo: what the family uses,
// under names they know.
func demoStatusItems(now time.Time) []settings.StatusItem {
	var out []settings.StatusItem
	for _, x := range [][3]string{
		{"Jellyfin", "Movies and shows", "At home"},
		{"Navidrome", "Music", "At home"},
		{"Home Assistant", "Lights and heating", "At home"},
		{"Immich", "Photos", "Files"},
		{"Nextcloud", "Shared files", "Files"},
		{"Paperless-ngx", "Scanned documents", "Files"},
		{"Vaultwarden", "Passwords", "Files"},
	} {
		for i := range profiles {
			if profiles[i].name == x[0] {
				out = append(out, settings.StatusItem{MonitorID: int64(i + 1), Name: x[1], Group: x[2], Since: now})
			}
		}
	}
	return out
}

// demoDomainExpiry: the demo domain stays registered for about seven months.
func demoDomainExpiry(now time.Time) (time.Time, string) {
	exp := now.Add(214 * 24 * time.Hour).UTC().Truncate(24 * time.Hour)
	return exp, "The domain is registered until " + exp.Format("2006-01-02")
}

// The checks' messages, worded as internal/uptime writes them so the l10n
// catalog translates them too.
const (
	msgLimited   = "Answers 429 (Too Many Requests): the service is up, but limited"
	msgLoginWall = "Answers with the Authelia login page instead of the service"
	msgGone      = "The container no longer exists in Docker"
	msgCert      = "Certificate expires in 9 days"
	msgRefused   = "Connection refused: the port is closed"
)

// source is how the service was found: Docker for a container, by hand
// for the rest.
func (p profile) source() string {
	if p.ref == "" {
		return "manual"
	}
	return "docker"
}

func scopes(s []string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func byName(name string) *profile {
	for i := range profiles {
		if profiles[i].name == name {
			return &profiles[i]
		}
	}
	return nil
}

// Seed writes the demo dataset into an empty database. It returns false when
// the database already has users (a restart keeps the earlier demo state).
func Seed(ctx context.Context, db *sql.DB, st *settings.Service, now time.Time) (bool, error) {
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&n); err != nil || n > 0 {
		return false, err
	}
	hash, err := auth.HashPassword(Password)
	if err != nil {
		return false, err
	}
	tok, _ := st.Seal(settings.FieldNtfyToken, "tk_demo_token")
	if _, err := st.Update(ctx, func(a *settings.All) error {
		a.General.PublicURL = "https://farranest.home.arpa"
		a.Weather = settings.Weather{Enabled: true, Latitude: 38.72, Longitude: -9.14, Label: "Lisbon", Units: "metric"}
		a.Notifications.Ntfy = settings.Ntfy{Enabled: true, Server: "https://ntfy.home.arpa", Topic: "farranest-alerts", Token: tok}
		a.Discovery.Proxies = []settings.ProxyConf{{Kind: string(proxy.Caddyfile), Enabled: true, Endpoint: "/host/caddy/Caddyfile"}}
		a.Discovery.Systemd = settings.ProviderConf{Enabled: true, Endpoint: "/host/farranest/hostscan.json"}
		a.Notifications.Webhook = settings.Webhook{Enabled: true, URL: "http://n8n:5678/webhook/farranest", IncludeLogs: true, LogLines: 30}
		chat, _ := st.Seal(settings.FieldShoutrrrURL, "telegram://123456:DEMOTOKENabcdefghijklmnopqrstuvwxyz012@telegram?chats=-1001")
		a.Notifications.Shoutrrr = []settings.ShoutrrrConf{{ID: "demo-telegram", Name: "Telegram", URL: chat, Enabled: true}}
		// Phase 5: updates on, with the pretend git host and registry of updates.go.
		u := settings.DefaultUpdates()
		u.Enabled, u.InPlace, u.VerifySeconds, u.DeployTimeoutSeconds = true, true, 60, 300
		gitTok, _ := st.Seal(settings.FieldGitToken, "git_demo_token")
		regPass, _ := st.Seal(settings.FieldRegistryPassword, "ghcr_demo_password")
		u.Git = settings.Git{Provider: settings.GitProviderGitea, URL: "https://git.home.arpa", Token: gitTok, Repos: []settings.UpdateRepo{{Repo: "alex/homelab", Branch: "main", HostPath: "/srv/stacks", RepoPath: "stacks"}}}
		u.Registries = []settings.RegistryCred{{Host: "ghcr.io", Username: "alex", Password: regPass}}
		a.Updates = u
		// The status page is ready but off, as in a new install.
		a.StatusPage = settings.StatusPage{Title: "Home services", Items: demoStatusItems(now)}
		a.Setup.Completed = true
		return nil
	}); err != nil {
		return false, err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	ms := now.UnixMilli()
	if _, err := tx.ExecContext(ctx, `INSERT INTO users(username,password_hash,role,language,scopes,created_at) VALUES(?,?,?,?,?,?)`, User, hash, "admin", "en", scopes(auth.RoleScopes("admin")), ms); err != nil {
		return false, err
	}
	// A read-only person, and the agent's key: read, logs, restart and update, never destructive.
	tx.ExecContext(ctx, `INSERT INTO users(username,password_hash,role,language,scopes,created_at) VALUES(?,?,?,?,?,?)`, "guest", hash, "viewer", "en", scopes(auth.RoleScopes("viewer")), now.Add(-15*24*time.Hour).UnixMilli())
	prefix, secret, _ := strings.Cut(strings.TrimPrefix(HermesKey, "farranest_"), "_")
	tx.ExecContext(ctx, `INSERT INTO api_keys(name,prefix,secret_hash,scopes,created_at,created_by,last_used_at) VALUES(?,?,?,?,?,?,?)`,
		"hermes", prefix, auth.KeyHash(secret), scopes([]string{"read", "logs", "restart", "update"}), now.Add(-12*24*time.Hour).UnixMilli(), User, now.Add(-3*time.Minute).UnixMilli())

	ids := map[string]int64{}
	for i, p := range profiles {
		id := int64(i + 1)
		ids[p.name] = id
	}
	rng := rand.New(rand.NewPCG(42, 7))
	hb, _ := tx.PrepareContext(ctx, `INSERT INTO heartbeats(monitor_id,t,status,latency,message) VALUES(?,?,?,?,?)`)
	ru, _ := tx.PrepareContext(ctx, `INSERT INTO rollups(monitor_id,res,t,n,lat_min,lat_avg,lat_max,up_n,degraded_n,down_n,other_n) VALUES(?,?,?,?,?,?,?,?,?,?,?)`)
	defer hb.Close()
	defer ru.Close()

	for i, p := range profiles {
		id := ids[p.name]
		cfg := uptime.Config{ID: id, Name: p.name, Type: "http", Target: p.url, Keyword: p.keyword, Notify: true, Tags: []string{}}
		if p.typ != "" {
			cfg.Type, cfg.Target = p.typ, p.target
		}
		if cfg.Type == "push" {
			cfg.Interval, cfg.Grace = p.interval, p.grace
		}
		if p.parent != "" {
			cfg.ParentIDs = []int64{ids[p.parent]}
		}
		var sid *int64
		if p.service {
			v := int64(i + 1)
			sid = &v
			cfg.ServiceID = sid
		}
		cfg.ApplyDefaults()
		state := uptime.State{Status: uptime.StatusUp, Since: now.Add(-time.Duration(3+rng.IntN(20)) * 24 * time.Hour), Notified: uptime.StatusUp, LastCheck: now.Add(-25 * time.Second)}
		lat := p.latency
		state.LatencyMs = &lat
		state.LastMessage = "Answers 200"
		switch p.behaviour {
		case "degraded":
			state.Status, state.Notified, state.Since = uptime.StatusDegraded, uptime.StatusDegraded, now.Add(-3*time.Hour)
			state.IncidentStart, state.LastMessage = state.Since, msgLimited
		case "down":
			state.Status, state.Notified, state.Since = uptime.StatusDown, uptime.StatusDown, now.Add(-42*time.Minute)
			state.IncidentStart, state.LastMessage = state.Since, msgLoginWall
		case "maintenance":
			state.InMaintenance = true
		case "retired":
			state.Status, state.Notified, state.Since = uptime.StatusRetired, uptime.StatusRetired, now.Add(-6*time.Minute)
			state.LastMessage, state.LatencyMs = msgGone, nil
		case "tls-expiring":
			state.Status, state.Notified, state.Since = uptime.StatusDegraded, uptime.StatusDegraded, now.Add(-5*24*time.Hour)
			state.IncidentStart = state.Since
			exp := now.Add(9 * 24 * time.Hour)
			state.CertExpiresAt, state.LastMessage = &exp, msgCert
		}
		if cfg.Type == "domain" {
			exp, msg := demoDomainExpiry(now)
			state.DomainExpires, state.LastMessage, state.LatencyMs = &exp, msg, nil
		}
		if cfg.Type == "push" {
			state.LastMessage, state.LatencyMs, state.LastCheck = "Push notice received", nil, now.Add(-2*time.Minute)
			if p.interval == 86400 {
				_, state.LastCheck, _ = lastBackup(now)
				state.LastMessage = backupPush(now)
			}
		}
		cj, _ := json.Marshal(cfg)
		sj, _ := json.Marshal(state)
		var token any
		if cfg.Type == "push" {
			token = p.pushToken
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO monitors(id,config,state,push_token,created_at) VALUES(?,?,?,?,?)`, id, string(cj), string(sj), token, now.Add(-120*24*time.Hour).UnixMilli()); err != nil {
			return false, err
		}
		if p.service {
			if _, err := tx.ExecContext(ctx, `INSERT INTO services(id,name,url,grp,icon,description,source,source_ref,monitor_id,ord,created_at,login) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
				id, p.name, p.url, p.group, p.icon, p.description, p.source(), p.ref, id, i, now.Add(-120*24*time.Hour).UnixMilli(), p.login); err != nil {
				return false, err
			}
		}
		if err := seedHistory(ctx, hb, ru, id, p, cfg.Type, now, rng); err != nil {
			return false, err
		}
	}

	// Farranest itself, without a monitor: it cannot tell anyone that it is down.
	if _, err := tx.ExecContext(ctx, `INSERT INTO services(name,url,grp,icon,description,source,source_ref,ord,created_at) VALUES('Farranest','https://farranest.home.arpa',?,'farranest','This dashboard','docker',?,?,?)`,
		catalog.Infra, hubRef, len(profiles), now.Add(-120*24*time.Hour).UnixMilli()); err != nil {
		return false, err
	}

	incidents := []struct {
		name, status, cause, kind, msg string
		ago, dur                       time.Duration
		open, notified                 bool
	}{
		{"Paperless-ngx", "down", "check", "down", msgLoginWall, 42 * time.Minute, 0, true, true},
		{"Radarr", "degraded", "check", "degraded", msgLimited, 3 * time.Hour, 0, true, true},
		{"*.home.arpa certificate", "degraded", "check", "cert_expiring", "Certificate expires in 14 days", 5 * 24 * time.Hour, 0, true, true},
		{"Nextcloud", "down", "check", "down", "No response within 10 s", 2*24*time.Hour + 5*time.Hour, 25 * time.Minute, false, true},
		{"Vaultwarden", "down", "check", "restart_loop", "Restarted 4 times in 10 minutes", 3*24*time.Hour + 7*time.Hour, 6 * time.Minute, false, true},
		{"Home Assistant", "down", "dependency", "down", "No route to the machine", 6*24*time.Hour + 2*time.Hour, 12 * time.Minute, false, false},
		{"Proxmox VE", "down", "check", "down", "No response within 10 s", 6*24*time.Hour + 2*time.Hour + time.Minute, 11 * time.Minute, false, true},
		{"Immich", "degraded", "check", "degraded", "Answers 503 (Service Unavailable): the service is up, but limited", 26 * time.Hour, 8 * time.Minute, false, true},
		{"Immich", "down", "check", "down", "No response within 10 s", demoOldOutage, 50 * time.Minute, false, true},
		{"qBittorrent", "down", "flapping", "flapping", msgRefused, 11 * 24 * time.Hour, 34 * time.Minute, false, true},
	}
	for _, in := range incidents {
		start := now.Add(-in.ago)
		var end, sup any
		if !in.open {
			end = start.Add(in.dur).UnixMilli()
		}
		if in.cause == "dependency" {
			sup = ids["Proxmox VE"]
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO incidents(monitor_id,status,started_at,ended_at,cause,kind,message,notified,suppressed_by) VALUES(?,?,?,?,?,?,?,?,?)`,
			ids[in.name], in.status, start.UnixMilli(), end, in.cause, in.kind, in.msg, in.notified, sup); err != nil {
			return false, err
		}
	}

	nav, _ := json.Marshal([]int64{ids["Navidrome"]})
	res, err := tx.ExecContext(ctx, `INSERT INTO maintenance(name,monitor_ids,starts_at,ends_at,recurrence,reason,created_by,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		"Library migration", string(nav), now.Add(-30*time.Minute).UnixMilli(), now.Add(90*time.Minute).UnixMilli(), "none", "Move the music to the new disk", User, now.Add(-35*time.Minute).UnixMilli())
	if err != nil {
		return false, err
	}
	navWin, _ := res.LastInsertId()
	nas, _ := json.Marshal([]int64{ids["TrueNAS"]})
	sunday := now.AddDate(0, 0, -int(now.Weekday()))
	start := time.Date(sunday.Year(), sunday.Month(), sunday.Day(), 3, 0, 0, 0, now.Location())
	tx.ExecContext(ctx, `INSERT INTO maintenance(name,monitor_ids,starts_at,ends_at,recurrence,reason,created_by,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		"Weekly NAS scrub", string(nas), start.UnixMilli(), start.Add(2*time.Hour).UnixMilli(), "weekly", "The ZFS scrub slows the NAS down", User, now.Add(-40*24*time.Hour).UnixMilli())

	for _, d := range demoDiscovered {
		tx.ExecContext(ctx, `INSERT INTO discovered(name,url,grp,icon,source,source_ref,image,ports,first_seen,last_seen,check_url,protected,unit,container) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			d.name, d.url, d.group, d.icon, d.src, d.ref, d.image, d.ports, now.Add(-time.Duration(rng.IntN(300))*time.Minute).UnixMilli(), ms, d.checkURL, d.protected, d.unit, d.container)
	}

	undo, _ := json.Marshal(map[string]any{"kind": "maintenance.remove", "data": map[string]int64{"id": navWin}})
	for _, a := range []struct {
		ago                         time.Duration
		actor, action, target, summ string
		undo                        any
	}{
		{12 * 24 * time.Hour, User, "apikey.create", "apikey:hermes", "API key “hermes” created (can read · can read logs · can restart)", nil},
		{3*24*time.Hour + 6*time.Hour, "key:hermes", "maintenance.create", "maintenance:0", "Maintenance window “Vaultwarden restart” scheduled", nil},
		{3*24*time.Hour + 5*time.Hour, "key:hermes", "maintenance.delete", "maintenance:0", "Maintenance window “Vaultwarden restart” removed", nil},
		{20 * 24 * time.Hour, User, "setup.admin", "user:admin", "Admin account created", nil},
		{20 * 24 * time.Hour, User, "settings.notifications", "settings:notifications", "Notifications: changes saved", nil},
		{9 * 24 * time.Hour, User, "discovered.accept", "service:21", "“Grafana” added from discovered", nil},
		{2 * 24 * time.Hour, User, "monitor.update", "monitor:8", "Monitor “Nextcloud” edited", nil},
		{35 * time.Minute, User, "maintenance.create", fmt.Sprintf("maintenance:%d", navWin), "Maintenance window “Library migration” scheduled", string(undo)},
	} {
		tx.ExecContext(ctx, `INSERT INTO audit(at,actor,actor_kind,action,target,summary,undo) VALUES(?,?,?,?,?,?,?)`, now.Add(-a.ago).UnixMilli(), a.actor, audit.ActorKind(a.actor), a.action, a.target, a.summ, a.undo)
	}
	return true, tx.Commit()
}

// demoDiscovered is what discovery found and nobody added yet: each one is
// on atlas's simulated Docker, its units or the demo's proxy routes.
var demoDiscovered = []struct {
	name, url, group, icon, src, ref, image, ports, checkURL, unit, container string
	protected                                                                 bool
}{
	// Ollama runs as a systemd unit on atlas (newAgent), not as a container.
	{"Ollama", "http://atlas.home.arpa:11434", "", "ollama", "systemd", "ollama.service", "", `["11434/tcp"]`, "tcp://host.docker.internal:11434", "ollama.service", "", false},
	{"Stirling PDF", "http://atlas.home.arpa:8090", "tools", "stirling-pdf", "docker", "tools/stirling-pdf", "stirlingtools/stirling-pdf:1.5", `["8090/tcp"]`, "", "", "stirling-pdf", false},
	{"Uptime test", "https://test.home.arpa", "", "test", discovery.ProxySource, "test.home.arpa", "", `[]`, "", "", "", false},
	{"Wiki", "https://wiki.home.arpa", "", "bookstack", discovery.ProxySource, "wiki.home.arpa", "", `[]`, "http://bookstack:80", "", "", true},
	{"Samba", "http://farranest.home.arpa:445", "", "smbd", "systemd", "smbd.service", "", `["139/tcp","445/tcp"]`, "tcp://host.docker.internal:445", "smbd.service", "", false},
	{"Cockpit", "http://farranest.home.arpa:9090", "", "cockpit", "systemd", "cockpit.service", "", `["9090/tcp"]`, "tcp://host.docker.internal:9090", "cockpit.service", "", false},
}

// demoOldOutage is how long ago Immich failed for 50 minutes: far enough to
// give last month's report an outage on almost any day.
const demoOldOutage = 30*24*time.Hour + 2*time.Hour

// seedHistory writes 24 h of minute heartbeats, 30 days of 15 min rollups and
// 90 days of hourly rollups that tell the same story as the incidents.
func seedHistory(ctx context.Context, hb, ru *sql.Stmt, id int64, p profile, typ string, now time.Time, rng *rand.Rand) error {
	if typ == "push" {
		return nil
	}
	statusAt := func(t time.Time) string {
		ago := now.Sub(t)
		switch {
		case p.behaviour == "down" && ago < 42*time.Minute:
			return "down"
		case p.behaviour == "degraded" && ago < 3*time.Hour:
			return "degraded"
		case p.behaviour == "maintenance" && ago < 30*time.Minute:
			return "maintenance"
		case p.behaviour == "retired" && ago < 6*time.Minute:
			return "retired"
		case p.behaviour == "tls-expiring" && ago < 5*24*time.Hour:
			return "degraded"
		case p.name == "Nextcloud" && ago > 2*24*time.Hour+4*time.Hour+35*time.Minute && ago < 2*24*time.Hour+5*time.Hour:
			return "down"
		case (p.name == "Proxmox VE" || p.name == "Home Assistant") && ago > 6*24*time.Hour+110*time.Minute && ago < 6*24*time.Hour+2*time.Hour:
			return "down"
		case p.name == "Immich" && ago > demoOldOutage-50*time.Minute && ago < demoOldOutage:
			return "down"
		case p.name == "Immich" && ago > 26*time.Hour-8*time.Minute && ago < 26*time.Hour:
			return "degraded"
		}
		return "up"
	}
	latAt := func(t time.Time) float64 {
		h := float64(t.Hour()) + float64(t.Minute())/60
		daily := 1 + 0.25*math.Sin((h-14)/24*2*math.Pi) // busier in the evening
		v := p.latency * daily * (0.85 + 0.3*rng.Float64())
		if rng.IntN(120) == 0 {
			v *= 2.5
		}
		return math.Round(v*10) / 10
	}
	start := now.Add(-24 * time.Hour).Truncate(time.Minute)
	for t := start; t.Before(now); t = t.Add(time.Minute) {
		st := statusAt(t)
		lat := latAt(t)
		msg := "Answers 200"
		var latency any = lat
		switch st {
		case "down":
			latency, msg = nil, "No response within 10 s"
		case "degraded":
			msg = msgLimited
			if p.behaviour == "tls-expiring" {
				msg = msgCert
			}
		case "retired":
			latency, msg = nil, msgGone
		}
		if p.typ == "domain" && st == "up" {
			_, msg = demoDomainExpiry(now)
			latency = nil
		}
		if p.behaviour == "blips" && st == "up" && rng.IntN(240) == 0 {
			st, latency, msg = "down", nil, msgRefused+" (failure 1 of 3, retrying)"
		}
		if _, err := hb.ExecContext(ctx, id, t.UnixMilli(), st, latency, msg); err != nil {
			return err
		}
	}
	for _, r := range []struct {
		res  time.Duration
		span time.Duration
	}{{15 * time.Minute, 30 * 24 * time.Hour}, {time.Hour, 90 * 24 * time.Hour}} {
		per := int(r.res / time.Minute)
		for t := now.Add(-r.span).Truncate(r.res); t.Before(now.Truncate(r.res)); t = t.Add(r.res) {
			var up, deg, down, other int
			var sum, mn, mx float64
			mn = math.MaxFloat64
			for k := 0; k < per; k += max(1, per/15) {
				tt := t.Add(time.Duration(k) * time.Minute)
				switch statusAt(tt) {
				case "up":
					up++
				case "degraded":
					deg++
				case "down":
					down++
				default:
					other++
				}
				l := latAt(tt)
				sum += l
				mn, mx = math.Min(mn, l), math.Max(mx, l)
			}
			n := up + deg + down + other
			if _, err := ru.ExecContext(ctx, id, int64(r.res/time.Second), t.UnixMilli(), n, mn, math.Round(sum/float64(n)*10)/10, mx, up, deg, down, other); err != nil {
				return err
			}
		}
	}
	return nil
}

// Prober simulates checks for the demo monitors.
func Prober() uptime.Prober {
	var mu sync.Mutex
	rng := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 3))
	return func(ctx context.Context, cfg uptime.Config) uptime.Observation {
		mu.Lock()
		r1, r2 := rng.Float64(), rng.IntN(400)
		mu.Unlock()
		now := time.Now()
		p := byName(cfg.Name)
		if p == nil {
			p = &profile{latency: 40, behaviour: "ok"}
		}
		lat := math.Round(p.latency*(0.8+0.4*r1)*10) / 10
		o := uptime.Observation{At: now, Outcome: uptime.OutcomeOK, LatencyMs: &lat, Message: "Answers 200"}
		switch cfg.Type {
		case "domain":
			exp, msg := demoDomainExpiry(now)
			o.Message, o.LatencyMs, o.DomainExpiresAt = msg, nil, &exp
		case "tcp":
			o.Message = "The port accepts connections"
		case "dns":
			o.Message = "Resolves to 192.0.2.10"
		}
		switch p.behaviour {
		case "degraded":
			o.Outcome, o.Message = uptime.OutcomeDegraded, msgLimited
		case "down":
			o.Outcome, o.Message = uptime.OutcomeFail, msgLoginWall
		case "tls-expiring":
			exp := now.Add(9 * 24 * time.Hour)
			o.Outcome, o.Message, o.CertExpiresAt = uptime.OutcomeDegraded, msgCert, &exp
		case "retired":
			return uptime.ContainerGone(now, "in Docker")
		case "blips":
			if r2 < 12 {
				o.Outcome, o.LatencyMs, o.Message = uptime.OutcomeFail, nil, msgRefused
			}
		}
		return o
	}
}

// RunPushes keeps the push monitors fed: the nightly backup pushes when
// its copy ends (the same runs atlas's job shows), Hermes every few minutes.
func RunPushes(ctx context.Context, e *uptime.Engine) {
	e.Push("demo-hermes-heartbeat", "up", "Hermes on watch: 3 tasks queued", nil)
	_, pushed, _ := lastBackup(time.Now())
	backup := time.NewTicker(time.Minute)
	agent := time.NewTicker(4 * time.Minute)
	defer backup.Stop()
	defer agent.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case t := <-backup.C:
			if _, end, _ := lastBackup(t); end.After(pushed) {
				pushed = end
				e.Push("demo-restic-nightly", "up", backupPush(t), nil)
			}
		case <-agent.C:
			e.Push("demo-hermes-heartbeat", "up", "Hermes on watch", nil)
		}
	}
}

// Machines returns a live-looking machines widget (phase 2 makes it real).
func Machines() func() widgets.MachinesData {
	type m struct {
		id                       int64
		name                     string
		cpu, mem, disk, cpuScale float64
		series                   []float64
	}
	rng := rand.New(rand.NewPCG(9, 9))
	ms := []*m{
		{1, "atlas", 23, 61, 48, 30, nil},
		{2, "pve-2", 9, 42, 31, 15, nil},
		{3, "pi-dns", 4, 37, 22, 6, nil},
		{4, "nas", 12, 55, 81, 18, nil},
	}
	for _, x := range ms {
		for i := 0; i < 30; i++ {
			x.series = append(x.series, math.Round(math.Max(1, x.cpu+(rng.Float64()-0.5)*x.cpuScale)*10)/10)
		}
	}
	var mu sync.Mutex
	last := time.Now()
	return func() widgets.MachinesData {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(last) > 30*time.Second {
			last = time.Now()
			for _, x := range ms {
				v := math.Round(math.Max(1, math.Min(99, x.series[len(x.series)-1]+(rng.Float64()-0.5)*x.cpuScale/2))*10) / 10
				x.series = append(x.series[1:], v)
				x.cpu = v
				x.mem = math.Round(math.Max(5, math.Min(95, x.mem+(rng.Float64()-0.5)*2))*10) / 10
			}
		}
		out := widgets.MachinesData{Available: true}
		for _, x := range ms {
			out.Machines = append(out.Machines, widgets.Machine{ID: x.id, Name: x.name, Status: "up", CPU: x.series[len(x.series)-1], Mem: x.mem, Disk: x.disk, CPUSeries: append([]float64{}, x.series...)})
		}
		return out
	}
}

func Weather() widgets.WeatherData {
	now := time.Now()
	codes := []int{2, 3, 61, 1, 0}
	mins := []float64{11.2, 12.0, 10.4, 9.8, 10.9}
	maxs := []float64{19.1, 18.3, 15.6, 18.8, 20.2}
	var days []widgets.WeatherDay
	for i := range codes {
		days = append(days, widgets.WeatherDay{Date: now.AddDate(0, 0, i).Format("2006-01-02"), Code: codes[i], Min: mins[i], Max: maxs[i]})
	}
	return widgets.WeatherData{Available: true, Label: "Lisbon", Units: "metric", Current: &widgets.WeatherNow{Temp: 17.4, Code: 2, Wind: 11, Humidity: 64}, Daily: days, UpdatedAt: &now}
}

// ProviderStatus reports discovery health without contacting anything.
func ProviderStatus(r *discovery.Runner) {
	now := time.Now().Add(-90 * time.Second)
	r.SetStatus(discovery.ProviderStatus{Kind: "docker", Status: "ok", LastRun: &now, Found: 25})
	r.SetStatus(discovery.ProviderStatus{Kind: string(proxy.Caddyfile), Status: "ok", LastRun: &now, Found: 22})
	r.SetStatus(discovery.ProviderStatus{Kind: "systemd", Status: "ok", LastRun: &now, Found: 4})
}
