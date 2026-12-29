// The six sections and the map from legacy paths to them.
// Link and navigate() pass every path through canonical(), so old links inside pages and typed URLs land on the new route.
import type { Key } from '../i18n'

export type SectionId = 'overview' | 'monitors' | 'infrastructure' | 'containers' | 'automation' | 'settings'

export interface SubView {
  to: string
  key: Key
}

export interface Section {
  id: SectionId
  to: string
  key: Key
  /** Tabs under the page title; the first one is where the section lands. */
  views?: SubView[]
}

export const SECTIONS: Section[] = [
  { id: 'overview', to: '/', key: 'nav.overview' },
  {
    id: 'monitors',
    to: '/monitors',
    key: 'nav.monitors',
    views: [
      { to: '/monitors', key: 'sub.monitors.list' },
      { to: '/monitors/incidents', key: 'sub.monitors.incidents' },
      { to: '/monitors/maintenance', key: 'sub.monitors.maintenance' },
    ],
  },
  {
    id: 'infrastructure',
    to: '/infrastructure',
    key: 'nav.infrastructure',
    views: [
      { to: '/infrastructure/machines', key: 'sub.infra.machines' },
      { to: '/infrastructure/network', key: 'sub.infra.network' },
      { to: '/infrastructure/map', key: 'sub.infra.map' },
    ],
  },
  {
    id: 'containers',
    to: '/containers',
    key: 'nav.containers',
    views: [
      { to: '/containers', key: 'sub.containers.list' },
      { to: '/containers/system', key: 'sub.containers.system' },
    ],
  },
  {
    id: 'automation',
    to: '/automation',
    key: 'nav.automation',
    views: [
      { to: '/automation/tasks', key: 'sub.automation.tasks' },
      { to: '/automation/backups', key: 'sub.automation.backups' },
      { to: '/automation/pilot', key: 'sub.automation.pilot' },
      { to: '/automation/review', key: 'sub.automation.review' },
      { to: '/automation/activity', key: 'sub.automation.activity' },
    ],
  },
  { id: 'settings', to: '/settings', key: 'nav.settings' },
]

const bare = (p: string) => p.split('?')[0]

export function sectionOf(path: string): Section {
  const p = bare(path)
  return SECTIONS.find((s) => s.to !== '/' && (p === s.to || p.startsWith(s.to + '/'))) ?? SECTIONS[0]
}

/** The tab a path belongs to: the longest view prefix that matches. */
export function viewOf(section: Section, path: string): SubView | undefined {
  const p = bare(path)
  const hits = (section.views ?? []).filter((v) => p === v.to || p.startsWith(v.to + '/'))
  return hits.sort((a, b) => b.to.length - a.to.length)[0]
}

const SETTINGS_RENAMED: Record<string, string> = {
  general: 'appearance',
  notifications: 'alerts',
  network: 'scanner',
  updates: 'update-policy',
  access: 'users',
  apikeys: 'api-keys',
  api: 'developers',
  widgets: 'weather',
}

/** Rewrite a legacy path (with its query) to its Farranest route; new paths come back unchanged. */
export function canonical(path: string): string {
  const [p, qs = ''] = path.split('?')
  const q = new URLSearchParams(qs)
  const s = p.split('/').filter(Boolean)
  const withQ = (to: string, keep: URLSearchParams = q) => {
    const rest = keep.toString()
    return rest ? `${to}?${rest}` : to
  }
  const drop = (...keys: string[]) => {
    const n = new URLSearchParams(q)
    keys.forEach((k) => n.delete(k))
    return n
  }
  switch (s[0]) {
    case 'uptime':
      return withQ('/monitors' + (s.length > 1 ? '/' + s.slice(1).join('/') : ''))
    case 'machines':
      if (s[1] && q.get('tab') === 'containers') return `/containers?machine=${s[1]}`
      return withQ('/infrastructure/machines' + (s[1] ? '/' + s[1] : ''))
    case 'network':
      return withQ('/infrastructure/network' + (s[1] ? '/' + s[1] : ''))
    case 'updates':
      if (!s[1]) return q.get('v') === 'system' ? withQ('/containers/system', drop('v')) : withQ('/containers')
      if (s[1] === 'system' || s[1] === 'runs') return withQ('/containers/' + s.slice(1).join('/'))
      return withQ(`/containers/${s[1]}/update`)
    case 'tasks':
      if (!s[1]) return q.get('f') === 'backup' ? withQ('/automation/backups', drop('f')) : withQ('/automation/tasks')
      if (s[1] === 'new') return q.get('plan') === '1' ? withQ('/automation/backups/new', drop('plan')) : withQ('/automation/tasks/new')
      return withQ('/automation/tasks/' + s.slice(1).join('/'))
    case 'backups':
      return withQ(s[1] ? `/automation/tasks/${s[1]}` : '/automation/backups')
    case 'jobs':
      return withQ(`/automation/tasks/${s[1] ?? ''}`.replace(/\/$/, ''))
    case 'repos':
      return withQ('/automation/backups/repos' + (s[1] ? '/' + s[1] : ''))
    case 'agents':
    case 'pilot':
      return withQ('/automation/pilot' + (s[0] === 'agents' && s[1] ? '/' + s[1] : ''))
    case 'runbooks':
      return s[1] === 'runs' && s[2] ? `/automation/activity/runs/${s[2]}` : '/automation/activity'
    case 'homelab':
    case 'more':
      return '/'
    case 'settings':
      // Pending approvals are in Overview's «Waiting for you»; decided ones in the audit log.
      if (s[1] === 'approvals') return '/'
      if (s[1] && SETTINGS_RENAMED[s[1]]) return withQ(`/settings/${SETTINGS_RENAMED[s[1]]}`)
      return path
    case 'infrastructure':
      return s.length === 1 ? '/infrastructure/machines' : path
    case 'automation':
      return s.length === 1 ? '/automation/tasks' : path
    default:
      return path
  }
}

/** A backup opens under the Backups tab, every other job under Tasks. */
export const jobPath = (j: { id: number; kind: string }) => `/automation/${j.kind === 'backup' ? 'backups' : 'tasks'}/${j.id}`

/**
 * Where to scroll after a navigation: back where the person was in a history entry they return to,
 * to the top of a new page, and nowhere (null) when only the query changed.
 */
export function scrollOnNav(from: string, to: string, saved?: number): number | null {
  if (saved !== undefined) return saved
  return from.split('?')[0] === to.split('?')[0] ? null : 0
}
