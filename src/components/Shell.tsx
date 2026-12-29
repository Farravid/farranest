import { Activity, Boxes, Ellipsis, Info, LayoutGrid, Lock, LogOut, MessageSquare, Moon, Pause, Search, Server, Settings as SettingsIcon, Sun, Unplug, User as UserIcon, Workflow, type LucideIcon } from 'lucide-react'
import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { isPreview } from '../api/client'
import { heardAt, onLiveEvent, useQuery } from '../api/store'
import type { Incident, Monitor, NewVersion, PilotStatus, ReviewItem } from '../api/types'
import { useI18n } from '../i18n'
import { closeChat, openChat, useChatDrawer, useChatStatus } from '../lib/chat'
import { FarranestMark } from '../lib/icons'
import { Link } from '../lib/router'
import { SECTIONS, sectionOf, viewOf, type SectionId } from '../lib/routes'
import { applyTheme, getThemePref, resolveTheme } from '../lib/theme'
import { READ_ONLY_NOTE, useSession } from '../session'
import { useFeedback } from './feedback'
import { Lazy, lazyNamed } from './Lazy'
import { Menu, StatusDot } from './ui'

const ChatDrawer = lazyNamed(() => import('./Chat'), 'ChatDrawer', true)
const CommandPalette = lazyNamed(() => import('./CommandPalette'), 'CommandPalette', true)

const ICONS: Record<SectionId, LucideIcon> = {
  overview: LayoutGrid,
  monitors: Activity,
  infrastructure: Server,
  containers: Boxes,
  automation: Workflow,
  settings: SettingsIcon,
}

/**
 * «Need attention» has one definition everywhere (navegacion.md, problem 2): an open incident that no other
 * incident explains. Incidents on a monitor count under Monitors; the rest (machine thresholds, disks) under
 * Infrastructure. The top bar shows the sum, so it always equals the two badges added up.
 */
/** Decisions waiting for a person: the approvals in Overview › Waiting for you. Menu, Pilot and Activity count the same list. */
export function useDecisions() {
  const review = useQuery<ReviewItem[]>('/review', 30000)
  return review.data?.filter((r) => r.kind === 'approval' && !r.deciding).length ?? 0
}

export function useAttention() {
  const incidents = useQuery<Incident[]>('/incidents', 30000)
  const monitors = useQuery<Monitor[]>('/monitors', 30000)
  return useMemo(() => {
    if (!incidents.data || !monitors.data) return null
    const ids = new Set(monitors.data.map((m) => m.id))
    const open = incidents.data.filter((i) => !i.endedAt && i.suppressedBy == null)
    const onMonitors = open.filter((i) => ids.has(i.monitorId))
    return {
      total: open.length,
      monitors: onMonitors.length,
      infrastructure: open.length - onMonitors.length,
      down: open.some((i) => i.status === 'down'),
    }
  }, [incidents.data, monitors.data])
}

const LOST_AFTER = 10_000

/** When what is shown is from, once the hub has been out of reach for a while; null with a connection. */
function useLost() {
  const [since, setSince] = useState<number | null>(null)
  useEffect(() => {
    let timer: number | undefined
    const off = onLiveEvent((type) => {
      if (type === 'lost') timer ??= window.setTimeout(() => setSince(heardAt()), LOST_AFTER)
      if (type !== 'open') return
      window.clearTimeout(timer)
      timer = undefined
      setSince(null)
    })
    return () => {
      off()
      window.clearTimeout(timer)
    }
  }, [])
  return since
}

