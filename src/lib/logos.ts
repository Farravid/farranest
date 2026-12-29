// Service logos shipped in public/icons (see its README for source and
// licence). Listing them here means the web only asks for files that exist.

export interface Logo {
  src: string
  /** A variant that reads on the dark theme, when the main file doesn't. */
  dark?: string
  /** A plain black logo with no light variant: inverted on the dark theme. */
  invertOnDark?: boolean
}

const svg = (slug: string, extra: Omit<Logo, 'src'> = {}): Logo => ({ src: `${slug}.svg`, ...extra })

export const LOGOS: Record<string, Logo> = {
  'adguard-home': svg('adguard-home'),
  audiobookshelf: svg('audiobookshelf'),
  aurral: svg('aurral'),
  authelia: svg('authelia'),
  authentik: svg('authentik'),
  bazarr: svg('bazarr'),
  bentopdf: svg('bentopdf'),
  beszel: svg('beszel'),
  bitwarden: svg('bitwarden'),
  caddy: svg('caddy'),
  clamav: { src: 'clamav.png' },
  cleanuparr: { src: 'cleanuparr.png' },
  'collabora-online': svg('collabora-online'),
  dawarich: svg('dawarich'),
  docker: svg('docker', { invertOnDark: true }),
  dockge: svg('dockge'),
  emby: svg('emby'),
  excalidash: svg('excalidash', { dark: 'excalidash-dark.svg' }),
  excalidraw: svg('excalidraw'),
  farranest: { src: 'farranest.svg', dark: 'farranest-dark.svg' },
  flaresolverr: svg('flaresolverr'),
  forgejo: svg('forgejo'),
  freshrss: svg('freshrss'),
  gitea: svg('gitea'),
  gitlab: svg('gitlab'),
  gluetun: svg('gluetun'),
  'google-drive': svg('google-drive'),
  grafana: svg('grafana'),
  hindsight: { src: 'hindsight.png' },
  holyarrs: svg('holyarrs'),
  'home-assistant': svg('home-assistant'),
  immich: svg('immich'),
  'immich-places': svg('immich-places'),
  jackett: svg('jackett', { dark: 'jackett-light.svg' }),
  jellyfin: svg('jellyfin'),
  jellyseerr: svg('jellyseerr'),
  karakeep: { src: 'karakeep-dark.svg', dark: 'karakeep.svg' },
  lidarr: svg('lidarr'),
  mailcow: svg('mailcow'),
  mariadb: svg('mariadb'),
  matter: svg('matter', { dark: 'matter-light.svg' }),
  mcphub: { src: 'mcphub.png' },
  mealie: svg('mealie'),
  memos: svg('memos', { invertOnDark: true }),
  miniflux: svg('miniflux', { dark: 'miniflux-light.svg' }),
  mosquitto: svg('mosquitto'),
  'music-assistant': svg('music-assistant'),
  n8n: svg('n8n'),
  ntfy: svg('ntfy'),
  navidrome: svg('navidrome'),
  netdata: svg('netdata'),
  nextcloud: svg('nextcloud'),
  'nginx-proxy-manager': svg('nginx-proxy-manager'),
  'node-red': svg('node-red'),
  ollama: svg('ollama', { dark: 'ollama-dark.svg' }),
  'open-webui': svg('open-webui', { dark: 'open-webui-light.svg' }),
  'paperless-ngx': svg('paperless-ngx'),
  paseo: svg('paseo', { invertOnDark: true }),
  photoprism: svg('photoprism'),
  'pi-hole': svg('pi-hole'),
  plex: svg('plex'),
  portainer: svg('portainer', { dark: 'portainer-dark.svg' }),
  postgresql: svg('postgresql'),
  prometheus: svg('prometheus'),
  prowlarr: svg('prowlarr'),
  'proton-drive': svg('proton-drive'),
  'proton-vpn': svg('proton-vpn'),
  proxmox: svg('proxmox', { dark: 'proxmox-light.svg' }),
  qbittorrent: svg('qbittorrent'),
  questarr: { src: 'questarr.png', dark: 'questarr-dark.png' },
  radarr: svg('radarr'),
  readarr: svg('readarr'),
  redis: svg('redis'),
  samba: svg('samba'),
  seafile: svg('seafile'),
  searxng: svg('searxng'),
  'sharp-search': svg('sharp-search', { dark: 'sharp-search-dark.svg' }),
  silverbullet: { src: 'silverbullet.png' },
  slskd: svg('slskd'),
  sonarr: svg('sonarr'),
  'stirling-pdf': svg('stirling-pdf'),
  sure: svg('sure'),
  syncthing: svg('syncthing'),
  tailscale: svg('tailscale'),
  'tandoor-recipes': svg('tandoor-recipes'),
  traefik: svg('traefik'),
  trilium: svg('trilium'),
  truenas: svg('truenas'),
  tunet: svg('tunet'),
  unifi: svg('unifi'),
  unraid: svg('unraid'),
  'uptime-kuma': svg('uptime-kuma'),
  vaultwarden: svg('vaultwarden', { dark: 'vaultwarden-light.svg' }),
  watchyourlan: { src: 'watchyourlan.png' },
  'whats-up-docker': svg('whats-up-docker'),
  zigbee2mqtt: svg('zigbee2mqtt'),
}

