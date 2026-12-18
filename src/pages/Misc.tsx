import {
  ArrowUpCircle,
  Bot,
  CalendarClock,
  ChevronRight,
  Compass,
  Globe,
  History,
  Monitor as MonitorIcon,
  Network,
  Settings as SettingsIcon,
  type LucideIcon,
} from 'lucide-react'
import { EmptyState, PageHeader } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { Link } from '../lib/router'

export function More() {
  const { t } = useI18n()
  const items: [string, LucideIcon, Key, string?][] = [
    ['/machines', MonitorIcon, 'nav.machines'],
    ['/network', Network, 'nav.network'],
    ['/updates', ArrowUpCircle, 'nav.updates'],
    ['/tasks', CalendarClock, 'nav.tasks'],
    ['/agents', Bot, 'nav.agents'],
    ['/uptime/incidents', History, 'uptime.incidents'],
    ['/settings/outbound', Globe, 'settings.outbound'],
    ['/settings', SettingsIcon, 'nav.settings'],
  ]
  return (
    <div className="page">
      <PageHeader title={t('nav.more')} />
      <nav className="panel" aria-label={t('nav.more')}>
        {items.map(([to, I, key, hint]) => (
          <Link key={to} to={to} className="attention__item" style={{ borderTop: to === '/machines' ? 0 : undefined, minHeight: 52 }}>
            <I size={18} className="muted" />
            <span style={{ flex: 1 }}>{t(key)}</span>
            {hint && <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>{hint}</span>}
            <ChevronRight size={16} className="faint" />
          </Link>
        ))}
      </nav>
    </div>
  )
}

export function NotFound() {
  const { t } = useI18n()
  return (
    <div className="page">
      <EmptyState
        center
        icon={<Compass />}
        title={t('notFound.title')}
        body={t('notFound.body')}
        action={
          <Link to="/" className="btn">
            {t('notFound.home')}
          </Link>
        }
      />
    </div>
  )
}
