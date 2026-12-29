import {
  Activity,
  ArrowUpCircle,
  DatabaseBackup,
  Bot,
  Box,
  CalendarClock,
  CornerDownLeft,
  ExternalLink,
  Globe,
  History,
  House,
  SearchCheck,
  Languages,
  LogOut,
  Map as MapIcon,
  MessageSquare,
  Pause,
  Play,
  Monitor as MonitorIcon,
  Network,
  Plus,
  Radar,
  Search,
  Server,
  Settings,
  SunMoon,
  type LucideIcon,
} from 'lucide-react'
import { useEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from 'react'
import { ApiError, api } from '../api/client'
import { invalidate, setQueryData, useQuery } from '../api/store'
import type { Container, Device, Machine, Monitor, PilotStatus, Service, UpdateItem } from '../api/types'
import { useI18n } from '../i18n'
import { ServiceIcon } from '../lib/icons'
import { navigate } from '../lib/router'
import { useSession } from '../session'
import { useFeedback } from './feedback'
import { openChat, useChatStatus } from '../lib/chat'
import { deviceName } from '../pages/Network'
import { StatusDot } from './ui'

interface Item {
  id: string
  group: string
  label: string
  hint?: string
  icon: ReactNode
  keywords?: string
  run: () => void
}

const norm = (s: string) =>
  s
    .toLowerCase()
    .normalize('NFD')
    .replace(/[̀-ͯ]/g, '')

function score(item: Item, q: string) {
  if (!q) return 1
  const hay = norm(`${item.label} ${item.hint ?? ''} ${item.keywords ?? ''}`)
  const label = norm(item.label)
  if (label.startsWith(q)) return 3
  if (label.split(/\s+/).some((w) => w.startsWith(q))) return 2
  if (hay.includes(q)) return 1
  // Initials / subsequence match ("hass" → Home Assistant)
  let i = 0
  for (const ch of hay) if (ch === q[i]) i++
  return i === q.length ? 0.5 : 0
}

function Ico({ I }: { I: LucideIcon }) {
  return <I />
}

export function CommandPalette({ onClose, onToggleTheme }: { onClose: () => void; onToggleTheme: () => void }) {
  const { t, lang, setLang } = useI18n()
  const { logout, isAdmin } = useSession()
  const { toast, failed } = useFeedback()
  const { data: services } = useQuery<Service[]>('/services')
  const { data: monitors } = useQuery<Monitor[]>('/monitors')
  const { data: machines } = useQuery<Machine[]>('/machines')
  const { data: containers } = useQuery<Container[]>('/containers')
  const { data: devices } = useQuery<Device[]>('/devices')
  const { data: updates } = useQuery<UpdateItem[]>('/updates')
  const { data: pilot } = useQuery<PilotStatus>('/pilot')
  const { data: chat } = useChatStatus()
  const [q, setQ] = useState('')
  const [sel, setSel] = useState(0)
  const input = useRef<HTMLInputElement>(null)
  const list = useRef<HTMLDivElement>(null)
  const restore = useRef<HTMLElement | null>(document.activeElement as HTMLElement)

  useEffect(() => {
    input.current?.focus()
    const el = restore.current
    return () => el?.focus?.()
  }, [])

  const items = useMemo<Item[]>(() => {
    const go = (to: string) => () => navigate(to)
    const out: Item[] = []
    for (const s of services ?? [])
      out.push({
        id: `s${s.id}`,
        group: t('palette.services'),
        label: s.name,
        hint: s.url.replace(/^https?:\/\//, ''),
        keywords: s.group,
        icon: <ServiceIcon icon={s.icon} name={s.name} image={s.image} size="sm" />,
        run: () => window.open(s.url, '_blank', 'noopener'),
      })
    for (const m of monitors ?? [])
      out.push({
        id: `m${m.id}`,
        group: t('palette.monitors'),
        label: m.name,
        hint: t(`status.${m.status}`),
        keywords: m.target,
        icon: <StatusDot status={m.status} />,
        run: go(`/uptime/${m.id}`),
      })
    for (const m of machines ?? [])
      out.push({ id: `h${m.id}`, group: t('nav.machines'), label: m.name, hint: t(`status.${m.status}`), keywords: `${m.hostname} ${m.gpus.map((g) => g.name).join(' ')}`, icon: <StatusDot status={m.status} />, run: go(`/machines/${m.id}`) })
    for (const c of containers ?? [])
      out.push({ id: `c${c.id}`, group: t('palette.containers'), label: c.name, hint: c.image, keywords: `${c.composeProject ?? ''} logs`, icon: <Ico I={Box} />, run: go(`/containers/${encodeURIComponent(c.id)}`) })
    for (const d of devices ?? [])
      out.push({
        id: `d${d.mac}`,
        group: t('palette.devices'),
        label: deviceName(d, t),
        hint: d.ip,
        keywords: `${d.mac} ${d.vendor} ${d.hostname} ${d.group}`,
        icon: <StatusDot status={d.online ? 'up' : 'off'} />,
        run: go(`/network/${encodeURIComponent(d.mac)}`),
      })
    // Updates: the palette opens the detail, where applying asks for confirmation.
    for (const u of updates ?? [])
      out.push(
        u.available && ['available', 'awaiting_approval', 'scheduled', 'waiting_age'].includes(u.state)
          ? { id: `u${u.containerId}`, group: t('nav.containers'), label: t('palette.updateTo', { name: u.name, tag: u.available.tag }), hint: t(`upd.change.${u.available.change}`), keywords: `${u.image} update actualizar`, icon: <Ico I={ArrowUpCircle} />, run: go(`/updates/${encodeURIComponent(u.containerId)}`) }
          : { id: `u${u.containerId}`, group: t('nav.containers'), label: u.name, hint: t(`upd.state.${u.state}`), keywords: `${u.image} ${u.currentTag} versión version`, icon: <Ico I={ArrowUpCircle} />, run: go(`/updates/${encodeURIComponent(u.containerId)}`) },
      )
    const pages: [string, LucideIcon, string, string?][] = [
      ['/', House, t('nav.overview'), 'home inicio'],
      ['/monitors', Activity, t('nav.monitors'), 'uptime disponibilidad'],
      ['/monitors/incidents', Activity, t('sub.monitors.incidents')],
      ['/monitors/maintenance', CalendarClock, t('sub.monitors.maintenance')],
      ['/infrastructure/machines', MonitorIcon, t('sub.infra.machines'), 'máquinas hosts proxmox vm lxc'],
      ['/infrastructure/network', Network, t('sub.infra.network'), 'lan red dispositivos devices'],
      ['/infrastructure/map', MapIcon, t('sub.infra.map'), 'map mapa diagram diagrama topology topología archify'],
      ['/containers', Box, t('nav.containers'), 'updates actualizaciones docker'],
      ['/containers/system', ArrowUpCircle, t('sub.containers.system'), 'apt paquetes packages kernel reinicio reboot unattended'],
      ['/automation/tasks', CalendarClock, t('sub.automation.tasks'), 'tareas timers systemd cron programado script'],
      ['/automation/backups', DatabaseBackup, t('sub.automation.backups'), 'copias backup restic pbs proxmox vzdump snapshot'],
      ['/automation/tasks/new', CalendarClock, t('tk.new'), 'crear tarea script timer'],
      ['/automation/pilot', Bot, t('sub.automation.pilot'), `agentes agents ia ai prompt perfil criterio criteria modelo model llm reglas diario ${t('pilot.palette')}`],
      ['/automation/review', SearchCheck, t('sub.automation.review'), 'repaso casa house review revisar findings hallazgos'],
      ['/automation/activity', History, t('sub.automation.activity'), 'actividad activity historial history registro journal log runbook reinicios restarts deshacer undo'],
      ['/settings/appearance', Settings, t('settings.general'), 'tema theme idioma language'],
      ['/settings/about', Settings, t('settings.about'), 'version versión licencia license support apoyo sponsor'],
      ['/settings/account', Settings, t('settings.account'), 'totp password contraseña'],
      ['/settings/alerts', Settings, t('settings.notifications'), 'ntfy webhook'],
      ['/settings/discovery', Radar, t('settings.discovery'), 'docker systemd proxy caddy traefik nginx'],
      ['/settings/scanner', Network, t('settings.network'), 'subredes subnets scanner'],
      ['/settings/proxmox', Server, t('settings.proxmox'), 'proxmox pve vm lxc qemu token hipervisor hypervisor'],
      ['/settings/status-page', Globe, t('settings.statusPage'), 'estado publica pública public status page familia family'],
      ['/settings/update-policy', Settings, t('settings.updates'), 'git forgejo ventana window'],
      ['/settings/skills', Settings, t('settings.skills'), 'skill habilidad guide guía asistente assistant ia ai'],
      ['/settings/memory', Settings, t('settings.memory'), 'memoria memory nota note aprendido learned asistente assistant ia ai'],
      ['/settings/ai', Bot, t('settings.ai'), 'ia ai modelo model llm conexión connection asistente assistant'],
      ['/settings/config-file', Settings, t('settings.configFile'), 'yaml fichero archivo file configuración configuration'],
      ['/settings/weather', Globe, t('widget.weather'), 'tiempo clima weather widgets'],
      ['/settings/import', Settings, t('settings.import'), 'uptime kuma importar import migrar migrate'],
      ['/settings/users', Settings, t('settings.access'), 'oidc usuarios users proxy'],
      ['/settings/outbound', Globe, t('settings.outbound'), 'airgap aislado'],
      ['/settings/audit', Settings, t('settings.audit'), 'log registro'],
      ['/settings/backup', Settings, t('settings.backup'), 'backup copia exportar export importar import restaurar restore'],
      ['/settings/api-keys', Settings, t('settings.apikeys'), 'api key token hermes n8n agente agent'],
      ['/settings/developers', Settings, t('settings.api'), 'openapi mcp api docs herramientas tools'],
    ]
    for (const [to, I, label, kw] of pages)
      out.push({ id: `p${to}`, group: t('palette.goto'), label, keywords: kw, icon: <Ico I={I} />, run: go(to) })
    if (isAdmin) {
      out.push(
        { id: 'a-mon', group: t('palette.actions'), label: t('uptime.new'), icon: <Ico I={Plus} />, run: go('/uptime/new') },
        { id: 'a-svc', group: t('palette.actions'), label: t('home.addService'), icon: <Ico I={Plus} />, run: go('/?add=1') },
        { id: 'a-maint', group: t('palette.actions'), label: t('maint.new'), icon: <Ico I={CalendarClock} />, run: go('/uptime/maintenance?new=1') },
        {
          id: 'a-scan',
          group: t('palette.actions'),
          label: t('discovery.scanNow'),
          icon: <Ico I={Radar} />,
          run: async () => {
            try {
              await api.post('/discovery/scan')
            } catch (err) {
              return failed(err)
            }
            invalidate('/discovered')
            toast({ text: t('discovery.scanStarted') })
          },
        },
      )
      if (pilot)
        out.push({
          id: 'a-pilot',
          group: t('palette.actions'),
          label: pilot.paused ? t('pilot.resume') : t('pilot.pause'),
          keywords: t('pilot.palette'),
          icon: <Ico I={pilot.paused ? Play : Pause} />,
          run: async () => {
            try {
              setQueryData('/pilot', await api.put<PilotStatus>('/pilot', { paused: !pilot.paused }))
              invalidate('/pilot/')
              toast({ text: pilot.paused ? t('pilot.resumedToast') : t('pilot.pausedToast') })
            } catch (e) {
              toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
            }
          },
        })
    }
    out.push(
      { id: 'a-theme', group: t('palette.actions'), label: t('palette.toggleTheme'), keywords: 'dark light oscuro claro', icon: <Ico I={SunMoon} />, run: onToggleTheme },
      {
        id: 'a-lang',
        group: t('palette.actions'),
        label: lang === 'es' ? 'Switch to English' : 'Cambiar a español',
        keywords: 'idioma language',
        icon: <Ico I={Languages} />,
        run: () => setLang(lang === 'es' ? 'en' : 'es'),
      },
      { id: 'a-logout', group: t('palette.actions'), label: t('action.logout'), icon: <Ico I={LogOut} />, run: () => void logout() },
    )
    if (chat?.enabled) out.push({ id: 'a-chat', group: t('palette.actions'), label: t('chat.open'), keywords: 'ia ai chat asistente assistant preguntar ask', icon: <Ico I={MessageSquare} />, run: () => openChat() })
    if (chat?.enabled) out.push({ id: 'a-chats', group: t('palette.actions'), label: t('chat.history'), keywords: 'ia ai chat conversaciones conversations', icon: <Ico I={MessageSquare} />, run: go('/chat') })
    return out
  }, [updates, services, monitors, machines, containers, devices, pilot, chat?.enabled, t, lang, setLang, isAdmin, logout, onToggleTheme, toast])

  const results = useMemo(() => {
    const nq = norm(q.trim())
    const scored = items.map((i) => ({ i, s: score(i, nq) })).filter((x) => x.s > 0)
    if (nq) scored.sort((a, b) => b.s - a.s)
    // Keep groups contiguous in first-appearance order.
    const order: string[] = []
    scored.forEach((x) => !order.includes(x.i.group) && order.push(x.i.group))
    const limit = nq ? 8 : 5
    const out = order.flatMap((g) => scored.filter((x) => x.i.group === g).slice(0, limit).map((x) => x.i))
    if (chat?.enabled && q.trim().length > 2)
      out.push({ id: 'a-ask', group: t('chat.title'), label: t('chat.paletteAsk', { q: q.trim() }), icon: <Ico I={MessageSquare} />, run: () => openChat({ prompt: q.trim(), send: true, fresh: true }) })
    return out
  }, [items, q, chat?.enabled, t])

  useEffect(() => setSel(0), [q])
  useEffect(() => {
    list.current?.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: 'nearest' })
  }, [sel])

  const run = (item: Item) => {
    onClose()
    item.run()
  }
  const onKey = (e: KeyboardEvent) => {
    if (e.key === 'Escape') onClose()
    else if (e.key === 'ArrowDown') {
      e.preventDefault()
      setSel((s) => Math.min(results.length - 1, s + 1))
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      setSel((s) => Math.max(0, s - 1))
    } else if (e.key === 'Enter' && results[sel]) {
      e.preventDefault()
      run(results[sel])
    } else if (e.key === 'Tab') e.preventDefault()
  }

  let lastGroup = ''
  return (
    <div className="palette" onPointerDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className="palette__box" role="dialog" aria-modal="true" aria-label={t('palette.title')} onKeyDown={onKey}>
        <div className="palette__search">
          <Search />
          <input
            ref={input}
            className="palette__input"
            placeholder={t('palette.placeholder')}
            value={q}
            onChange={(e) => setQ(e.target.value)}
            role="combobox"
            aria-expanded="true"
            aria-controls="palette-list"
            aria-activedescendant={results[sel] ? `pi-${results[sel].id}` : undefined}
            aria-autocomplete="list"
          />
          <span className="kbd">Esc</span>
        </div>
        <div className="palette__list" id="palette-list" role="listbox" ref={list}>
          {results.length === 0 && <p className="palette__group">{t('palette.empty', { q })}</p>}
          {results.map((it, i) => {
            const header = it.group !== lastGroup
            lastGroup = it.group
            return (
              <div key={it.id} role="presentation">
                {header && <div className="palette__group" role="presentation">{it.group}</div>}
                <div
                  id={`pi-${it.id}`}
                  role="option"
                  aria-selected={i === sel}
                  className="palette__item"
                  onPointerMove={() => setSel(i)}
                  onClick={() => run(it)}
                >
                  {it.icon}
                  <span className="truncate">{it.label}</span>
                  {it.hint && <span className="hint truncate">{it.hint}</span>}
                  {it.id.startsWith('s') && i === sel && <ExternalLink size={14} className="faint" />}
                </div>
              </div>
            )
          })}
        </div>
        <div className="palette__foot">
          <span>
            <span className="kbd">↑</span>
            <span className="kbd">↓</span> {t('palette.move')}
          </span>
          <span>
            <span className="kbd">
              <CornerDownLeft size={11} />
            </span>{' '}
            {t('palette.open')}
          </span>
        </div>
      </div>
    </div>
  )
}
