// Package catalog knows the usual self-hosted services: the icon slug the web
// draws for each and the Home group it belongs to. Discovery and the pilot
// use it to put a service under a group by what it does (Media, Network…),
// not by the compose project it happens to live in.
package catalog

import (
	"regexp"
	"sort"
	"strings"
)

// Group names are stored with each service. Rows written before the server
// switched to English keep the Spanish name; the l10n catalog (es_pilot.go)
// maps each pair, so both show in the reader's language.
const (
	Media    = "Media"
	Files    = "Photos & files"
	Home     = "Smart home"
	AI       = "Local AI" // "AI" alone is too short for an l10n entry
	Tools    = "Tools"
	Network  = "Network"
	Security = "Security"
	Infra    = "Infrastructure"
)

// Groups are the only groups Farranest assigns on its own, in the order Home shows them.
var Groups = []string{Media, Files, Home, AI, Tools, Network, Security, Infra}

// Icons maps a slug to its group. The slug is also the icon key the web
// resolves (src/lib/icons.tsx and src/lib/logos.ts).
var Icons = map[string]string{
	"jellyfin": Media, "plex": Media, "emby": Media, "sonarr": Media, "radarr": Media, "lidarr": Media,
	"readarr": Media, "bazarr": Media, "prowlarr": Media, "jackett": Media, "overseerr": Media,
	"jellyseerr": Media, "seerr": Media, "qbittorrent": Media, "transmission": Media, "sabnzbd": Media,
	"navidrome": Media, "audiobookshelf": Media, "cleanuparr": Media, "flaresolverr": Media,
	"music-assistant": Media,

	"immich": Files, "photoprism": Files, "nextcloud": Files, "seafile": Files, "collabora": Files,
	"paperless": Files, "paperless-ngx": Files, "syncthing": Files,

	"homeassistant": Home, "home-assistant": Home, "zigbee2mqtt": Home, "mosquitto": Home,
	"nodered": Home, "matter-server": Home,

	"ollama": AI, "open-webui": AI, "llm": AI, "stt": AI, "wyoming": AI, "whisper": AI, "piper": AI,

	"stirling": Tools, "bentopdf": Tools, "excalidraw": Tools, "karakeep": Tools, "n8n": Tools,
	"freshrss": Tools, "miniflux": Tools, "mealie": Tools, "tandoor": Tools, "trilium": Tools,
	"memos": Tools, "mailcow": Tools, "speedtest": Tools, "searxng": Tools, "dawarich": Tools,
	"sure": Tools,

	"adguard": Network, "pihole": Network, "caddy": Network, "traefik": Network, "nginx": Network,
	"npm": Network, "unifi": Network, "router": Network, "gluetun": Network, "watchyourlan": Network,

	"vaultwarden": Security, "bitwarden": Security, "authelia": Security, "authentik": Security,
	"clamav": Security,

	"proxmox": Infra, "truenas": Infra, "unraid": Infra, "forgejo": Infra, "gitea": Infra,
	"gitlab": Infra, "grafana": Infra, "prometheus": Infra, "uptime-kuma": Infra, "portainer": Infra,
	"dockge": Infra, "netdata": Infra, "postgres": Infra, "mariadb": Infra, "redis": Infra,
	"docker": Infra, "registry": Infra, "wud": Infra, "photon": Infra,
}

func ValidGroup(g string) bool {
	for _, x := range Groups {
		if x == g {
			return true
		}
	}
	return false
}

var slugs = func() []string {
	out := make([]string, 0, len(Icons))
	for s := range Icons {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}()

var wordRE = map[string]*regexp.Regexp{}

func init() {
	for _, s := range slugs {
		if len(s) <= 4 {
			wordRE[s] = regexp.MustCompile(`(^|[^a-z0-9])` + regexp.QuoteMeta(s) + `([^a-z0-9]|$)`)
		}
	}
}

// Classify finds an icon slug and a group from the texts that name the
// service, most telling first (its name, compose reference, image, host…):
// the first text with a known slug decides, and in it the longest slug wins
// («photon-docker» is Photon, not Docker). ok false when none matches.
func Classify(texts ...string) (icon, group string, ok bool) {
	for _, t := range texts {
		if icon, group, ok = classify(t); ok {
			return
		}
	}
	return "", "", false
}

func classify(text string) (icon, group string, ok bool) {
	hay := strings.ToLower(text)
	compact := strings.NewReplacer(" ", "", "_", "", ".", "").Replace(hay)
	for _, s := range slugs {
		// Short slugs must match a whole word ("npm" isn't in "pnpm-cache").
		if re := wordRE[s]; re != nil {
			if re.MatchString(hay) {
				return s, Icons[s], true
			}
			continue
		}
		if strings.Contains(hay, s) || strings.Contains(compact, strings.ReplaceAll(s, "-", "")) {
			return s, Icons[s], true
		}
	}
	return "", "", false
}

// Group is Classify's group, or "" when the service isn't known.
func Group(texts ...string) string {
	_, g, _ := Classify(texts...)
	return g
}

// names are how the apps write their own names, where a capitalised slug
// gets it wrong («Qbittorrent», «Homeassistant»).
var names = map[string]string{
	"homeassistant": "Home Assistant", "musicassistant": "Music Assistant", "qbittorrent": "qBittorrent",
	"watchyourlan": "WatchYourLAN", "llm": "LLM", "stt": "STT", "n8n": "n8n", "wud": "WUD", "clamav": "ClamAV",
	"adguard": "AdGuard Home", "adguardhome": "AdGuard Home", "searxng": "SearXNG", "mcpsearxng": "MCP SearXNG",
	"bentopdf": "BentoPDF", "flaresolverr": "FlareSolverr", "vaultwarden": "Vaultwarden",
	"paperlessngx": "Paperless-ngx", "jellyseerr": "Jellyseerr", "git": "Git",
	"wyomingstt": "Wyoming STT", "wyomingtts": "Wyoming TTS", "nodered": "Node-RED", "pihole": "Pi-hole",
	"uptimekuma": "Uptime Kuma", "openwebui": "Open WebUI", "zigbee2mqtt": "Zigbee2MQTT", "truenas": "TrueNAS",
}

// Name is the app's own spelling of a name Farranest made up from a slug
// («Qbittorrent» → «qBittorrent»), or the name unchanged.
func Name(n string) string {
	k := strings.NewReplacer(" ", "", "-", "", "_", "", ".", "").Replace(strings.ToLower(n))
	if v, ok := names[k]; ok {
		return v
	}
	return n
}