export function Shell({ path, children }: { path: string; children: ReactNode }) {
  const { t, fmt } = useI18n()
  const lost = useLost()
  const { boot, user, logout } = useSession()
  const nv = useQuery<NewVersion>(user ? '/system/new-version' : null, 6 * 3600 * 1000)
  const [palette, setPalette] = useState(false)
  const [more, setMore] = useState(false)
  const [theme, setTheme] = useState(() => resolveTheme(getThemePref()))
  const attention = useAttention()
  const decisions = useDecisions()
  const { data: pilot } = useQuery<PilotStatus>('/pilot')
  const chat = useChatStatus()
  // Once opened it stays, closed, with what was being written.
  const drawer = useRef(false)
  drawer.current = useChatDrawer().open || drawer.current
  const { failed } = useFeedback()
  const [announce, setAnnounce] = useState('')
  const section = sectionOf(path)
  const view = viewOf(section, path)

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const typing = (e.target as HTMLElement)?.closest('input,textarea,select,[contenteditable]')
      if ((e.key === 'k' && (e.metaKey || e.ctrlKey)) || (e.key === '/' && !typing)) {
        e.preventDefault()
        setPalette((p) => !p)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  // With no saved choice the theme follows the system, also when the system changes while the app is open.
  useEffect(() => {
    const mq = window.matchMedia('(prefers-color-scheme: dark)')
    const on = () => {
      if (getThemePref() !== 'system') return
      applyTheme('system')
      setTheme(resolveTheme('system'))
    }
    mq.addEventListener('change', on)
    return () => mq.removeEventListener('change', on)
  }, [])

  useEffect(() => setMore(false), [path])

  // Screen readers hear the count change as it happens.
  useEffect(() => {
    if (attention) setAnnounce(attention.total ? countText(attention.total) : '')
  }, [attention?.total]) // eslint-disable-line react-hooks/exhaustive-deps

  const countText = (n: number) => (n === 1 ? t('attention.count1') : t('attention.count', { n }))

  const toggleTheme = () => {
    const next = theme === 'dark' ? 'light' : 'dark'
    applyTheme(next)
    setTheme(next)
  }

  const badge = (id: SectionId) => (id === 'monitors' ? attention?.monitors : id === 'infrastructure' ? attention?.infrastructure : 0) ?? 0
  const tone = !attention ? 'unknown' : attention.down ? 'down' : attention.total ? 'degraded' : 'up'
  const statusText = !attention ? t('attention.checking') : attention.total ? countText(attention.total) : t('attention.none')
  // sectionOf falls back to Overview for unknown paths (the 404); only / itself is Overview.
  const isActive = (id: SectionId) => section.id === id && (id !== 'overview' || path.split('?')[0] === '/')

  const navItem = (s: (typeof SECTIONS)[number], cls: string, short = false) => {
    const I = ICONS[s.id]
    const n = badge(s.id)
    return (
      <Link key={s.id} to={s.to} className={cls} aria-current={isActive(s.id) ? 'page' : undefined}>
        <I aria-hidden="true" />
        <span>{t(short ? (`${s.key}Short` as typeof s.key) : s.key)}</span>
        {n > 0 && (
          <em className="nav__count" data-tone="alert" aria-label={countText(n)}>
            {n}
          </em>
        )}
        {s.id === 'overview' && decisions > 0 && (
          <em className="nav__count" aria-label={t('attention.decisions', { n: decisions })}>
            {decisions}
          </em>
        )}
        {s.id === 'automation' && pilot?.paused && (
          <em className="nav__count nav__count--icon" title={t('pilot.paused')}>
            <Pause size={12} aria-hidden="true" />
            <span className="sr-only">{t('pilot.paused')}</span>
          </em>
        )}
      </Link>
    )
  }

  return (
    <>
      <a className="skip-link" href="#main">
        {t('a11y.skip')}
      </a>
      <div className="app">
        <aside className="sidebar" aria-label={t('a11y.mainNav')}>
          <div className="sidebar__inner">
            <Link to="/" className="brand">
              <FarranestMark />
              <span>Farranest</span>
            </Link>
            <nav className="nav">{SECTIONS.map((s) => navItem(s, 'nav__item'))}</nav>
            <p className="sidebar__foot num">
              {boot.demo ? `${t('shell.demo')} · ` : ''}
              {boot.version}
              {nv.data?.newer && nv.data.url && (
                <>
                  {' · '}
                  <a href={nv.data.url} target="_blank" rel="noopener noreferrer" title={t('about.newer', { v: nv.data.latest ?? '' })}>
                    {t('shell.newVersion')}
                  </a>
                </>
              )}
            </p>
          </div>
        </aside>

        <header className="topbar">
          <Link to="/" className="brand topbar__brand" aria-label="Farranest">
            <FarranestMark />
          </Link>
          <button type="button" className="search-trigger" onClick={() => setPalette(true)}>
            <Search aria-hidden="true" />
            <span>{t('palette.trigger')}</span>
            <kbd className="kbd">{navigator.platform.includes('Mac') ? '⌘ K' : 'Ctrl K'}</kbd>
          </button>
          <span className="spacer" />
          <Link to={attention && attention.monitors === 0 && attention.infrastructure > 0 ? '/infrastructure/machines' : '/monitors?f=problems'} className="global-status" data-tone={tone}>
            <StatusDot status={tone} />
            <span>{statusText}</span>
          </Link>
          <button type="button" className="icon-btn topbar__search" onClick={() => setPalette(true)} aria-label={t('nav.search')}>
            <Search />
          </button>
          {chat.data?.enabled && (
            <button type="button" className="icon-btn" onClick={() => openChat()} aria-label={t('chat.open')} title={t('chat.open')}>
              <MessageSquare />
            </button>
          )}
          <button type="button" className="icon-btn topbar__theme" onClick={toggleTheme} aria-label={theme === 'dark' ? t('theme.toLight') : t('theme.toDark')} title={theme === 'dark' ? t('theme.toLight') : t('theme.toDark')}>
            {theme === 'dark' ? <Sun /> : <Moon />}
          </button>
          <Menu
            label={t('shell.userMenu', { name: user.username })}
            triggerClass="avatar-btn"
            trigger={<span aria-hidden="true">{user.username.slice(0, 1).toUpperCase()}</span>}
            items={[
              { label: user.username, icon: <UserIcon />, href: '#/settings/account' },
              { label: t('settings.general'), icon: <SettingsIcon />, href: '#/settings/appearance' },
              { separator: true, label: '' },
              { label: t('action.logout'), icon: <LogOut />, onSelect: logout },
            ]}
          />
        </header>

        <div className="main">
          <div className="lost" role="status">
            {lost != null && (
              <div className="banner banner--quiet">
                <Unplug />
                <span>{t('shell.lost', { when: fmt.when(lost) })}</span>
              </div>
            )}
          </div>
          {isPreview() && (
            <div className="banner">
              <Info />
              <span>{t('preview.banner')}</span>
            </div>
          )}
          {boot.readOnly && (
            <div className="banner banner--quiet" id={READ_ONLY_NOTE}>
              <Lock />
              <span>{t('readOnly.note')}</span>
            </div>
          )}
          {section.views && (
            <nav className="subnav" aria-label={t(section.key)}>
              {section.views.map((v) => (
                <Link key={v.to} to={v.to} className="subnav__item" aria-current={view?.to === v.to ? 'page' : undefined}>
                  {t(v.key)}
                </Link>
              ))}
            </nav>
          )}
          <main id="main" tabIndex={-1}>
            {children}
          </main>
        </div>
      </div>

      <nav className="mobile-nav" aria-label={t('a11y.mainNav')}>
        {SECTIONS.slice(0, 4).map((s) => navItem(s, 'mobile-nav__item', true))}
        <button type="button" className="mobile-nav__item" aria-expanded={more} aria-current={isActive('automation') || isActive('settings') ? 'page' : undefined} onClick={() => setMore((m) => !m)}>
          <Ellipsis aria-hidden="true" />
          <span>{t('nav.more')}</span>
        </button>
      </nav>
      {more && (
        <>
          <div className="sheet-scrim" onClick={() => setMore(false)} />
          <nav className="sheet" aria-label={t('nav.more')} onClick={() => setMore(false)}>
            {SECTIONS.slice(4).map((s) => navItem(s, 'nav__item'))}
          </nav>
        </>
      )}

      <div className="sr-only" aria-live="assertive">
        {announce}
      </div>
      {chat.data?.enabled && drawer.current && (
        <Lazy
          onError={(err) => {
            drawer.current = false
            closeChat()
            failed(err)
          }}
        >
          <ChatDrawer />
        </Lazy>
      )}
      {palette && (
        <Lazy
          onError={(err) => {
            setPalette(false)
            failed(err)
          }}
        >
          <CommandPalette onClose={() => setPalette(false)} onToggleTheme={toggleTheme} />
        </Lazy>
      )}
    </>
  )
}
