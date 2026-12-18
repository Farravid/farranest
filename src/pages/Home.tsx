import {
  Archive,
  ArchiveRestore,
  ArrowUpCircle,
  Activity,
  AlertTriangle,
  Check,
  CloudOff,
  Cloud,
  CloudDrizzle,
  CloudFog,
  CloudLightning,
  CloudRain,
  CloudSnow,
  CloudSun,
  LayoutGrid,
  MoreHorizontal,
  Pencil,
  Plus,
  Radar,
  Server,
  ShieldAlert,
  ShieldQuestion,
  ListPlus,
  Sun,
  Trash2,
  X,
  type LucideIcon,
  MessageSquare,
} from 'lucide-react'
import { useEffect, useMemo, useRef, useState, type ChangeEvent, type FormEvent } from 'react'
import { ApiError, api } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { Machine, ReviewItem, Service, UptimeSummary, WeatherWidget } from '../api/types'
import { machineLine, Meter } from './Machines'
import { UpdatesWidgetView } from './Updates'
import { NetworkWidget } from './Network'
import { PilotWidget } from './Pilot'
import { Sparkline } from '../components/charts'
import { useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, Field, LiveDot, Menu, PageHeader, Skeleton, StatusDot } from '../components/ui'
import { useI18n } from '../i18n'
import { ServiceIcon } from '../lib/icons'
import { Link, navigate } from '../lib/router'
import { useSession } from '../session'
import { useChatStatus } from '../components/Chat'
import { openChat } from '../lib/chat'

