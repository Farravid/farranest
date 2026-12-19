// The sections Overview can show. Which ones and in what order is each person's choice (GET /account/overview);
// the catalog itself is fixed and lives in internal/overview.
import { Check, ChevronDown, Cloud, CloudDrizzle, CloudFog, CloudLightning, CloudOff, CloudRain, CloudSnow, CloudSun, Pause, Play, ShieldAlert, Sun, X, type LucideIcon } from 'lucide-react'
import { useEffect, useMemo, useState, type ReactNode } from 'react'
import { api, type ApiError } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { Approval, BackupsView, Container, Incident, Job, Machine, Monitor, PilotAction, PilotStatus, ReviewItem, Service, Status, UpdatesWidget, UptimeSummary, WeatherWidget } from '../api/types'
import { useAttention } from '../components/Shell'
import { useFeedback } from '../components/feedback'
import { ErrorState, Skeleton, StatusDot } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { Link } from '../lib/router'
import { useSession } from '../session'
import { ChangeBadge, shortDigest } from './Updates'
import { useSavePilot } from './Pilot'
import { jobPath } from './Backups'

export type SectionId = 'status' | 'attention' | 'waiting' | 'machines' | 'services' | 'tree' | 'jobs' | 'updates' | 'weather'
export interface LayoutSection {
  id: SectionId
  visible: boolean
}
export interface OverviewLayout {
  sections: LayoutSection[]
  custom: boolean
}

/** Sections that read well at half width; two in a row share a line. */
export const HALF: ReadonlySet<SectionId> = new Set(['attention', 'waiting', 'jobs', 'updates', 'weather'])

