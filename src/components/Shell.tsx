import {
  Activity,
  ArrowUpCircle,
  Bot,
  CalendarClock,
  House,
  Info,
  Lock,
  LogOut,
  Menu as MenuIcon,
  Monitor as MonitorIcon,
  Moon,
  Network,
  Pause,
  Search,
  Settings as SettingsIcon,
  MessageSquare,
  Sun,
} from 'lucide-react'
import { useEffect, useState, type ReactNode } from 'react'
import { isPreview } from '../api/client'
import { onLiveEvent, useQuery } from '../api/store'
import type { PilotStatus, UptimeSummary } from '../api/types'
import { useI18n } from '../i18n'
import { FarranestMark } from '../lib/icons'
import { Link } from '../lib/router'
import { applyTheme, getThemePref, resolveTheme } from '../lib/theme'
import { READ_ONLY_NOTE, useSession } from '../session'
import { ChatDrawer, useChatStatus } from './Chat'
import { CommandPalette } from './CommandPalette'
import { openChat } from '../lib/chat'
import { StatusDot } from './ui'

const NAV = [
  { to: '/', icon: House, key: 'nav.home' },
  { to: '/uptime', icon: Activity, key: 'nav.uptime' },
  { to: '/machines', icon: MonitorIcon, key: 'nav.machines' },
  { to: '/updates', icon: ArrowUpCircle, key: 'nav.updates' },
  { to: '/tasks', icon: CalendarClock, key: 'nav.tasks' },
  { to: '/agents', icon: Bot, key: 'nav.agents' },
] as const

// Pages to look things up, not to act: below, with Ajustes (4 Dec 2026).
const NAV_FOOT = [
  { to: '/network', icon: Network, key: 'nav.network' },
  { to: '/settings', icon: SettingsIcon, key: 'nav.settings' },
] as const

function isActive(to: string, path: string) {
  return to === '/' ? path === '/' : path === to || path.startsWith(to + '/')
}

export function Shell({ path, children }: { path: string; children: ReactNode }) {
  const { t } = useI18n()
  const { boot, user, logout } = useSession()
  const [palette, setPalette] = useState(false)
  const [theme, setTheme] = useState(() => resolveTheme(getThemePref()))
  const { data: sum, reload } = useQuery<UptimeSummary>('/uptime/summary')
  const { data: pilot } = useQuery<PilotStatus>('/pilot')
  const [announce, setAnnounce] = useState('')
  const chat = useChatStatus()
  const onChat = path === '/chat' || path.startsWith('/chat/')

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

  // Announce outages to screen readers as they happen.
  useEffect(() => onLiveEvent((type) => type === 'incident' && reload()), [reload])
  useEffect(() => {
    if (sum) setAnnounce(sum.down ? t('global.down', { n: sum.down }) : '')
  }, [sum?.down]) // eslint-disable-line react-hooks/exhaustive-deps

  const toggleTheme = () => {
    const next = theme === 'dark' ? 'light' : 'dark'
    applyTheme(next)
    setTheme(next)
  }

  const problems = (sum?.down ?? 0) + (sum?.degraded ?? 0)
  const globalStatus = !sum ? 'unknown' : sum.down ? 'down' : sum.degraded ? 'degraded' : 'up'
  const globalText = !sum
    ? '…'
    : sum.down
      ? t(sum.down === 1 ? 'global.down1' : 'global.down', { n: sum.down })
      : sum.degraded
        ? t('global.degraded', { n: sum.degraded })
        : t('global.ok')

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
          <nav className="nav">
            {NAV.map((n) => (
              <Link key={n.to} to={n.to} className="nav__item" aria-current={isActive(n.to, path) ? 'page' : undefined} title={t(n.key)}>
                <n.icon />
                <span>{t(n.key)}</span>
                {n.to === '/uptime' && problems > 0 ? (
                  <em className="nav__count" aria-label={t('global.problems', { n: problems })}>
                    {problems}
                  </em>
                ) : null}
                {n.to === '/agents' && pilot?.paused ? (
                  <em className="nav__count nav__count--paused" aria-label={t('pilot.paused')} title={t('pilot.paused')}>
                    <Pause size={12} aria-hidden="true" />
                  </em>
                ) : null}
              </Link>
            ))}
          </nav>
          <div className="sidebar__foot">
            {NAV_FOOT.map((n) => (
              <Link key={n.to} to={n.to} className="nav__item" aria-current={isActive(n.to, path) ? 'page' : undefined} title={t(n.key)}>
                <n.icon />
                <span>{t(n.key)}</span>
              </Link>
            ))}
            <div className="user-chip">
              <span className="avatar" aria-hidden="true">
                {user.username.slice(0, 2)}
              </span>
              <span className="truncate" style={{ flex: 1 }}>
                {user.username}
              </span>
              <button className="icon-btn" onClick={logout} aria-label={t('action.logout')} title={t('action.logout')}>
                <LogOut />
              </button>
            </div>
          </div>
          </div>
        </aside>
        <div className="main">
          {isPreview() && (
            <div className="preview-banner">
              <Info />
              <span>{t('preview.banner')}</span>
            </div>
          )}
          {boot.readOnly && (
            <div className="preview-banner preview-banner--quiet" id={READ_ONLY_NOTE}>
              <Lock />
              <span>{t('readOnly.note')}</span>
            </div>
          )}
          <header className="topbar">
            <Link to="/" className="brand topbar__brand" aria-label="Farranest">
              <FarranestMark />
            </Link>
            <button className="search-trigger" onClick={() => setPalette(true)}>
              <Search />
              <span>{t('palette.trigger')}</span>
              <span className="kbd">{navigator.platform.includes('Mac') ? '⌘' : 'Ctrl'}</span>
              <span className="kbd">K</span>
            </button>
            <span className="spacer" />
            {chat.data?.enabled && !onChat && (
              <button className="icon-btn" onClick={() => openChat()} aria-label={t('chat.open')} title={t('chat.open')}>
                <MessageSquare />
              </button>
            )}
            <Link to="/uptime" className="global-status">
              <StatusDot status={globalStatus} />
              <span>{globalText}</span>
            </Link>
            <button className="icon-btn" onClick={toggleTheme} aria-label={theme === 'dark' ? t('theme.toLight') : t('theme.toDark')}>
              {theme === 'dark' ? <Sun /> : <Moon />}
            </button>
          </header>
          <main id="main" tabIndex={-1}>
            {children}
          </main>
        </div>
      </div>
      <nav className="mobile-nav" aria-label={t('a11y.mainNav')}>
        <Link to="/" aria-current={path === '/' ? 'page' : undefined}>
          <House />
          {t('nav.home')}
        </Link>
        <Link to="/uptime" aria-current={isActive('/uptime', path) ? 'page' : undefined}>
          <Activity />
          {t('nav.uptimeShort')}
          {problems > 0 && <em className="nav__count">{problems}</em>}
        </Link>
        <button onClick={() => setPalette(true)}>
          <Search />
          {t('nav.search')}
        </button>
        <Link to="/more" aria-current={['/more', '/settings', '/machines', '/network', '/updates', '/tasks', '/agents'].some((p) => isActive(p, path)) ? 'page' : undefined}>
          <MenuIcon />
          {t('nav.more')}
        </Link>
      </nav>
      <div className="sr-only" aria-live="assertive">
        {announce}
      </div>
      {!onChat && chat.data?.enabled && <ChatDrawer />}
      {palette && <CommandPalette onClose={() => setPalette(false)} onToggleTheme={toggleTheme} />}
    </>
  )
}
