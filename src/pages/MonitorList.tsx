import { Activity, Archive, ArchiveRestore, Eye, MoreHorizontal, Pause, Pencil, Play, Plus, RefreshCw, Search, Trash2 } from 'lucide-react'
import { Fragment, useMemo, useState } from 'react'
import { useQuery } from '../api/store'
import type { Heartbeat, Incident, Machine, Monitor, Service, Status, UptimeSummary } from '../api/types'
import { HeartbeatBar } from '../components/charts'
import { useAttention } from '../components/Shell'
import { EmptyState, ErrorState, LiveDot, Menu, PageHeader, Segmented, Skeleton, StatusDot } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { groupRank } from '../lib/groups'
import { Link } from '../lib/router'
import { useSession } from '../session'
import { ConfigFileProblem, ManagedBadge } from './ConfigFile'
import { useMonitorActions } from './Uptime'

type Filter = 'all' | 'attention' | 'up' | 'maintenance' | 'paused' | 'retired' | 'archived'
type GroupBy = 'app' | 'machine' | 'none'

const rank: Record<Status, number> = {
  down: 0,
  degraded: 1,
  unknown: 2,
  pending: 2,
  maintenance: 3,
  up: 4,
  paused: 5,
  off: 5,
  retired: 6,
}
const isProblem = (s: Status) => s === 'down' || s === 'degraded'
const groupByKey = 'farranest.monitors.groupBy'
const BEATS = 30

/** Container monitors are named «<container> (container)»; the container name alone says it. */
export function monitorLabel(m: Monitor) {
  return m.type === 'docker' && / \((contenedor|container)\)$/.test(m.name) ? m.target : m.name
}

const squash = (s: string) => s.toLowerCase().replace(/[^a-z0-9]/g, '')

/**
 * The service a container belongs to, by the same rule as the server's update inventory
 * (internal/updates/inventory.go, matchService): the Docker-discovered service of that container, then a
 * service named like the container or its prefix up to a dash («immich-server» → Immich, «paperless» → Paperless-ngx).
 */
function serviceOf(container: string, services: Service[]) {
  const n = container.toLowerCase()
  const docker = services.find((s) => s.source === 'docker' && [s.sourceRef, s.sourceRef.split('/').pop() ?? ''].some((r) => squash(r) === squash(n)))
  if (docker) return docker
  return services.find((s) => {
    const sn = s.name.toLowerCase().replaceAll(' ', '-')
    return sn === n || n.startsWith(sn + '-') || sn.startsWith(n + '-') || squash(sn) === squash(n)
  })
}

export interface MonitorRowData {
  /** The service's own check (HTTP, TCP…), or a lone monitor. */
  m: Monitor
  /** Container monitors of the same app, shown inside this row rather than as rows of their own. */
  parts: Monitor[]
  /** The row's state: the check's own, unless one of its containers has a problem. */
  status: Status
  /** Shown group name; groupKey is the same group as stored, to group by. */
  group: string
  groupKey: string
  machineId?: number
}

/** One row per app: a container monitor whose service already has a check folds into that check's row. */
export function foldMonitors(monitors: Monitor[], services: Service[]): MonitorRowData[] {
  const byId = new Map(monitors.map((m) => [m.id, m]))
  const parts = new Map<number, Monitor[]>()
  const folded = new Set<number>()
  for (const m of monitors) {
    if (m.type !== 'docker' || m.serviceId != null) continue
    const main = serviceOf(m.target, services)?.monitorId
    if (main == null || main === m.id || !byId.has(main) || byId.get(main)!.archivedAt) continue
    parts.set(main, [...(parts.get(main) ?? []), m])
    folded.add(m.id)
  }
  return monitors
    .filter((m) => !folded.has(m.id))
    .map((m) => {
      const ps = parts.get(m.id) ?? []
      const worstPart = ps.filter((p) => isProblem(p.status)).sort((a, b) => rank[a.status] - rank[b.status])[0]
      const status = worstPart && rank[worstPart.status] < rank[m.status] ? worstPart.status : m.status
      const svc = services.find((s) => s.id === m.serviceId)
      const project = m.place?.app || ps.find((p) => p.place?.app)?.place?.app || ''
      return {
        m,
        parts: ps,
        status,
        group: m.group || svc?.group || project,
        groupKey: m.group || svc?.groupKey || project,
        machineId: m.place?.machineId ?? ps.find((p) => p.place?.machineId)?.place?.machineId,
      }
    })
}

