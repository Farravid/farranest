import { useState } from 'react'
import {
  Activity,
  AudioLines,
  BookOpen,
  Bot,
  Boxes,
  Camera,
  ChefHat,
  Clapperboard,
  Cloud,
  Container,
  Cpu,
  Database,
  Download,
  FileStack,
  FileText,
  Film,
  GitBranch,
  Globe,
  HardDrive,
  Headphones,
  House,
  Image,
  KeyRound,
  LineChart,
  Lock,
  MapPin,
  Mail,
  MessageSquare,
  Music,
  Network,
  Newspaper,
  NotebookPen,
  Radar,
  Radio,
  RefreshCw,
  Router,
  Rss,
  Search,
  Server,
  Shield,
  ShieldAlert,
  ShieldCheck,
  Tv,
  Wifi,
  Workflow,
  type LucideIcon,
} from 'lucide-react'
import { resolveLogo } from './logos'

// A service shows its own logo when Farranest ships one (src/lib/logos.ts, files in
// public/icons), in its colours inside a neutral tile. Without one it gets a
// neutral drawn glyph, and unknown names a monogram: colour on Inicio is
// otherwise reserved for status.
const SET: Record<string, LucideIcon> = {
  jellyfin: Clapperboard,
  plex: Clapperboard,
  emby: Clapperboard,
  sonarr: Tv,
  radarr: Film,
  lidarr: Music,
  readarr: BookOpen,
  bazarr: MessageSquare,
  prowlarr: Search,
  jackett: Search,
  overseerr: Search,
  jellyseerr: Search,
  qbittorrent: Download,
  transmission: Download,
  sabnzbd: Download,
  navidrome: Headphones,
  audiobookshelf: AudioLines,
  immich: Image,
  photoprism: Camera,
  nextcloud: Cloud,
  seafile: Cloud,
  paperless: FileText,
  'paperless-ngx': FileText,
  stirling: FileStack,
  syncthing: RefreshCw,
  adguard: ShieldCheck,
  pihole: Shield,
  caddy: Globe,
  traefik: Network,
  nginx: Globe,
  npm: Globe,
  unifi: Wifi,
  homeassistant: House,
  'home-assistant': House,
  zigbee2mqtt: Radio,
  mosquitto: Radio,
  nodered: Workflow,
  proxmox: Server,
  truenas: HardDrive,
  unraid: HardDrive,
  forgejo: GitBranch,
  gitea: GitBranch,
  gitlab: GitBranch,
  vaultwarden: KeyRound,
  bitwarden: KeyRound,
  authelia: Lock,
  authentik: Lock,
  grafana: LineChart,
  prometheus: Activity,
  'uptime-kuma': Activity,
  portainer: Container,
  dockge: Container,
  ollama: Bot,
  'open-webui': Bot,
  freshrss: Rss,
  miniflux: Newspaper,
  mealie: ChefHat,
  tandoor: ChefHat,
  trilium: NotebookPen,
  memos: NotebookPen,
  mailcow: Mail,
  netdata: Cpu,
  speedtest: Radar,
  postgres: Database,
  mariadb: Database,
  redis: Database,
  router: Router,
  docker: Boxes,
  clamav: ShieldAlert,
  wyoming: AudioLines,
  whisper: AudioLines,
  photon: MapPin,
  llm: Bot,
}

function slug(s: string) {
  return s.toLowerCase().replace(/[^a-z0-9-]+/g, '-').replace(/^-|-$/g, '')
}

export function resolveIcon(icon: string, name: string): { Icon?: LucideIcon; letters: string } {
  const candidates = [icon, name, name.split(/[\s(]/)[0]].filter(Boolean).map(slug)
  for (const c of candidates) {
    if (SET[c]) return { Icon: SET[c], letters: '' }
    const loose = Object.keys(SET).find((k) => c.startsWith(k) || c.includes(k))
    if (loose) return { Icon: SET[loose], letters: '' }
  }
  const words = name.split(/\s+/).filter(Boolean)
  const letters = (words.length > 1 ? words[0][0] + words[1][0] : name.slice(0, 2)).toUpperCase()
  return { letters }
}

export function ServiceIcon({ icon, name, size = 'md' }: { icon: string; name: string; size?: 'sm' | 'md' }) {
  const logo = resolveLogo(icon, name)
  const [broken, setBroken] = useState<string | null>(null)
  const cls = `svc-icon${size === 'sm' ? ' svc-icon--sm' : ''}`
  if (logo && broken !== logo.src) {
    const px = size === 'sm' ? 20 : 24
    const img = (file: string, variant: string) => (
      <img className={`svc-logo ${variant}`} src={`icons/${file}`} alt="" width={px} height={px} loading="lazy" decoding="async" onError={() => setBroken(logo.src)} />
    )
    return (
      <span className={`${cls} svc-icon--logo`} aria-hidden="true">
        {logo.dark ? (
          <>
            {img(logo.src, 'svc-logo--light')}
            {img(logo.dark, 'svc-logo--dark')}
          </>
        ) : (
          img(logo.src, logo.invertOnDark ? 'svc-logo--invert' : '')
        )}
      </span>
    )
  }
  const { Icon, letters } = resolveIcon(icon, name)
  return (
    <span className={cls} aria-hidden="true">
      {Icon ? <Icon /> : letters}
    </span>
  )
}

/** Farranest mark: a lighthouse lantern with two beams. Geometry only. */
export function FarranestMark() {
  return (
    <svg viewBox="0 0 32 32" aria-hidden="true">
      <rect width="32" height="32" rx="8" fill="var(--accent-strong)" />
      <path d="M16 11.5 3.5 7.5v8z" fill="var(--on-accent)" opacity=".35" />
      <path d="M16 11.5 28.5 7.5v8z" fill="var(--on-accent)" opacity=".35" />
      <path d="M13.2 9.6h5.6v3.8h-5.6z" fill="var(--on-accent)" />
      <path d="M13.6 14.4h4.8l1.6 11.1h-8z" fill="var(--on-accent)" />
      <path d="M12.4 6.6 16 4.5l3.6 2.1v2h-7.2z" fill="var(--on-accent)" />
    </svg>
  )
}