// Names Farranest stores (image names, compose services, proxy routes) that differ
// from the logo's slug.
const ALIASES: Record<string, string> = {
  adguard: 'adguard-home',
  adguardhome: 'adguard-home',
  seerr: 'jellyseerr',
  overseerr: 'jellyseerr',
  collabora: 'collabora-online',
  paperless: 'paperless-ngx',
  homeassistant: 'home-assistant',
  'home-assistant': 'home-assistant',
  wud: 'whats-up-docker',
  registry: 'docker',
  postgres: 'postgresql',
  pihole: 'pi-hole',
  nodered: 'node-red',
  npm: 'nginx-proxy-manager',
  'python-matter-server': 'matter',
  matterjs: 'matter',
  tandoor: 'tandoor-recipes',
  stirling: 'stirling-pdf',
  'bitwarden-server': 'bitwarden',
}

// Compose services and images named after their role, not the app: these say
// nothing about which logo to show, so the service name decides.
const GENERIC = new Set(['app', 'web', 'server', 'frontend', 'backend', 'code', 'api', 'ui', 'main', 'worker', 'service', 'core'])

function slug(s: string) {
  return s.toLowerCase().replace(/[^a-z0-9-]+/g, '-').replace(/^-|-$/g, '')
}

function lookup(c: string): string | undefined {
  if (LOGOS[c]) return c
  if (ALIASES[c]) return ALIASES[c]
  // «immich-server», «bentopdf-simple», «dawarich_app»: a known name followed by a suffix.
  let best = ''
  for (const k of [...Object.keys(LOGOS), ...Object.keys(ALIASES)]) {
    if (k.length > best.length && c.startsWith(k + '-')) best = k
  }
  return best ? (LOGOS[best] ? best : ALIASES[best]) : undefined
}

/** All the addresses that failed, not the last one: two that fail would clear each other and be asked for without end. */
export function withFailed(failed: string[], address: string): string[] {
  return failed.includes(address) ? failed : [...failed, address]
}

export function resolveLogo(icon: string, name: string): Logo | undefined {
  const ic = slug(icon)
  const nm = slug(name)
  const first = slug(name.split(/[\s(]/)[0] ?? '')
  const order = GENERIC.has(ic) ? [nm, first] : [ic, nm, first]
  for (const c of order) {
    if (!c || GENERIC.has(c)) continue
    const k = lookup(c)
    if (k) return LOGOS[k]
  }
  return undefined
}