interface Band {
  key: string
  label: string
  machine?: Machine
  rows: MonitorRowData[]
}

export function MonitorList({ query }: { query: URLSearchParams }) {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const attention = useAttention()
  const [filter, setFilter] = useState<Filter>(() => {
    const f = query.get('f')
    return f === 'problems' || f === 'down' ? 'attention' : ((f as Filter) ?? 'all')
  })
  const [groupBy, setGroupByState] = useState<GroupBy>(() => (localStorage.getItem(groupByKey) as GroupBy) || 'app')
  const setGroupBy = (g: GroupBy) => {
    localStorage.setItem(groupByKey, g)
    setGroupByState(g)
  }
  const [q, setQ] = useState('')
  const active = useQuery<Monitor[]>('/monitors')
  const withArchived = useQuery<Monitor[]>('/monitors?archived=1')
  const services = useQuery<Service[]>('/services')
  const machines = useQuery<Machine[]>('/machines')
  const incidents = useQuery<Incident[]>('/incidents')
  const summary = useQuery<UptimeSummary>('/uptime/summary', 30000)
  // One request for every row's checks, keyed by monitor id.
  const beats = useQuery<Record<string, Heartbeat[]>>(`/monitors/heartbeats?limit=${BEATS}`)
  const machineOf = (id?: number) => (id ? machines.data?.find((x) => x.id === id) : undefined)

  const archived = useMemo(() => (withArchived.data ?? []).filter((m) => m.archivedAt), [withArchived.data])
  const rows = useMemo(() => foldMonitors(active.data ?? [], services.data ?? []), [active.data, services.data])
  // «Need attention» is an open incident nobody else explains, the same rule as the badges (useAttention).
  const open = useMemo(() => new Set((incidents.data ?? []).filter((i) => !i.endedAt && i.suppressedBy == null).map((i) => i.monitorId)), [incidents.data])
  const needs = (r: MonitorRowData) => [r.m, ...r.parts].some((m) => open.has(m.id) || isProblem(m.status))

  const counts = useMemo(() => {
    const c = {
      all: rows.length,
      attention: 0,
      up: 0,
      maintenance: 0,
      paused: 0,
      retired: 0,
      archived: archived.length,
    }
    for (const r of rows) {
      if (needs(r)) c.attention++
      else if (r.status === 'up') c.up++
      else if (r.status === 'maintenance') c.maintenance++
      else if (r.status === 'paused') c.paused++
      else if (r.status === 'retired') c.retired++
    }
    return c
  }, [rows, archived, open]) // eslint-disable-line react-hooks/exhaustive-deps

  const nq = q.trim().toLowerCase()
  const visible = useMemo(() => {
    const list =
      filter === 'archived'
        ? archived.map((m): MonitorRowData => ({
            m,
            parts: [],
            status: 'off',
            group: m.group || m.place?.app || '',
            groupKey: m.group || m.place?.app || '',
            machineId: m.place?.machineId,
          }))
        : rows
    return list.filter((r) => {
      if (filter === 'attention' && !needs(r)) return false
      if ((filter === 'up' || filter === 'maintenance' || filter === 'paused' || filter === 'retired') && (needs(r) || r.status !== filter)) return false
      if (!nq) return true
      const machine = machineOf(r.machineId)?.name ?? ''
      return [r.m.name, r.m.target, r.group, machine, ...r.parts.map((p) => p.target)].some((s) => s.toLowerCase().includes(nq))
    })
  }, [rows, archived, filter, nq, open, machines.data]) // eslint-disable-line react-hooks/exhaustive-deps

  const bands = useMemo(() => {
    const other = (r: MonitorRowData) =>
      r.m.type === 'push' ? t('monitors.group.jobs') : r.m.type === 'docker' ? t('monitors.group.containers') : t('monitors.group.other')
    const out = new Map<string, Band>()
    for (const r of visible) {
      let key: string
      let label: string
      if (groupBy === 'machine') {
        key = String(r.machineId ?? 0)
        label = machineOf(r.machineId)?.name ?? t('uptime.noMachine')
      } else if (groupBy === 'app') {
        label = r.group || other(r)
        key = (r.groupKey || label).toLowerCase()
      } else {
        key = label = ''
      }
      let b = out.get(key)
      if (!b)
        out.set(
          key,
          (b = {
            key,
            label,
            machine: groupBy === 'machine' ? machineOf(r.machineId) : undefined,
            rows: [],
          }),
        )
      // Prefer the capitalised spelling when a service group and a compose project name meet.
      if (label !== b.label && label < b.label) b.label = label
      b.rows.push(r)
    }
    const worst = (b: Band) => Math.min(...b.rows.map((r) => rank[r.status]))
    // Bands without a name of their own go last, «Ungrouped» the very last.
    const ungrouped = (b: Band) => [t('monitors.group.jobs'), t('monitors.group.containers'), t('uptime.noMachine'), t('monitors.group.other')].indexOf(b.label)
    for (const b of out.values()) b.rows.sort((a, c) => rank[a.status] - rank[c.status] || monitorLabel(a.m).localeCompare(monitorLabel(c.m)))
    // By app, the same order as Overview's Services; by machine, the worst first.
    const order = (b: Band) => (groupBy === 'app' ? groupRank(b.label) : worst(b))
    return [...out.values()].sort(
      (a, b) => ungrouped(a) - ungrouped(b) || order(a) - order(b) || a.label.localeCompare(b.label),
    )
  }, [visible, groupBy, machines.data, t]) // eslint-disable-line react-hooks/exhaustive-deps

  const avg = summary.data?.uptime24h ?? null
  const sub = active.data && (
    <span className="figures">
      <span>{t('monitors.fig.checks', { n: rows.length })}</span>
      {attention && (
        <span data-tone={attention.monitors > 0 ? 'down' : undefined}>
          {attention.monitors > 0 ? t('monitors.fig.attention', { n: attention.monitors }) : t('monitors.fig.allFine')}
        </span>
      )}
      {avg != null && <span>{t('monitors.fig.uptime', { p: fmt.pct(avg, 2) })}</span>}
    </span>
  )

  const chips: [Filter, Key][] = [
    ['all', 'uptime.f.all'],
    ['attention', 'monitors.f.attention'],
    ['up', 'uptime.f.up'],
    ['maintenance', 'uptime.f.maintenance'],
    ['paused', 'uptime.f.paused'],
    ['retired', 'status.retired'],
    ['archived', 'uptime.f.archived'],
  ]
  const source = filter === 'archived' ? withArchived : active
  const ready = source.data && services.data

  return (
    <div className="page">
      <PageHeader
        title={t('nav.monitors')}
        sub={sub}
        actions={
          isAdmin && (
            <Link to="/monitors/new" className="btn btn--primary">
              <Plus /> {t('uptime.new')}
            </Link>
          )
        }
      />
      <ConfigFileProblem />
      <div className="toolbar">
        <div className="filter-tabs" role="group" aria-label={t('uptime.filter')}>
          {chips.map(([f, key]) =>
            f !== 'all' && f !== 'attention' && f !== filter && counts[f] === 0 ? null : (
              <button key={f} aria-pressed={filter === f} onClick={() => setFilter(f)}>
                {f === 'attention' && counts.attention > 0 && <StatusDot status="down" />}
                {t(key)} <span className="count">{ready ? counts[f] : ''}</span>
              </button>
            ),
          )}
        </div>
        <div className="toolbar__end">
          {filter !== 'archived' && (
            <Segmented
              label={t('uptime.group')}
              value={groupBy}
              onChange={setGroupBy}
              options={[
                { value: 'app', label: t('uptime.group.app') },
                { value: 'machine', label: t('uptime.group.machine') },
                { value: 'none', label: t('uptime.group.none') },
              ]}
            />
          )}
          <div className="search-input">
            <Search />
            <input
              className="input"
              type="search"
              placeholder={t('monitors.search')}
              value={q}
              onChange={(e) => setQ(e.target.value)}
              aria-label={t('monitors.search')}
            />
          </div>
        </div>
      </div>

      {source.error ? (
        <ErrorState error={source.error} onRetry={source.reload} />
      ) : !ready ? (
        <TableSkeleton />
      ) : filter === 'archived' && archived.length === 0 ? (
        <EmptyState icon={<Archive />} title={t('archive.emptyMonitors')} body={t('archive.emptyMonitorsBody')} />
      ) : filter !== 'archived' && rows.length === 0 ? (
        <EmptyState
          icon={<Activity />}
          title={t('uptime.emptyTitle')}
          body={t('uptime.emptyBody')}
          action={
            isAdmin && (
              <Link to="/monitors/new" className="btn btn--primary">
                <Plus /> {t('uptime.new')}
              </Link>
            )
          }
        />
      ) : visible.length === 0 ? (
        <EmptyState
          icon={<Search />}
          title={filter === 'attention' && !nq ? t('uptime.noProblemsTitle') : t('uptime.noMatchTitle')}
          body={filter === 'attention' && !nq ? t('uptime.noProblemsBody') : t('uptime.noMatchBody')}
        />
      ) : (
        <div className="table-wrap">
          <table className="table table--compact mon-table" aria-label={t('nav.monitors')}>
            <thead>
              <tr>
                <th className="mon-table__state">{t('monitors.col.state')}</th>
                <th>{t('monitors.col.name')}</th>
                <th className="hide-lg">{t('monitors.col.type')}</th>
                <th className="hide-md">{t('monitors.col.target')}</th>
                <th data-align="end" className="hide-sm">
                  {t('monitors.col.latency')}
                </th>
                <th data-align="end">24 h</th>
                <th data-align="end" className="hide-lg">
                  30 d
                </th>
                <th className="hide-sm mon-table__beats">{t('monitors.col.checks', { n: BEATS })}</th>
                <th>
                  <span className="sr-only">{t('monitors.col.actions')}</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {bands.map((b) => (
                <Fragment key={b.key}>
                  {groupBy !== 'none' && (
                    <tr className="table__group">
                      <td colSpan={9}>
                        {b.machine ? (
                          <span className="row" style={{ gap: 'var(--s-2)' }}>
                            <StatusDot status={b.machine.status} />
                            <Link to={`/infrastructure/machines/${b.machine.id}`}>{b.label}</Link>
                            <span className="faint num">{b.rows.length}</span>
                          </span>
                        ) : (
                          <>
                            {b.label} <span className="faint num">{b.rows.length}</span>
                          </>
                        )}
                      </td>
                    </tr>
                  )}
                  {b.rows.map((r) => (filter === 'archived' ? <ArchivedRow key={r.m.id} m={r.m} /> : <MonitorRow key={r.m.id} r={r} beats={beats.data ? (beats.data[r.m.id] ?? []) : undefined} />))}
                </Fragment>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}

function TableSkeleton() {
  return (
    <div className="table-wrap" aria-busy="true">
      <table className="table table--compact">
        <tbody>
          {Array.from({ length: 12 }, (_, i) => (
            <tr key={i}>
              <td style={{ width: 120 }}>
                <Skeleton w={70} h={10} />
              </td>
              <td>
                <Skeleton w={`${30 + ((i * 17) % 40)}%`} h={10} />
              </td>
              <td className="hide-sm">
                <Skeleton h={14} />
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

/** «HTTP», «HTTP + container», «HTTP + 4 containers». */
function typeOf(r: MonitorRowData, t: ReturnType<typeof useI18n>['t']) {
  const own = t(`monitors.type.${r.m.type}` as Key)
  if (r.parts.length === 0) return own
  return r.parts.length === 1 ? t('monitors.type.plusOne', { type: own }) : t('monitors.type.plusMany', { type: own, n: r.parts.length })
}

function targetOf(m: Monitor) {
  if (m.type === 'push') return '—'
  return m.target.replace(/^https?:\/\//, '').replace(/\/$/, '')
}

/** Why a row is not fine, in the problem's own words; healthy rows carry no message. */
function reasonOf(r: MonitorRowData, t: ReturnType<typeof useI18n>['t']) {
  if (isProblem(r.m.status)) return r.m.lastMessage
  const part = r.parts.find((p) => isProblem(p.status))
  if (part)
    return t('monitors.containerProblem', {
      name: part.target,
      status: t(`status.${part.status}` as Key).toLowerCase(),
      msg: part.lastMessage,
    })
  return ''
}

function StateCell({ status, since, silenced }: { status: Status; since?: string; silenced?: boolean }) {
  const { t, fmt } = useI18n()
  const dur = since && status !== 'up' && status !== 'unknown' ? fmt.since(since) : ''
  return (
    <span className="state-cell" data-status={status} title={dur ? `${t(`status.${status}` as Key)} · ${dur}` : undefined}>
      <LiveDot status={status} />
      <span className="state-cell__word">
        {t(`status.${status}` as Key)}
        {dur && <span className="state-cell__since"> · {dur}</span>}
        {silenced && ` · ${t('monitor.silenced')}`}
      </span>
    </span>
  )
}

function MonitorRow({ r, beats }: { r: MonitorRowData; beats?: Heartbeat[] }) {
  const { t, fmt } = useI18n()
  const { isAdmin, can } = useSession()
  const { m } = r
  const actions = useMonitorActions(m)
  const reason = reasonOf(r, t)
  return (
    <tr data-status={r.status}>
      <td className="mon-table__state">
        <StateCell
          status={r.status}
          since={r.status === m.status ? m.statusSince : r.parts.find((p) => p.status === r.status)?.statusSince}
          silenced={m.suppressedBy != null}
        />
      </td>
      <td className="mon-table__name">
        <div className="mon-table__line">
          <Link to={`/monitors/${m.id}`} className="cell-name">
            <span className="mon-table__mark" aria-hidden="true">
              <StatusDot status={r.status} />
            </span>
            {monitorLabel(m)}
          </Link>
          {m.configKey && <ManagedBadge />}
        </div>
        {reason && (
          <span className="cell-reason" data-status={r.status} title={reason}>
            {reason}
          </span>
        )}
      </td>
      <td className="hide-lg muted">{typeOf(r, t)}</td>
      <td className="hide-md mono cell-target truncate">{targetOf(m)}</td>
      <td className="num hide-sm">{m.type === 'docker' || m.type === 'push' || m.type === 'domain' ? '—' : fmt.ms(m.latencyMs)}</td>
      <td className="num">{fmt.pct(m.uptime24h, 2)}</td>
      <td className="num hide-lg">{fmt.pct(m.uptime30d, 2)}</td>
      <td className="hide-sm mon-table__beats">{beats ? <HeartbeatBar beats={beats} count={BEATS} /> : <Skeleton h={16} />}</td>
      <td className="mon-table__menu">
        {isAdmin && (
          <Menu
            label={t('monitor.menu', { name: m.name })}
            trigger={<MoreHorizontal />}
            items={[
              // A push monitor waits for its client; the hub refuses to check it.
              ...(m.type === 'push' ? [] : [{ label: t('monitor.checkNow'), icon: <RefreshCw />, onSelect: actions.check }]),
              {
                label: m.configKey ? t('monitor.viewSettings') : t('action.edit'),
                icon: m.configKey ? <Eye /> : <Pencil />,
                href: `#/monitors/${m.id}/edit`,
              },
              ...(m.configKey
                ? []
                : [
                    {
                      label: m.paused ? t('monitor.resume') : t('monitor.pause'),
                      icon: m.paused ? <Play /> : <Pause />,
                      onSelect: actions.pause,
                    },
                  ]),
              ...(can('destructive') && !m.configKey
                ? [
                    { separator: true, label: '' },
                    {
                      label: t('monitor.delete'),
                      icon: <Trash2 />,
                      onSelect: actions.remove,
                      danger: true,
                    },
                  ]
                : []),
            ]}
          />
        )}
      </td>
    </tr>
  )
}

function ArchivedRow({ m }: { m: Monitor }) {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const actions = useMonitorActions(m)
  return (
    <tr>
      <td className="mon-table__state faint" title={m.archivedAt ? fmt.dateTime(m.archivedAt) : undefined}>
        <span className="state-cell">
          <Archive size={14} aria-hidden="true" />
          <span className="state-cell__word">{m.archivedAt ? t('archive.since', { when: fmt.rel(m.archivedAt) }) : ''}</span>
        </span>
      </td>
      <td>
        <Link to={`/monitors/${m.id}`} className="cell-name">
          {monitorLabel(m)}
        </Link>
      </td>
      <td className="hide-lg muted">{t(`monitors.type.${m.type}` as Key)}</td>
      <td className="hide-md mono cell-target truncate">{targetOf(m)}</td>
      <td className="hide-sm" />
      <td />
      <td className="hide-lg" />
      <td className="hide-sm" />
      <td className="mon-table__menu">
        {isAdmin && (
          <button className="btn btn--sm" onClick={actions.unarchive}>
            <ArchiveRestore /> {t('archive.unarchive')}
          </button>
        )}
      </td>
    </tr>
  )
}
