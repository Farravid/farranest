package demo

import (
	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/proxy"
)

// Phase 7 demo: the routes the demo's Caddy serves, matching the hosts of the
// demo services so each route gets its monitor.
var demoRoutes = []proxy.Route{
	{Host: "jellyfin.home.arpa", Upstream: "jellyfin:8096"},
	{Host: "sonarr.home.arpa", Upstream: "sonarr:8989"},
	{Host: "radarr.home.arpa", Upstream: "radarr:7878"},
	{Host: "prowlarr.home.arpa", Upstream: "prowlarr:9696"},
	{Host: "qbittorrent.home.arpa", Upstream: "gluetun:8080"},
	{Host: "music.home.arpa", Upstream: "navidrome:4533"},
	{Host: "photos.home.arpa", Upstream: "immich-server:2283"},
	{Host: "cloud.home.arpa", Upstream: "nextcloud:80"},
	{Host: "paperless.home.arpa", Upstream: "paperless:8000", Protected: true},
	{Host: "syncthing.home.arpa", Upstream: "syncthing:8384", Protected: true},
	{Host: "adguard.home.arpa", Upstream: "adguardhome:3000", Protected: true},
	{Host: "ha.home.arpa", Upstream: "192.168.1.10:8123"},
	{Host: "z2m.home.arpa", Upstream: "zigbee2mqtt:8080", Protected: true},
	{Host: "git.home.arpa", Upstream: "forgejo:3000"},
	{Host: "vault.home.arpa", Upstream: "vaultwarden:80"},
	{Host: "grafana.home.arpa", Upstream: "grafana:3000", Protected: true},
	{Host: "nas.home.arpa", Upstream: "https://192.168.1.11:443"},
	{Host: "ollama.home.arpa", Upstream: "host.docker.internal:11434", Protected: true},
	{Host: "cockpit.home.arpa", Upstream: "host.docker.internal:9090", Protected: true},
	{Host: "wiki.home.arpa", Upstream: "http://bookstack:80", Protected: true},
	{Host: "test.home.arpa", Upstream: "192.168.1.10:8088"},
}

// SeedRoutes gives the demo's discovery the routes its Caddyfile would list.
func SeedRoutes(r *discovery.Runner) {
	var file []discovery.ProxyRoute
	for _, rt := range demoRoutes {
		rt.Scheme = "https"
		file = append(file, discovery.ProxyRoute{Route: rt, Kind: proxy.Caddyfile})
	}
	r.SetRoutes(proxy.Caddyfile, file)
}