// Same order as catalog.Groups in internal/catalog.
const GROUP_ORDER = ['Multimedia', 'Fotos y archivos', 'Domótica', 'IA', 'Herramientas', 'Red', 'Seguridad', 'Infraestructura']
const host = (url: string) => url.replace(/^https?:\/\//, '').replace(/\/$/, '')

export function Home({ query }: { query: URLSearchParams }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const services = useQuery<Service[]>('/services')
  const chat = useChatStatus()
  const [editing, setEditing] = useState<Service | 'new' | null>(query.get('add') ? 'new' : null)
  const { confirm, toast } = useFeedback()

  useEffect(() => {
    if (query.get('add')) setEditing('new')
  }, [query])

  const groups = useMemo(() => {
    const m = new Map<string, Service[]>()
    for (const s of [...(services.data ?? [])].sort((a, b) => a.order - b.order)) {
      const g = s.group || t('home.ungrouped')
      m.set(g, [...(m.get(g) ?? []), s])
    }
    // Farranest's own groups (internal/catalog) in a fixed order, then a person's, then the ungrouped.
    const rank = (g: string) => {
      const i = GROUP_ORDER.indexOf(g)
      return i >= 0 ? i : g === t('home.ungrouped') ? GROUP_ORDER.length + 1 : GROUP_ORDER.length
    }
    return [...m.entries()].sort(([a], [b]) => rank(a) - rank(b) || a.localeCompare(b))
  }, [services.data, t])

  const attention = (services.data ?? []).filter((s) => s.status === 'down' || s.status === 'degraded')
  const total = services.data?.length ?? 0

  const fail = (e: unknown) => toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
  const archive = async (s: Service) => {
    const ok = await confirm({ title: t('archive.serviceTitle', { name: s.name }), body: t('archive.serviceBody'), action: t('archive.serviceAction') })
    if (!ok) return
    try {
      await api.post<Service>(`/services/${s.id}/archive`)
    } catch (e) {
      return fail(e)
    }
    ;['/services', '/monitors', '/uptime'].forEach((k) => invalidate(k))
    toast({ text: t('archive.archived', { name: s.name }), undo: { action: 'service.archive', target: s.name } })
  }

  const remove = async (s: Service) => {
    const ok = await confirm({
      title: t('home.removeTitle', { name: s.name }),
      body: t('home.removeBody'),
      action: t('home.remove'),
      danger: true,
    })
    if (!ok) return
    await api.del(`/services/${s.id}`)
    invalidate('/services')
    toast({ text: t('home.removed', { name: s.name }), undo: { action: 'service.delete', target: s.name } })
  }

  return (
    <div className="page">
      <PageHeader
        title={t('nav.overview')}
        sub={
          services.data
            ? attention.length
              ? t('home.subProblems', { n: total, p: attention.length })
              : t('home.subOk', { n: total })
            : ' '
        }
        actions={
          <>
            {chat.data?.enabled && (
              <button className="btn" onClick={() => openChat()}>
                <MessageSquare /> {t('chat.title')}
              </button>
            )}
            {isAdmin && (
              <button className="btn btn--primary" onClick={() => setEditing('new')}>
                <Plus /> {t('home.addService')}
              </button>
            )}
          </>
        }
      />
      <HomeAsk />
          {attention.length > 0 && (
        <section className="attention" aria-labelledby="att-title">
          <div className="attention__head" id="att-title">
            <AlertTriangle size={16} style={{ color: 'var(--down)' }} />
            {t('home.attention')}
          </div>
          {attention.map((s) => (
            <Link key={s.id} to={s.monitorId ? `/uptime/${s.monitorId}` : '/uptime'} className="attention__item">
              <StatusDot status={s.status} />
              <ServiceIcon icon={s.icon} name={s.name} size="sm" />
              <span className="truncate" style={{ flex: 1 }}>
                <strong style={{ fontWeight: 500 }}>{s.name}</strong>{' '}
                <span className="muted">· {t(`status.${s.status}`)}</span>
              </span>
              <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
                {t('home.seeWhy')}
              </span>
            </Link>
          ))}
        </section>
      )}
      <div className="home">
        <div style={{ minWidth: 0 }}>
          <ReviewPanel />

          {services.loading && <TilesSkeleton />}
          {services.error && <ErrorState error={services.error} onRetry={services.reload} />}
          {services.data && total === 0 && (
            <div className="panel">
              <EmptyState
                icon={<LayoutGrid />}
                title={t('home.emptyTitle')}
                body={t('home.emptyBody')}
                action={
                  isAdmin && (
                    <div className="row">
                      <button className="btn btn--primary" onClick={() => setEditing('new')}>
                        <Plus /> {t('home.addService')}
                      </button>
                      <Link to="/settings/discovery" className="btn">
                        <Radar /> {t('home.connectDocker')}
                      </Link>
                    </div>
                  )
                }
              />
            </div>
          )}
          {groups.map(([g, list]) => (
            <section key={g} className="group" aria-labelledby={`g-${g}`}>
              <div className="group__head">
                <h2 className="group__title" id={`g-${g}`}>
                  {g}
                </h2>
                <span className="faint num">{list.length}</span>
              </div>
              <div className="tiles">
                {list.map((s) => (
                  <Tile key={s.id} s={s} onEdit={() => setEditing(s)} onArchive={() => archive(s)} onRemove={() => remove(s)} />
                ))}
              </div>
            </section>
          ))}
          <ArchivedServices onError={fail} />
        </div>
        <aside className="widgets" aria-label={t('home.widgets')}>
          <UptimeWidget />
          <PilotWidget />
          <MachinesWidgetView />
          <NetworkWidget />
          <UpdatesWidgetView />
          <WeatherWidgetView />
        </aside>
      </div>
      {editing && (
        <ServiceDialog
          service={editing === 'new' ? null : editing}
          groups={groups.map(([g]) => g)}
          onClose={() => {
            setEditing(null)
            if (query.get('add')) navigate('/', true)
          }}
        />
      )}
    </div>
  )
}

function Tile({ s, onEdit, onArchive, onRemove }: { s: Service; onEdit: () => void; onArchive: () => void; onRemove: () => void }) {
  const { t, fmt } = useI18n()
  const { isAdmin, can } = useSession()
  const last = s.latency[s.latency.length - 1]
  return (
    <article className="tile" data-status={s.status} data-menu={isAdmin || undefined}>
      <a className="tile__link" href={s.url} target="_blank" rel="noopener noreferrer" aria-label={t('home.open', { name: s.name })} />
      <ServiceIcon icon={s.icon} name={s.name} />
      <div style={{ minWidth: 0 }}>
        <div className="row">
          <LiveDot status={s.status} />
          <span className="tile__name truncate">{s.name}</span>
        </div>
        <div className="tile__host truncate">{s.description || host(s.url)}</div>
        {s.usage && s.status !== 'retired' && s.status !== 'off' && (
          <div
            className="tile__usage num"
            title={t(s.usage.containers.length === 1 ? 'home.usageOne' : 'home.usage', { n: s.usage.containers.length, list: s.usage.containers.join(', ') })}
          >
            <span>CPU {fmt.pct(s.usage.cpuPct, 1)}</span>
            <span>RAM {fmt.bytes(s.usage.memBytes)}</span>
          </div>
        )}
        {s.update && (
          <Link
            to={`/updates`}
            className="tile__update"
            data-failed={s.update.state === 'failed' || undefined}
            title={t('upd.tileHint', { tag: s.update.tag, state: t(`upd.state.${s.update.state}`) })}
            style={{ position: 'relative', zIndex: 2 }}
          >
            <ArrowUpCircle /> {s.update.state === 'failed' ? t('upd.tileFailed') : t('upd.tile', { tag: s.update.tag })}
          </Link>
        )}
      </div>
      <div className="tile__side">
        {s.status === 'retired' || s.status === 'off' ? (
          <span className="muted">{t(`status.${s.status}`)}</span>
        ) : s.monitorId && s.status !== 'down' && last != null ? (
          // Latency over time lives in Disponibilidad: ~30 mini charts here drowned the status dots.
          <span className="num">{fmt.ms(last)}</span>
        ) : s.status === 'down' ? (
          <span style={{ color: 'var(--down)' }}>{t('status.down')}</span>
        ) : null}
      </div>
      {isAdmin && (
        <div className="tile__menu">
          <Menu
            label={t('home.serviceMenu', { name: s.name })}
            trigger={<MoreHorizontal />}
            items={[
              ...(s.monitorId ? [{ label: t('home.viewUptime'), icon: <Activity />, href: `#/uptime/${s.monitorId}` }] : [{ label: t('home.addMonitor'), icon: <Plus />, href: `#/uptime/new?service=${s.id}` }]),
              { label: t('action.edit'), icon: <Pencil />, onSelect: onEdit },
              { label: t('archive.action'), icon: <Archive />, onSelect: onArchive },
              ...(can('destructive')
                ? [
                    { separator: true, label: '' },
                    { label: t('home.remove'), icon: <Trash2 />, onSelect: onRemove, danger: true },
                  ]
                : []),
            ]}
          />
        </div>
      )}
    </article>
  )
}

/** Archived services: out of the tiles, one click away, never deleted. */
function ArchivedServices({ onError }: { onError: (e: unknown) => void }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { toast } = useFeedback()
  const { data } = useQuery<Service[]>('/services?archived=1')
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState<number | null>(null)
  const list = (data ?? []).filter((s) => s.archived)
  if (list.length === 0) return null
  const unarchive = async (s: Service) => {
    setBusy(s.id)
    try {
      await api.post<Service>(`/services/${s.id}/unarchive`)
      ;['/services', '/monitors', '/uptime'].forEach((k) => invalidate(k))
      toast({ text: t('archive.unarchived', { name: s.name }), undo: { action: 'service.unarchive', target: s.name } })
    } catch (e) {
      onError(e)
    } finally {
      setBusy(null)
    }
  }
  return (
    <section className="archived" aria-labelledby="archived-title">
      <button className="btn btn--ghost btn--sm archived__toggle" aria-expanded={open} aria-controls="archived-list" onClick={() => setOpen((o) => !o)}>
        <Archive /> <span id="archived-title">{open ? t('home.archivedHide') : t('home.archivedShow', { n: list.length })}</span>
      </button>
      {open && (
        <div className="panel tray" id="archived-list">
          <p className="muted archived__hint">{t('home.archivedHint')}</p>
          <div className="tray__list">
            {list.map((s) => (
              <div className="tray__item" key={s.id}>
                <ServiceIcon icon={s.icon} name={s.name} size="sm" />
                <div style={{ flex: 1, minWidth: 0 }}>
                  <div className="truncate" style={{ fontWeight: 500 }}>
                    {s.name}
                  </div>
                  <div className="tray__meta truncate">
                    {s.group ? `${s.group} · ` : ''}
                    {host(s.url)}
                  </div>
                </div>
                {isAdmin && (
                  <button className="btn btn--sm" disabled={busy === s.id} aria-busy={busy === s.id} onClick={() => unarchive(s)}>
                    <ArchiveRestore /> {t('archive.unarchive')}
                  </button>
                )}
              </div>
            ))}
          </div>
        </div>
      )}
    </section>
  )
}

function TilesSkeleton() {
  return (
    <div aria-busy="true">
      {[6, 4].map((n, g) => (
        <div className="group" key={g}>
          <div className="group__head">
            <Skeleton w={120} h={16} />
          </div>
          <div className="tiles">
            {Array.from({ length: n }, (_, i) => (
              <div className="tile" key={i}>
                <Skeleton w={36} h={36} r={9} />
                <div className="stack" style={{ gap: 6 }}>
                  <Skeleton w="70%" />
                  <Skeleton w="50%" h={10} />
                </div>
                <span />
              </div>
            ))}
          </div>
        </div>
      ))}
    </div>
  )
}

function UptimeWidget() {
  const { t, fmt } = useI18n()
  const { data, error, reload } = useQuery<UptimeSummary>('/uptime/summary')
  return (
    <section className="panel" aria-labelledby="w-uptime">
      <div className="panel__header">
        <h2 className="panel__title" id="w-uptime">
          <Link to="/uptime">{t('nav.uptime')}</Link>
        </h2>
        <span className="spacer" />
        {data && <span className="faint num" style={{ fontSize: 'var(--text-sm)' }}>{t('widget.uptime24h', { v: fmt.pct(data.uptime24h) })}</span>}
      </div>
      <div className="panel__body">
        {error ? (
          <ErrorState error={error} onRetry={reload} />
        ) : !data ? (
          <div className="stat-grid">
            {[0, 1, 2].map((i) => (
              <Skeleton key={i} h={52} r={10} />
            ))}
          </div>
        ) : data.total === 0 ? (
          <p className="muted">{t('widget.uptimeEmpty')}</p>
        ) : (
          <div className="stat-grid">
            <Link to="/uptime?f=up" className="stat">
              <span className="stat__label">
                <StatusDot status="up" /> {t('widget.ok')}
              </span>
              <span className="stat__value">{data.up}</span>
            </Link>
            <Link to="/uptime?f=problems" className="stat">
              <span className="stat__label">
                <StatusDot status={data.down ? 'down' : data.degraded ? 'degraded' : 'up'} /> {t('widget.problems')}
              </span>
              <span className="stat__value">{data.down + data.degraded}</span>
            </Link>
            <Link to="/uptime/maintenance" className="stat">
              <span className="stat__label">
                <StatusDot status="maintenance" /> {t('widget.maint')}
              </span>
              <span className="stat__value">{data.maintenance + data.paused}</span>
            </Link>
          </div>
        )}
      </div>
    </section>
  )
}

function ReviewPanel() {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const { toast, confirm } = useFeedback()
  const { data } = useQuery<ReviewItem[]>('/review')
  const [busy, setBusy] = useState(false)
  if (!data || data.length === 0) return null
  const added = data.filter((r) => r.kind === 'added')
  const approvals = data.filter((r) => r.kind === 'approval')
  const decide = async (r: ReviewItem, verb: 'ack' | 'undo' | 'approve' | 'reject') => {
    if (verb === 'approve' && r.resource === 'action') {
      const ok = await confirm({ title: t('approvals.approveTitle'), body: t('approvals.approveBodyShort', { action: r.summary }), action: t('approvals.approveAction'), danger: true })
      if (!ok) return
    }
    setBusy(true)
    try {
      await api.post(`/review/${r.id}/${verb}`)
      ;['/review', '/services', '/monitors', '/machines', '/containers', '/approvals', '/devices', '/widgets/devices'].forEach((k) => invalidate(k))
      if (verb === 'undo') toast({ text: t('review.removed', { name: r.title }) })
      if (verb === 'approve') toast({ text: t('review.approved', { name: r.title }) })
    } catch {
      toast({ text: t('error.generic.title'), tone: 'error' })
    } finally {
      setBusy(false)
    }
  }
  const ackAll = async () => {
    setBusy(true)
    try {
      await Promise.all(added.map((r) => api.post(`/review/${r.id}/ack`)))
      invalidate('/review')
    } finally {
      setBusy(false)
    }
  }
  return (
    <>
      {approvals.length > 0 && (
        <section className="panel tray" aria-labelledby="approvals-title">
          <div className="panel__header">
            <ShieldQuestion size={16} className="muted" />
            <h2 className="panel__title" id="approvals-title">
              {t('review.approvals')}
            </h2>
            <span className="faint num">{approvals.length}</span>
          </div>
          {approvals.map((r) => (
            <div className="review__item" key={r.id}>
              {r.resource === 'action' ? <ShieldAlert size={18} style={{ color: 'var(--down)', flex: 'none' }} aria-hidden="true" /> : <StatusDot status="pending" />}
              <div style={{ flex: 1, minWidth: 0 }}>
                <div style={{ fontWeight: 500 }}>
                  {r.resource === 'device' ? (
                    <Link to={`/network/${encodeURIComponent(String(r.resourceId))}`} style={{ color: 'inherit' }}>
                      {r.title}
                    </Link>
                  ) : (
                    r.title
                  )}
                </div>
                <div className="tray__meta">
                  {r.resource === 'action' && <span style={{ color: 'var(--down)' }}>{t('review.destructive')} · </span>}
                  {r.summary}
                </div>
              </div>
              {isAdmin && (
                <div className="row">
                  <button className="btn btn--sm btn--ghost" disabled={busy} onClick={() => decide(r, 'reject')}>
                    <X /> {r.resource === 'device' ? t('device.notMine') : t('machines.reject')}
                  </button>
                  <button className={`btn btn--sm${r.resource === 'action' ? ' btn--danger' : ''}`} disabled={busy} onClick={() => decide(r, 'approve')}>
                    <Check /> {r.resource === 'device' ? t('device.mine') : t('machines.approve')}
                  </button>
                </div>
              )}
            </div>
          ))}
        </section>
      )}
      {added.length > 0 && (
        <section className="panel tray" aria-labelledby="added-title">
          <div className="panel__header">
            <ListPlus size={16} className="muted" />
            <h2 className="panel__title" id="added-title">
              {t('review.added', { n: added.length })}
            </h2>
            <span className="spacer" />
            {isAdmin && (
              <button className="btn btn--sm" disabled={busy} onClick={ackAll}>
                <Check /> {t('review.ackAll')}
              </button>
            )}
          </div>
          {added.map((r) => (
            <div className="review__item" key={r.id}>
              <span className="badge">{t(`review.res.${r.resource}`)}</span>
              <div style={{ flex: 1, minWidth: 0 }}>
                <div className="truncate" style={{ fontWeight: 500 }}>
                  {r.title}
                </div>
                <div className="tray__meta">
                  {r.summary} · {fmt.rel(r.createdAt)}
                </div>
              </div>
              {isAdmin && r.undoable && (
                <button className="btn btn--sm btn--ghost" disabled={busy} onClick={() => decide(r, 'undo')}>
                  <X /> {t('review.remove')}
                </button>
              )}
            </div>
          ))}
        </section>
      )}
    </>
  )
}

function MachinesWidgetView() {
  const { t, fmt } = useI18n()
  const { data, error, reload } = useQuery<Machine[]>('/machines', 30000)
  const list = (data ?? []).filter((m) => m.status !== 'pending')
  return (
    <section className="panel" aria-labelledby="w-machines">
      <div className="panel__header">
        <h2 className="panel__title" id="w-machines">
          <Link to="/machines">{t('nav.machines')}</Link>
        </h2>
      </div>
      <div className="panel__body">
        {error ? (
          <ErrorState error={error} onRetry={reload} />
        ) : !data ? (
          <div className="stack" style={{ gap: 12 }}>
            <Skeleton h={14} w="40%" />
            <Skeleton h={28} />
            <Skeleton h={14} w="40%" />
            <Skeleton h={28} />
          </div>
        ) : list.length === 0 ? (
          <div className="stack" style={{ gap: 10 }}>
            <p className="muted">{t('widget.machinesEmpty')}</p>
            <Link to="/machines" className="btn btn--sm" style={{ alignSelf: 'flex-start' }}>
              <Server /> {t('machines.add')}
            </Link>
          </div>
        ) : (
          list.map((m) => (
            <Link to={`/machines/${m.id}`} className="machine" key={m.id} style={{ color: 'inherit', textDecoration: 'none' }}>
              <div style={{ minWidth: 0 }}>
                <div className="row">
                  <StatusDot status={m.status} />
                  <span style={{ fontWeight: 500 }}>{m.name}</span>
                </div>
                {m.status !== 'up' && (
                  <div className="faint" style={{ fontSize: 'var(--text-xs)' }}>
                    {machineLine(m, t, fmt.since)}
                  </div>
                )}
              </div>
              {m.status === 'off' ? <span /> : <Sparkline values={m.series.cpu} width={72} height={18} />}
              {m.status !== 'off' && (
                <div className="meters">
                  <Meter label="CPU" value={m.cpu.pct} />
                  <Meter label="RAM" value={m.mem.pct} />
                  {m.gpus[0] ? <Meter label="GPU" value={m.gpus[0].busyPct} /> : <Meter label={t('widget.disk')} value={m.disks[0]?.pct ?? null} />}
                </div>
              )}
            </Link>
          ))
        )}
      </div>
    </section>
  )
}

const WMO: [number[], LucideIcon, string][] = [
  [[0], Sun, 'weather.clear'],
  [[1, 2], CloudSun, 'weather.partly'],
  [[3], Cloud, 'weather.cloudy'],
  [[45, 48], CloudFog, 'weather.fog'],
  [[51, 53, 55, 56, 57], CloudDrizzle, 'weather.drizzle'],
  [[61, 63, 65, 66, 67, 80, 81, 82], CloudRain, 'weather.rain'],
  [[71, 73, 75, 77, 85, 86], CloudSnow, 'weather.snow'],
  [[95, 96, 99], CloudLightning, 'weather.storm'],
]
function wmo(code: number) {
  return WMO.find(([c]) => c.includes(code)) ?? WMO[2]
}

function WeatherWidgetView() {
  const { t, fmt } = useI18n()
  const { data, error, reload } = useQuery<WeatherWidget>('/widgets/weather', 15 * 60_000)
  if (data && !data.available && data.reason === 'disabled') return null
  const unit = data?.units === 'imperial' ? '°F' : '°C'
  return (
    <section className="panel" aria-labelledby="w-weather">
      <div className="panel__header">
        <h2 className="panel__title" id="w-weather">
          {t('widget.weather')}
        </h2>
        <span className="spacer" />
        {data?.label && <span className="faint">{data.label}</span>}
      </div>
      <div className="panel__body">
        {error ? (
          <ErrorState error={error} onRetry={reload} />
        ) : !data ? (
          <Skeleton h={96} r={10} />
        ) : !data.available ? (
          <div className="row muted">
            <CloudOff size={18} />
            <span>{data.reason === 'airgap' ? t('widget.weatherAirgap') : t('widget.weatherError')}</span>
          </div>
        ) : (
          <>
            {(() => {
              const [, Icon, key] = wmo(data.current!.code)
              return (
                <div className="weather">
                  <span className="weather__icon">
                    <Icon />
                  </span>
                  <div>
                    <div className="widget__value">
                      {Math.round(data.current!.temp)}
                      {unit}
                    </div>
                    <div className="faint" style={{ fontSize: 'var(--text-sm)' }}>
                      {t(key as 'weather.clear')} · {t('widget.wind', { v: Math.round(data.current!.wind) })} · {data.current!.humidity} %
                    </div>
                  </div>
                </div>
              )
            })()}
            <div className="forecast">
              {data.daily!.slice(0, 4).map((d) => {
                const [, Icon, key] = wmo(d.code)
                return (
                  <div className="forecast__day" key={d.date} title={t(key as 'weather.clear')}>
                    <span>{fmt.weekday(d.date)}</span>
                    <Icon aria-label={t(key as 'weather.clear')} />
                    <span className="num">
                      <strong style={{ color: 'var(--text)', fontWeight: 500 }}>{Math.round(d.max)}°</strong> {Math.round(d.min)}°
                    </span>
                  </div>
                )
              })}
            </div>
          </>
        )}
      </div>
    </section>
  )
}

function ServiceDialog({ service, groups, onClose }: { service: Service | null; groups: string[]; onClose: () => void }) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const ref = useRef<HTMLDialogElement>(null)
  const [form, setForm] = useState({
    name: service?.name ?? '',
    url: service?.url ?? 'https://',
    group: service?.group ?? '',
    icon: service?.icon ?? '',
    description: service?.description ?? '',
    createMonitor: true,
  })
  const [err, setErr] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    ref.current?.showModal()
  }, [])

  const set = (k: keyof typeof form) => (e: ChangeEvent<HTMLInputElement>) =>
    setForm((f) => ({ ...f, [k]: e.target.type === 'checkbox' ? e.target.checked : e.target.value }))

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    const errors: Record<string, string> = {}
    if (!form.name.trim()) errors.name = t('form.required')
    try {
      const u = new URL(form.url)
      if (!/^https?:$/.test(u.protocol)) throw 0
    } catch {
      errors.url = t('form.invalidUrl')
    }
    setErr(errors)
    if (Object.keys(errors).length) return
    setBusy(true)
    try {
      if (service) await api.patch(`/services/${service.id}`, form)
      else await api.post('/services', form)
      invalidate('/services')
      invalidate('/monitors')
      toast({
        text: service ? t('home.saved', { name: form.name }) : t('home.added', { name: form.name }),
        undo: { action: service ? 'service.update' : 'service.create', target: form.name },
      })
      ref.current?.close()
      onClose()
    } catch {
      setErr({ form: t('error.generic.title') })
    } finally {
      setBusy(false)
    }
  }

  return (
    <dialog ref={ref} className="dialog dialog--wide" onClose={onClose} aria-labelledby="svc-title">
      <form onSubmit={submit} noValidate>
        <div className="dialog__body stack">
          <h2 id="svc-title">{service ? t('home.editService') : t('home.addService')}</h2>
          <div className="form-grid">
            <Field label={t('form.name')} error={err.name}>
              {(id, d) => <input id={id} aria-describedby={d} className="input" value={form.name} onChange={set('name')} autoFocus aria-invalid={!!err.name} />}
            </Field>
            <Field label={t('form.group')} hint={t('form.groupHint')}>
              {(id, d) => (
                <>
                  <input id={id} aria-describedby={d} className="input" list="groups" value={form.group} onChange={set('group')} />
                  <datalist id="groups">
                    {groups.map((g) => (
                      <option key={g} value={g} />
                    ))}
                  </datalist>
                </>
              )}
            </Field>
            <Field label={t('form.url')} error={err.url} className="span-2">
              {(id, d) => <input id={id} aria-describedby={d} className="input mono" inputMode="url" value={form.url} onChange={set('url')} aria-invalid={!!err.url} />}
            </Field>
            <Field label={t('form.icon')} hint={t('form.iconHint')}>
              {(id, d) => (
                <div className="row">
                  <ServiceIcon icon={form.icon} name={form.name || '?'} size="sm" />
                  <input id={id} aria-describedby={d} className="input" value={form.icon} onChange={set('icon')} placeholder="jellyfin" />
                </div>
              )}
            </Field>
            <Field label={t('form.description')}>
              {(id) => <input id={id} className="input" value={form.description} onChange={set('description')} />}
            </Field>
            {!service && (
              <label className="row span-2" style={{ gap: 10 }}>
                <input type="checkbox" checked={form.createMonitor} onChange={set('createMonitor')} />
                <span>{t('home.alsoMonitor')}</span>
              </label>
            )}
          </div>
          {err.form && (
            <div className="callout" data-tone="error" role="alert">
              <AlertTriangle />
              {err.form}
            </div>
          )}
        </div>
        <div className="dialog__foot">
          <button type="button" className="btn btn--ghost" onClick={() => ref.current?.close()}>
            {t('action.cancel')}
          </button>
          <button className="btn btn--primary" disabled={busy} aria-busy={busy}>
            {service ? t('action.save') : t('home.addService')}
          </button>
        </div>
      </form>
    </dialog>
  )
}


/** «Pregúntale a Farranest…»: one line that opens the assistant with the question. */
function HomeAsk() {
  const { t } = useI18n()
  const status = useChatStatus()
  const [q, setQ] = useState('')
  if (!status.data?.enabled) return null
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (!q.trim()) return openChat()
    openChat({ prompt: q.trim(), send: true, fresh: true })
    setQ('')
  }
  return (
    <form className="home-ask" onSubmit={submit} role="search" aria-label={t('chat.title')}>
      <MessageSquare aria-hidden="true" />
      <label htmlFor="home-ask" className="sr-only">
        {t('chat.askHome')}
      </label>
      <input id="home-ask" className="home-ask__input" placeholder={t('chat.askHome')} value={q} maxLength={4000} onChange={(e) => setQ(e.target.value)} autoComplete="off" />
      <button type="submit" className="btn btn--sm">
        {t('chat.ask')}
      </button>
    </form>
  )
}