export const host = (url: string) => url.replace(/^\w+:\/\//, '').replace(/\/$/, '')

// ---------- frame ----------

export function Sec({ id, title, count, link, actions, children }: { id: string; title: string; count?: number; link?: { to: string; label: string }; actions?: ReactNode; children: ReactNode }) {
  return (
    <section className="ov-sec" aria-labelledby={`ov-${id}`}>
      <header className="ov-sec__head">
        <h2 className="ov-sec__title" id={`ov-${id}`}>
          {title}
        </h2>
        {count != null && <span className="ov-sec__count num">{count}</span>}
        <span className="spacer" />
        {actions}
        {link && (
          <Link to={link.to} className="ov-sec__link">
            {link.label}
          </Link>
        )}
      </header>
      {children}
    </section>
  )
}

/** Loading, error or the content, for a section that depends on one query. */
function Load<T>({ q, rows = 4, children }: { q: { data: T | undefined; error: ApiError | undefined; reload: () => void }; rows?: number; children: (d: T) => ReactNode }) {
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (q.data === undefined)
    return (
      <div className="ov-skel" aria-busy="true">
        {Array.from({ length: rows }, (_, i) => (
          <Skeleton key={i} h={14} w={i % 2 ? '60%' : '85%'} />
        ))}
      </div>
    )
  return <>{children(q.data)}</>
}

export function Quiet({ children, action }: { children: ReactNode; action?: ReactNode }) {
  return (
    <div className="ov-quiet">
      <span>{children}</span>
      {action}
    </div>
  )
}

// ---------- status strip ----------

type Tone = 'ok' | 'degraded' | 'down'
const RANK: Record<Tone, number> = { ok: 0, degraded: 1, down: 2 }

/** Worst state per hour over the last 24 h, from incident intervals (cert expiry is a warning, not an outage). */
export function hourlyWorst(incidents: Incident[], now = Date.now()) {
  const hour = 3_600_000
  const end = Math.ceil(now / hour) * hour
  return Array.from({ length: 24 }, (_, i) => {
    const start = end - (24 - i) * hour
    let tone: Tone = 'ok'
    const names = new Set<string>()
    for (const inc of incidents) {
      if (inc.kind === 'cert_expiring' || inc.suppressedBy != null) continue
      const a = Date.parse(inc.startedAt)
      const b = inc.endedAt ? Date.parse(inc.endedAt) : now
      if (a < start + hour && b > start) {
        const t: Tone = inc.status === 'down' ? 'down' : 'degraded'
        if (RANK[t] > RANK[tone]) tone = t
        names.add(inc.monitorName)
      }
    }
    return { start, tone, names: [...names] }
  })
}

export function StatusStrip() {
  const { t, fmt } = useI18n()
  const attention = useAttention()
  const incidents = useQuery<Incident[]>('/incidents', 30000)
  const summary = useQuery<UptimeSummary>('/uptime/summary', 30000)
  const machines = useQuery<Machine[]>('/machines', 30000)
  const containers = useQuery<Container[]>('/containers', 30000)
  const services = useQuery<Service[]>('/services', 30000)
  const hours = useMemo(() => (incidents.data ? hourlyWorst(incidents.data) : null), [incidents.data])
  const [hover, setHover] = useState<number | null>(null)
  if (incidents.error) return <ErrorState error={incidents.error} onRetry={incidents.reload} />
  const n = attention?.total
  const figures: [number | undefined, Key][] = [
    [machines.data?.filter((m) => m.status !== 'pending').length, 'ov.fig.machines'],
    [containers.data?.length, 'ov.fig.containers'],
    [services.data?.length, 'ov.fig.services'],
  ]
  const bad = hours?.filter((h) => h.tone !== 'ok') ?? []
  const span = (h: { start: number }) => `${fmt.time(h.start)}–${fmt.time(h.start + 3_600_000)}`
  return (
    <section className="ov-strip" aria-labelledby="ov-status">
      <h2 className="sr-only" id="ov-status">
        {t('ov.sec.status')}
      </h2>
      <div className="ov-strip__head">
        {n == null ? (
          <Skeleton w={160} h={18} />
        ) : (
          <Link to={n ? '/monitors/incidents' : '/monitors'} className="ov-strip__lead">
            <StatusDot status={n === 0 ? 'up' : attention!.down ? 'down' : 'degraded'} />
            <strong>{n === 0 ? t('ov.allUp') : t('ov.needAttention', { n })}</strong>
          </Link>
        )}
        <ol className="ov-trunk">
          {figures.map(([v, k]) => (
            <li key={k}>
              <span className="num">{v ?? '–'}</span> {t(k)}
            </li>
          ))}
          <li>
            <span className="num">{summary.data ? fmt.pct(summary.data.uptime24h) : '–'}</span> {t('ov.fig.uptime')}
          </li>
        </ol>
      </div>
      {!hours ? (
        <Skeleton h={28} r={6} />
      ) : (
        <figure className="ov-hours">
          <div className="ov-hours__cells" role="img" aria-label={bad.length ? t('ov.hoursBad', { n: bad.length }) : t('ov.hoursOk')} onMouseLeave={() => setHover(null)}>
            {hours.map((h, i) => (
              <span key={h.start} className="ov-hours__cell" data-tone={h.tone} onMouseEnter={() => setHover(i)} />
            ))}
            {hover != null && (
              <div className="ov-hours__tip" role="presentation" style={{ left: `${((hover + 0.5) / 24) * 100}%` }}>
                <span className="num">{span(hours[hover])}</span>
                <span className="row" style={{ gap: 6 }}>
                  <StatusDot status={hours[hover].tone === 'ok' ? 'up' : hours[hover].tone} />
                  {hours[hover].tone === 'ok' ? t('ov.hourOk') : hours[hover].names.join(', ')}
                </span>
              </div>
            )}
          </div>
          <figcaption className="ov-hours__axis num">
            <span>{fmt.time(hours[0].start)}</span>
            <span>{fmt.time(hours[12].start)}</span>
            <span>{t('ov.now')}</span>
          </figcaption>
          {bad.length > 0 && (
            <ul className="sr-only">
              {bad.map((h) => (
                <li key={h.start}>
                  {span(h)}: {t(h.tone === 'ok' ? 'status.up' : `status.${h.tone}`)} · {h.names.join(', ')}
                </li>
              ))}
            </ul>
          )}
        </figure>
      )}
    </section>
  )
}

// ---------- needs attention ----------

export function NeedsAttention() {
  const { t, fmt } = useI18n()
  const incidents = useQuery<Incident[]>('/incidents', 30000)
  const monitors = useQuery<Monitor[]>('/monitors', 30000)
  const [all, setAll] = useState(false)
  const ids = new Set(monitors.data?.map((m) => m.id))
  const open = (incidents.data ?? [])
    .filter((i) => !i.endedAt && i.suppressedBy == null)
    .sort((a, b) => (a.status === b.status ? Date.parse(a.startedAt) - Date.parse(b.startedAt) : a.status === 'down' ? -1 : 1))
  const shown = all ? open : open.slice(0, 6)
  return (
    <Sec id="attention" title={t('ov.sec.attention')} count={incidents.data ? open.length : undefined} link={{ to: '/monitors/incidents', label: t('ov.allIncidents') }}>
      <Load q={incidents}>
        {() =>
          open.length === 0 ? (
            <Quiet>
              <StatusDot status="up" /> {t('ov.attentionEmpty')}
            </Quiet>
          ) : (
            <>
              <ul className="ov-list">
                {shown.map((i) => (
                  <li key={i.id}>
                    <StatusDot status={i.status} />
                    <div className="ov-list__main">
                      <Link to={ids.has(i.monitorId) ? `/monitors/${i.monitorId}` : '/infrastructure/machines'} className="ov-strong">
                        {i.monitorName}
                      </Link>
                      <p className="ov-why" data-status={i.status}>
                        {i.message}
                      </p>
                    </div>
                    <span className="num faint" title={fmt.dateTime(i.startedAt)}>
                      {fmt.since(i.startedAt)}
                    </span>
                  </li>
                ))}
              </ul>
              <More n={open.length} shown={shown.length} open={all} onToggle={() => setAll((v) => !v)} />
            </>
          )
        }
      </Load>
    </Sec>
  )
}

function More({ n, shown, open, onToggle, limit = 6 }: { n: number; shown: number; open: boolean; onToggle: () => void; limit?: number }) {
  const { t } = useI18n()
  if (n <= limit) return null
  return (
    <button type="button" className="btn btn--ghost btn--sm ov-more" aria-expanded={open} onClick={onToggle}>
      <ChevronDown /> {open ? t('ov.showFewer') : t('ov.showAll', { n: n - shown })}
    </button>
  )
}

// ---------- waiting for you ----------

function Countdown({ until }: { until: string }) {
  const { t, fmt } = useI18n()
  const [, tick] = useState(0)
  useEffect(() => {
    const id = window.setInterval(() => tick((n) => n + 1), 30_000)
    return () => window.clearInterval(id)
  }, [])
  const left = new Date(until).getTime() - Date.now()
  return <>{left > 0 ? t('approvals.expiresIn', { d: fmt.dur(left) }) : t('approvals.expired')}</>
}

/** The one inbox of decisions: what Farranest, the autopilot or an API key can't do without a person. */
export function WaitingForYou() {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const { toast, confirm } = useFeedback()
  const review = useQuery<ReviewItem[]>('/review', 30000)
  const decisions = (review.data ?? []).filter((r) => r.kind === 'approval')
  const added = (review.data ?? []).filter((r) => r.kind === 'added')
  const hasActions = decisions.some((r) => r.resource === 'action')
  const approvals = useQuery<Approval[]>(hasActions ? '/approvals' : null)
  const [busy, setBusy] = useState(false)
  const [all, setAll] = useState(false)
  // The pilot's name for a device goes inside that device's «Is this yours?» card, not in a card of its own.
  const naming = useQuery<PilotAction[]>(decisions.some((r) => r.resource === 'pilot') ? '/pilot/actions?state=awaiting&action=devices.name' : null)
  const nameFor = new Map<string, ReviewItem>()
  for (const a of naming.data ?? []) {
    const r = decisions.find((d) => d.resource === 'pilot' && Number(d.resourceId) === a.id)
    if (r && decisions.some((d) => d.resource === 'device' && `device:${d.resourceId}` === a.target)) nameFor.set(a.target.slice('device:'.length), r)
  }
  const folded = new Set([...nameFor.values()].map((r) => r.id))
  const cards = decisions.filter((r) => !folded.has(r.id))
  const shown = all ? cards : cards.slice(0, 3)

  const decide = async (r: ReviewItem, verb: 'ack' | 'undo' | 'approve' | 'reject') => {
    if (verb === 'approve' && r.resource === 'action') {
      const ok = await confirm({ title: t('approvals.approveTitle'), body: t('approvals.approveBodyShort', { action: r.summary }), action: t('approvals.approveAction'), danger: true })
      if (!ok) return
    }
    setBusy(true)
    try {
      await api.post(`/review/${r.id}/${verb}`)
      ;['/review', '/services', '/monitors', '/machines', '/containers', '/approvals', '/devices', '/widgets/devices', '/pilot'].forEach((k) => invalidate(k))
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
    <Sec id="waiting" title={t('ov.sec.waiting')} count={review.data ? decisions.length : undefined}>
      <Load q={review}>
        {() => (
          <>
            {decisions.length === 0 ? (
              <Quiet>{t('ov.waitingEmpty')}</Quiet>
            ) : (
              <ul className="ov-dec">
                {shown.map((r) => {
                  const approval = r.resource === 'action' ? approvals.data?.find((a) => a.id === Number(r.resourceId)) : undefined
                  const name = r.resource === 'device' ? nameFor.get(String(r.resourceId)) : undefined
                  return (
                    <li key={r.id} className="well">
                      <p className="ov-dec__meta">
                        {r.resource === 'action' && <ShieldAlert size={14} aria-hidden="true" style={{ color: 'var(--down)' }} />}
                        {t(`review.res.${r.resource}` as Key)} · <span className="num">{fmt.since(r.createdAt)}</span>
                        {approval && (
                          <>
                            {' '}
                            · <Countdown until={approval.expiresAt} />
                          </>
                        )}
                      </p>
                      <p className="ov-strong">{r.resource === 'device' ? <Link to={`/infrastructure/network/${encodeURIComponent(String(r.resourceId))}`}>{r.title}</Link> : r.title}</p>
                      <p className="ov-dec__sum">
                        {r.resource === 'action' && <span style={{ color: 'var(--down)' }}>{t('review.destructive')} · </span>}
                        {r.summary}
                      </p>
                      {approval?.detail && (
                        <details className="adetail">
                          <summary>{t('approvals.detail')}</summary>
                          <pre className="code-block diff">
                            {approval.detail.split('\n').map((l, i) => (
                              <span key={i} data-op={l[0] === '+' ? 'add' : l[0] === '-' ? 'del' : undefined}>
                                {l}
                                {'\n'}
                              </span>
                            ))}
                          </pre>
                        </details>
                      )}
                      {isAdmin && (
                        <div className="ov-dec__act">
                          <button className={`btn btn--sm${r.resource === 'action' ? ' btn--danger' : ''}`} disabled={busy} onClick={() => decide(r, 'approve')}>
                            <Check /> {r.resource === 'device' ? t('device.mine') : t('machines.approve')}
                          </button>
                          <button className="btn btn--sm btn--ghost" disabled={busy} onClick={() => decide(r, 'reject')}>
                            <X /> {r.resource === 'device' ? t('device.notMine') : t('machines.reject')}
                          </button>
                        </div>
                      )}
                      {name && (
                        <div className="ov-dec__name">
                          <p className="ov-dec__meta">
                            {t('review.res.pilot')} · <span className="num">{fmt.since(name.createdAt)}</span>
                          </p>
                          <p className="ov-dec__sum">{name.title}</p>
                          {isAdmin && (
                            <div className="ov-dec__act">
                              <button className="btn btn--sm" disabled={busy} onClick={() => decide(name, 'approve')}>
                                <Check /> {t('ov.useName')}
                              </button>
                              <button className="btn btn--sm btn--ghost" disabled={busy} onClick={() => decide(name, 'reject')}>
                                <X /> {t('machines.reject')}
                              </button>
                            </div>
                          )}
                        </div>
                      )}
                    </li>
                  )
                })}
              </ul>
            )}
            <More limit={4} n={cards.length} shown={shown.length} open={all} onToggle={() => setAll((v) => !v)} />
            {added.length > 0 && (
              <div className="ov-added">
                <div className="ov-added__head">
                  <h3>{t(added.length === 1 ? 'review.addedOne' : 'review.added', { n: added.length })}</h3>
                  {isAdmin && (
                    <button className="btn btn--sm btn--ghost" disabled={busy} onClick={ackAll}>
                      <Check /> {t('review.ackAll')}
                    </button>
                  )}
                </div>
                <ul className="ov-list">
                  {added.map((r) => (
                    <li key={r.id}>
                      <span className="badge">{t(`review.res.${r.resource}` as Key)}</span>
                      <div className="ov-list__main">
                        <span className="ov-strong">{r.title}</span>
                        <p className="faint ov-clamp">{r.summary}</p>
                      </div>
                      {isAdmin && r.undoable ? (
                        <button className="btn btn--sm btn--ghost" disabled={busy} onClick={() => decide(r, 'undo')}>
                          <X /> {t('review.remove')}
                        </button>
                      ) : (
                        <span className="num faint">{fmt.since(r.createdAt)}</span>
                      )}
                    </li>
                  ))}
                </ul>
              </div>
            )}
          </>
        )}
      </Load>
    </Sec>
  )
}

// ---------- machines ----------

const pct0 = (v: number | null | undefined) => (v == null ? '–' : `${Math.round(v)} %`)
const fullest = (m: Machine) => m.disks.reduce<Machine['disks'][number] | null>((a, d) => (!a || d.pct > a.pct ? d : a), null)

function Gauge({ v, label }: { v: number | null; label: string }) {
  const level = v == null ? undefined : v >= 90 ? 'critical' : v >= 80 ? 'high' : undefined
  return (
    <span className="ov-gauge">
      <span className="num">{v == null ? '–' : `${Math.round(v)} %`}</span>
      <span className="ov-gauge__bar" role="meter" aria-label={label} aria-valuenow={v == null ? undefined : Math.round(v)} aria-valuemin={0} aria-valuemax={100}>
        {v != null && <span className="meter__fill" data-level={level} style={{ width: `${Math.min(100, v)}%` }} />}
      </span>
    </span>
  )
}

export function Machines() {
  const { t, fmt } = useI18n()
  const q = useQuery<Machine[]>('/machines', 30000)
  const list = (q.data ?? []).filter((m) => m.status !== 'pending')
  return (
    <Sec id="machines" title={t('ov.sec.machines')} count={q.data ? list.length : undefined} link={{ to: '/infrastructure/machines', label: t('ov.allMachines') }}>
      <Load q={q} rows={3}>
        {() =>
          list.length === 0 ? (
            <Quiet action={<Link to="/infrastructure/machines" className="btn btn--sm">{t('machines.add')}</Link>}>{t('widget.machinesEmpty')}</Quiet>
          ) : (
            <div className="table-wrap">
              <table className="table ov-machines">
                <thead>
                  <tr>
                    <th scope="col">{t('ov.col.machine')}</th>
                    <th scope="col" className="hide-sm">CPU</th>
                    <th scope="col" className="hide-sm">RAM</th>
                    <th scope="col">{t('ov.col.disk')}</th>
                    <th scope="col" data-align="end" className="hide-sm">
                      {t('ov.col.temp')}
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {list.map((m) => {
                    const d = fullest(m)
                    const off = m.status === 'off' || m.status === 'down'
                    return (
                      <tr key={m.id}>
                        <td>
                          <div className="ov-cellname">
                            <StatusDot status={m.status} />
                            <Link to={`/infrastructure/machines/${m.id}`} className="ov-strong">
                              {m.name}
                            </Link>
                            <span className="faint truncate hide-sm">{m.osVersion || m.os}</span>
                          </div>
                        </td>
                        {off ? (
                          <td colSpan={4} className="faint">
                            {m.status === 'off' ? t('machine.offFor', { d: fmt.since(m.statusSince) }) : t('machine.downFor', { d: fmt.since(m.statusSince) })}
                          </td>
                        ) : (
                          <>
                            <td className="hide-sm">
                              <Gauge v={m.cpu.pct} label={`${m.name} CPU`} />
                            </td>
                            <td className="hide-sm">
                              <Gauge v={m.mem.pct} label={`${m.name} RAM`} />
                            </td>
                            <td>
                              <span className="row" style={{ gap: 8 }}>
                                <Gauge v={d?.pct ?? null} label={`${m.name} ${d?.mount ?? ''}`} />
                                {d && <span className="faint mono ov-mount">{d.mount}</span>}
                              </span>
                            </td>
                            <td className="num hide-sm">{m.cpu.tempC == null ? '–' : `${Math.round(m.cpu.tempC)} °C`}</td>
                          </>
                        )}
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
          )
        }
      </Load>
    </Sec>
  )
}

// ---------- where things live ----------

const norm = (x: string) => x.toLowerCase().replace(/[^a-z0-9]/g, '')
const lastSeg = (s: Service) => (s.sourceRef.split('/').pop() ?? '').toLowerCase()
const containerStatus = (c: Container, mon?: Monitor): Status => mon?.status ?? (c.state === 'running' ? (c.health === 'unhealthy' ? 'degraded' : 'up') : c.state === 'paused' ? 'paused' : 'down')
const worst = (list: Status[]): Status => (list.includes('down') ? 'down' : list.includes('degraded') ? 'degraded' : list.includes('maintenance') ? 'maintenance' : 'up')

interface Leaf {
  key: string
  name: string
  status: Status
  latency: number | null
  why: string
}

/** Machine → compose project → containers, with the app each container serves. Containment is the point of this view. */
export function Tree() {
  const { t, fmt } = useI18n()
  const machines = useQuery<Machine[]>('/machines', 30000)
  const containers = useQuery<Container[]>('/containers', 30000)
  const services = useQuery<Service[]>('/services', 30000)
  const monitors = useQuery<Monitor[]>('/monitors', 30000)
  const nest = useMemo(() => {
    if (!machines.data || !containers.data || !services.data || !monitors.data) return null
    const mon = new Map(monitors.data.map((m) => [m.id, m]))
    const svcs = services.data.filter((s) => !s.archived && s.status !== 'retired')
    // Each service claims the one container that serves it, closest name first; the rest of its project shows as containers.
    const score = (s: Service, c: Container) => {
      const n = c.name.toLowerCase()
      if (c.serviceId === s.id) return 5
      if (s.sourceRef && lastSeg(s) === n) return 4
      if (norm(s.name) === norm(n)) return 3
      if (s.sourceRef && n.startsWith(lastSeg(s) + '-')) return 2
      return norm(s.name).startsWith(norm(n)) || norm(n).startsWith(norm(s.name)) ? 1 : 0
    }
    const claim = new Map<string, Service>()
    for (const sv of svcs) {
      let best: Container | undefined
      let top = 0
      for (const c of containers.data) {
        const v = score(sv, c)
        if (v > top && !claim.has(c.id)) [best, top] = [c, v]
      }
      if (best) claim.set(best.id, sv)
    }
    const placed = new Set([...claim.values()].map((x) => x.id))
    const byMachine = new Map<number, Map<string, Leaf[]>>()
    for (const c of [...containers.data].sort((a, b) => a.name.localeCompare(b.name))) {
      const s = claim.get(c.id)
      const first = !!s
      const m = c.monitorId != null ? mon.get(c.monitorId) : undefined
      const status = first ? s!.status : containerStatus(c, m)
      const sm = first && s!.monitorId != null ? mon.get(s!.monitorId) : m
      const leaf: Leaf = {
        key: c.id,
        name: first ? s!.name : c.name,
        status,
        latency: first && status === 'up' ? (s!.latency.at(-1) ?? null) : null,
        why: status === 'down' || status === 'degraded' ? (sm?.lastMessage ?? '') : '',
      }
      const projects = byMachine.get(c.machineId) ?? new Map<string, Leaf[]>()
      const p = c.composeProject || t('ov.tree.standalone')
      projects.set(p, [...(projects.get(p) ?? []), leaf])
      byMachine.set(c.machineId, projects)
    }
    const elsewhere: Leaf[] = [
      ...svcs
        .filter((s) => !placed.has(s.id))
        .map((s) => ({ key: 's' + s.id, name: s.name, status: s.status, latency: null, why: host(s.url) })),
      ...monitors.data
        .filter((m) => m.type !== 'docker' && m.serviceId == null && m.status !== 'retired' && !m.archivedAt)
        .map((m) => ({ key: 'm' + m.id, name: m.name, status: m.status, latency: null, why: m.type === 'push' ? '' : m.target })),
    ]
    return { byMachine, elsewhere }
  }, [machines.data, containers.data, services.data, monitors.data, t])
  const firstError = machines.error ?? containers.error ?? services.error ?? monitors.error
  const reload = () => [machines, containers, services, monitors].forEach((q) => q.reload())
  const all = machines.data ?? []
  return (
    <Sec id="tree" title={t('ov.sec.tree')}>
      <Load q={{ data: nest ?? undefined, error: firstError, reload }} rows={6}>
        {(n) => (
          <ul className="ov-tree">
            <li>
              <span className="ov-node">
                <span className="ov-node__name">{t('ov.tree.root')}</span>
                <span className="faint">{t('ov.tree.machines', { n: all.length })}</span>
              </span>
              <ul>
                {all.map((m) => {
                  const projects = [...(n.byMachine.get(m.id)?.entries() ?? [])].sort((a, b) => b[1].length - a[1].length || a[0].localeCompare(b[0]))
                  const on = m.status === 'up' || m.status === 'degraded'
                  return (
                    <li key={m.id}>
                      <span className="ov-node ov-node--machine">
                        <StatusDot status={m.status} />
                        <Link to={`/infrastructure/machines/${m.id}`} className="ov-node__name">
                          {m.name}
                        </Link>
                        <span className="faint num">
                          {m.status === 'pending'
                            ? t('ov.tree.pending')
                            : on
                              ? `CPU ${pct0(m.cpu.pct)} · RAM ${pct0(m.mem.pct)} · ${t('widget.disk').toLowerCase()} ${pct0(fullest(m)?.pct)}`
                              : m.status === 'off'
                                ? t('machine.offFor', { d: fmt.since(m.statusSince) })
                                : t('machine.downFor', { d: fmt.since(m.statusSince) })}
                        </span>
                      </span>
                      {projects.length > 0 && (
                        <ul>
                          {projects.map(([p, leaves]) => (
                            <li key={p}>
                              <span className="ov-node">
                                <StatusDot status={worst(leaves.map((l) => l.status))} />
                                <span className="ov-node__name">{p}</span>
                                <span className="faint num">{leaves.length}</span>
                              </span>
                              <ul className="ov-leaves">
                                {leaves.map((l) => (
                                  <li key={l.key}>
                                    <StatusDot status={l.status} />
                                    <span>{l.name}</span>
                                    {l.latency != null && <span className="num faint">{fmt.ms(l.latency)}</span>}
                                  </li>
                                ))}
                              </ul>
                              {leaves
                                .filter((l) => l.why)
                                .map((l) => (
                                  <p key={l.key} className="ov-why" data-status={l.status}>
                                    {l.name}: {l.why}
                                  </p>
                                ))}
                            </li>
                          ))}
                        </ul>
                      )}
                    </li>
                  )
                })}
                {n.elsewhere.length > 0 && (
                  <li>
                    <span className="ov-node ov-node--machine">
                      <StatusDot status={worst(n.elsewhere.map((l) => l.status))} />
                      <span className="ov-node__name">{t('ov.tree.elsewhere')}</span>
                      <span className="faint num">{n.elsewhere.length}</span>
                    </span>
                    <ul className="ov-flat">
                      {n.elsewhere.map((l) => (
                        <li key={l.key}>
                          <StatusDot status={l.status} />
                          <span>{l.name}</span>
                          {l.why && <span className="mono faint truncate">{l.why}</span>}
                        </li>
                      ))}
                    </ul>
                  </li>
                )}
              </ul>
            </li>
          </ul>
        )}
      </Load>
    </Sec>
  )
}

// ---------- backups and tasks ----------

const JOB_RANK: Partial<Record<Status, number>> = { down: 0, degraded: 1 }

export function Jobs() {
  const { t, fmt } = useI18n()
  const q = useQuery<BackupsView>('/backups', 60000)
  const jobs = [...(q.data?.jobs ?? [])].sort((a, b) => (JOB_RANK[a.status] ?? 2) - (JOB_RANK[b.status] ?? 2) || a.title.localeCompare(b.title))
  return (
    <Sec id="jobs" title={t('ov.sec.jobs')} count={q.data ? jobs.length : undefined} link={{ to: '/automation/backups', label: t('ov.allJobs') }}>
      <Load q={q} rows={3}>
        {() =>
          jobs.length === 0 ? (
            <Quiet action={<Link to="/automation/backups" className="btn btn--sm">{t('ov.jobsAdd')}</Link>}>{t('ov.jobsEmpty')}</Quiet>
          ) : (
            <ul className="ov-list">
              {jobs.map((j) => (
                <JobRow key={j.id} j={j} t={t} fmt={fmt} />
              ))}
            </ul>
          )
        }
      </Load>
      <PilotLine />
    </Sec>
  )
}

function JobRow({ j, t, fmt }: { j: Job; t: ReturnType<typeof useI18n>['t']; fmt: ReturnType<typeof useI18n>['fmt'] }) {
  const failed = j.status === 'down' || j.status === 'degraded'
  return (
    <li>
      <StatusDot status={j.status} />
      <div className="ov-list__main">
        <Link to={jobPath(j)} className="ov-strong ov-clamp">
          {j.title}
        </Link>
        <p className={failed ? 'ov-why' : 'faint'} data-status={failed ? j.status : undefined}>
          {j.machineName}
          {j.last ? ` · ${t('ov.jobLast', { when: fmt.rel(j.last.end ?? j.last.start) })}` : ` · ${t('ov.jobNever')}`}
          {failed && j.message ? ` · ${j.message}` : ''}
        </p>
      </div>
      {j.next ? (
        <span className="num faint" title={fmt.dateTime(j.next)}>
          {t('ov.jobNext', { when: fmt.time(j.next) })}
        </span>
      ) : (
        <span />
      )}
    </li>
  )
}

/** The autopilot's state in one line, with «Resume» when it's paused (it used to be its own widget). */
function PilotLine() {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { save, busy } = useSavePilot()
  const { data } = useQuery<PilotStatus>('/pilot', 60000)
  if (!data) return null
  return (
    <div className="ov-pilot">
      {data.paused ? <Pause aria-hidden="true" /> : <Play aria-hidden="true" />}
      <span>
        <Link to="/automation/pilot">{t('sub.automation.pilot')}</Link>
        {' · '}
        {data.paused ? t('pilot.widget.paused') : data.counts.today ? t('pilot.widget.today', { n: data.counts.today }) : t('pilot.widget.none')}
      </span>
      {data.paused && isAdmin && (
        <button className="btn btn--sm" onClick={() => save({ paused: false }, t('pilot.resumedToast'))} disabled={busy} aria-busy={busy}>
          {t('pilot.widget.resume')}
        </button>
      )}
    </div>
  )
}

// ---------- updates ----------

export function Updates() {
  const { t } = useI18n()
  const q = useQuery<UpdatesWidget>('/widgets/updates', 60000)
  return (
    <Sec id="updates" title={t('ov.sec.updates')} count={q.data?.available} link={{ to: '/containers', label: t('ov.allUpdates') }}>
      <Load q={q} rows={3}>
        {(d) =>
          d.items.length === 0 ? (
            <Quiet>
              <StatusDot status="up" /> {t('ov.updatesEmpty')}
            </Quiet>
          ) : (
            <>
              {(d.awaiting > 0 || d.inProgress > 0) && (
                <p className="faint ov-updates__sub">
                  {d.awaiting > 0 && t('ov.updAwaiting', { n: d.awaiting })}
                  {d.awaiting > 0 && d.inProgress > 0 && ' · '}
                  {d.inProgress > 0 && t('ov.updInProgress', { n: d.inProgress })}
                </p>
              )}
              <ul className="ov-list ov-list--tight">
                {d.items.slice(0, 8).map((it) => {
                  const shared = d.items.some((o) => o !== it && it.service && o.service?.id === it.service.id)
                  return (
                    <li key={it.containerId}>
                      <span />
                      <Link to={`/containers/${encodeURIComponent(it.containerId)}/update`} className="ov-strong truncate">
                        {it.service ? (shared ? `${it.service.name} · ${it.name}` : it.service.name) : it.name}
                      </Link>
                      <span className="row" style={{ gap: 8 }}>
                        <span className="mono faint truncate">
                          {it.available?.change === 'digest' ? t('ov.newBuild', { tag: it.currentTag, digest: shortDigest(it.available.digest) }) : `${it.currentTag} → ${it.available?.tag}`}
                        </span>
                        {it.state === 'failed' ? (
                          <span className="badge" data-tone="down" title={t('upd.line.failed')}>
                            {t('upd.state.failed')}
                          </span>
                        ) : (
                          it.available && <ChangeBadge change={it.available.change} />
                        )}
                      </span>
                    </li>
                  )
                })}
              </ul>
            </>
          )
        }
      </Load>
    </Sec>
  )
}

// ---------- weather ----------

const WMO: [number[], LucideIcon, Key][] = [
  [[0], Sun, 'weather.clear'],
  [[1, 2], CloudSun, 'weather.partly'],
  [[3], Cloud, 'weather.cloudy'],
  [[45, 48], CloudFog, 'weather.fog'],
  [[51, 53, 55, 56, 57], CloudDrizzle, 'weather.drizzle'],
  [[61, 63, 65, 66, 67, 80, 81, 82], CloudRain, 'weather.rain'],
  [[71, 73, 75, 77, 85, 86], CloudSnow, 'weather.snow'],
  [[95, 96, 99], CloudLightning, 'weather.storm'],
]
const wmo = (code: number) => WMO.find(([c]) => c.includes(code)) ?? WMO[2]

export function Weather() {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const q = useQuery<WeatherWidget>('/widgets/weather', 15 * 60_000)
  const unit = q.data?.units === 'imperial' ? '°F' : '°C'
  return (
    <Sec id="weather" title={t('widget.weather')} actions={q.data?.label ? <span className="faint">{q.data.label}</span> : undefined}>
      <Load q={q} rows={2}>
        {(d) =>
          !d.available ? (
            <Quiet action={d.reason === 'disabled' && isAdmin ? <Link to="/settings/weather" className="btn btn--sm">{t('ov.weatherTurnOn')}</Link> : undefined}>
              <CloudOff size={16} aria-hidden="true" /> {d.reason === 'disabled' ? t('ov.weatherOff') : d.reason === 'airgap' ? t('widget.weatherAirgap') : t('widget.weatherError')}
            </Quiet>
          ) : (
            <div className="ov-weather">
              {(() => {
                const [, Icon, key] = wmo(d.current!.code)
                return (
                  <div className="ov-weather__now">
                    <Icon aria-hidden="true" />
                    <span className="ov-weather__temp num">
                      {Math.round(d.current!.temp)}
                      {unit}
                    </span>
                    <span className="faint">
                      {t(key)} · {t('widget.wind', { v: Math.round(d.current!.wind) })} · {d.current!.humidity} %
                    </span>
                  </div>
                )
              })()}
              <ul className="ov-weather__days">
                {(d.daily ?? []).slice(0, 4).map((day) => {
                  const [, Icon, key] = wmo(day.code)
                  return (
                    <li key={day.date}>
                      <span>{fmt.weekday(day.date)}</span>
                      <Icon role="img" aria-label={t(key)} />
                      <span className="num">
                        {Math.round(day.max)}° <span className="faint">{Math.round(day.min)}°</span>
                      </span>
                    </li>
                  )
                })}
              </ul>
            </div>
          )
        }
      </Load>
    </Sec>
  )
}
