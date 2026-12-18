import {
  Activity,
  Archive,
  ArchiveRestore,
  ArrowLeft,
  Bot,
  ChevronRight,
  CalendarClock,
  Copy,
  History as HistoryIcon,
  Info,
  MoreHorizontal,
  Pause,
  Pencil,
  Play,
  Plus,
  RefreshCw,
  Search,
  Trash2,
} from 'lucide-react'
import { Fragment, useMemo, useState } from 'react'
import { ApiError, api } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { Heartbeat, History, Incident, IncidentDiagnosis, Machine, Monitor, Range, Status } from '../api/types'
import { HeartbeatBar, LatencyChart, Sparkline } from '../components/charts'
import { useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, LiveDot, Menu, PageHeader, Segmented, Skeleton, SkeletonRows, StatusBadge, StatusDot } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { Link, navigate } from '../lib/router'
import { useSession } from '../session'

type Filter = 'all' | 'problems' | 'up' | 'maintenance' | 'paused' | 'archived'
type GroupBy = 'app' | 'machine' | 'none'

const rank: Record<Status, number> = { down: 0, degraded: 1, unknown: 2, pending: 2, maintenance: 3, up: 4, paused: 5, off: 5, retired: 6 }
const problem = (m: Monitor) => m.status === 'down' || m.status === 'degraded'
const groupByKey = 'farranest.uptime.group'

/** Container monitors are named «<container> (contenedor)»; the container name alone says it, the type goes in the meta line. */
export function monitorLabel(m: Monitor) {
  return m.type === 'docker' && / \((contenedor|container)\)$/.test(m.name) ? m.target : m.name
}

// Status first, then the service's own check before its containers, then name.
const byStatus = (a: Monitor, b: Monitor) =>
  rank[a.status] - rank[b.status] || Number(a.type === 'docker') - Number(b.type === 'docker') || monitorLabel(a).localeCompare(monitorLabel(b))

interface Group {
  key: string
  label: string
  /** All the group's monitors, for the header; `shown` are the ones the filter and search let through. */
  all: Monitor[]
  shown: Monitor[]
}
interface Section {
  key: string
  machine?: Machine
  machineId: number
  groups: Group[]
}

export function UptimeList({ query }: { query: URLSearchParams }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const [filter, setFilter] = useState<Filter>((query.get('f') as Filter) || 'all')
  const [groupBy, setGroupByState] = useState<GroupBy>(() => (localStorage.getItem(groupByKey) as GroupBy) || 'app')
  const setGroupBy = (g: GroupBy) => {
    localStorage.setItem(groupByKey, g)
    setGroupByState(g)
  }
  const [opened, setOpened] = useState<Record<string, boolean>>({})
  const { data: active, error, loading, reload } = useQuery<Monitor[]>('/monitors')
  // Archived monitors only come with ?archived=1 (mixed with the rest).
  const withArchived = useQuery<Monitor[]>('/monitors?archived=1')
  const machines = useQuery<Machine[]>('/machines')
  const archived = useMemo(() => (withArchived.data ?? []).filter((m) => m.archivedAt), [withArchived.data])
  const data = filter === 'archived' ? (withArchived.data ? archived : undefined) : active
  const [q, setQ] = useState('')
  const machineOf = (id?: number) => (id ? machines.data?.find((x) => x.id === id) : undefined)
  // The machine only says something when there is more than one.
  const manyMachines = new Set((active ?? []).map((m) => m.place?.machineId).filter(Boolean)).size > 1

  const counts = useMemo(() => {
    const c = { all: 0, problems: 0, up: 0, maintenance: 0, paused: 0, archived: archived.length }
    for (const m of active ?? []) {
      c.all++
      if (problem(m)) c.problems++
      else if (m.status === 'up') c.up++
      else if (m.status === 'maintenance') c.maintenance++
      else if (m.status === 'paused') c.paused++
    }
    return c
  }, [active, archived])

  const nq = q.trim().toLowerCase()
  const matches = (m: Monitor) => {
    if (filter === 'problems' && !problem(m)) return false
    if (filter !== 'all' && filter !== 'problems' && filter !== 'archived' && m.status !== filter) return false
    if (!nq) return true
    const machine = machineOf(m.place?.machineId)?.name ?? ''
    return [m.name, m.target, m.place?.app ?? '', machine].some((s) => s.toLowerCase().includes(nq))
  }

  const shown = useMemo(() => (data ?? []).filter(matches).sort(byStatus), [data, filter, nq, machines.data]) // eslint-disable-line react-hooks/exhaustive-deps

  const sections = useMemo(() => {
    const out = new Map<string, Section>()
    for (const m of [...(data ?? [])].sort(byStatus)) {
      const machineId = groupBy === 'machine' ? (m.place?.machineId ?? 0) : 0
      const app = groupBy !== 'none' && m.place?.app ? m.place.app : `#${m.id}`
      let s = out.get(String(machineId))
      if (!s) out.set(String(machineId), (s = { key: String(machineId), machineId, machine: machineOf(machineId), groups: [] }))
      const key = `${machineId}/${app}`
      let g = s.groups.find((x) => x.key === key)
      if (!g) s.groups.push((g = { key, label: app.startsWith('#') ? monitorLabel(m) : app, all: [], shown: [] }))
      g.all.push(m)
      if (matches(m)) g.shown.push(m)
    }
    const worst = (g: Group) => Math.min(...g.shown.map((m) => rank[m.status]))
    return [...out.values()]
      .map((s) => ({ ...s, groups: s.groups.filter((g) => g.shown.length > 0).sort((a, b) => worst(a) - worst(b) || a.label.localeCompare(b.label)) }))
      .filter((s) => s.groups.length > 0)
      .sort((a, b) => Number(a.machineId === 0) - Number(b.machineId === 0) || (a.machine?.name ?? '').localeCompare(b.machine?.name ?? ''))
  }, [data, filter, nq, groupBy, machines.data]) // eslint-disable-line react-hooks/exhaustive-deps

  const tabs: [Filter, Key][] = [
    ['all', 'uptime.f.all'],
    ['problems', 'uptime.f.problems'],
    ['up', 'uptime.f.up'],
    ['maintenance', 'uptime.f.maintenance'],
    ['paused', 'uptime.f.paused'],
    ['archived', 'uptime.f.archived'],
  ]

  return (
    <div className="page">
      <PageHeader
        title={t('nav.monitors')}
        sub={t('uptime.sub')}
        actions={
          <>
            <Link to="/uptime/incidents" className="btn">
              <HistoryIcon /> {t('uptime.incidents')}
            </Link>
            <Link to="/uptime/maintenance" className="btn">
              <CalendarClock /> {t('uptime.maintenance')}
            </Link>
            {isAdmin && (
              <Link to="/uptime/new" className="btn btn--primary">
                <Plus /> {t('uptime.new')}
              </Link>
            )}
          </>
        }
      />
      <div className="toolbar">
        <div className="filter-tabs" role="group" aria-label={t('uptime.filter')}>
          {tabs.map(([f, key]) =>
            f !== 'all' && f !== 'problems' && f !== filter && counts[f] === 0 ? null : (
              <button key={f} aria-pressed={filter === f} onClick={() => setFilter(f)}>
                {f === 'problems' && counts.problems > 0 && <StatusDot status="down" />}
                {f === 'archived' && <Archive size={13} aria-hidden="true" />}
                {t(key)} <span className="count">{(f === 'archived' ? withArchived.data : active) ? counts[f] : ''}</span>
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
            <input className="input" type="search" placeholder={t('uptime.search')} value={q} onChange={(e) => setQ(e.target.value)} aria-label={t('uptime.search')} />
          </div>
        </div>
      </div>
      {(filter === 'archived' ? withArchived.loading : loading) && <SkeletonRows rows={8} />}
      {filter === 'archived' && withArchived.error && <ErrorState error={withArchived.error} onRetry={withArchived.reload} />}
      {filter !== 'archived' && error && <ErrorState error={error} onRetry={reload} />}
      {filter === 'archived' && data && data.length === 0 && (
        <div className="panel">
          <EmptyState icon={<Archive />} title={t('archive.emptyMonitors')} body={t('archive.emptyMonitorsBody')} />
        </div>
      )}
      {filter === 'archived' && shown.length > 0 && (
        <div className="list" aria-label={t('uptime.f.archived')}>
          <p className="list__note faint">{t('archive.listHint')}</p>
          {shown.map((m) => (
            <ArchivedRow key={m.id} m={m} />
          ))}
        </div>
      )}
      {filter !== 'archived' && data && data.length === 0 && (
        <div className="panel">
          <EmptyState
            icon={<Activity />}
            title={t('uptime.emptyTitle')}
            body={t('uptime.emptyBody')}
            action={
              isAdmin && (
                <Link to="/uptime/new" className="btn btn--primary">
                  <Plus /> {t('uptime.new')}
                </Link>
              )
            }
          />
        </div>
      )}
      {data && data.length > 0 && shown.length === 0 && (
        <div className="panel">
          <EmptyState
            icon={<Search />}
            title={filter === 'problems' && !q ? t('uptime.noProblemsTitle') : t('uptime.noMatchTitle')}
            body={filter === 'problems' && !q ? t('uptime.noProblemsBody') : t('uptime.noMatchBody')}
          />
        </div>
      )}
      {filter !== 'archived' && shown.length > 0 && (
        <div className="list" role="table" aria-label={t('nav.uptime')}>
          <div className="list__head mrow" role="row" style={{ minHeight: 0 }}>
            <span role="columnheader">{t('uptime.col.monitor')}</span>
            <span role="columnheader" className="mrow__bar">
              {t('uptime.col.recent')}
            </span>
            <span role="columnheader" className="mrow__latency">
              {t('uptime.col.latency')}
            </span>
            <span role="columnheader" style={{ textAlign: 'right' }}>
              24 h
            </span>
            <span />
          </div>
          {sections.map((s) => (
            <Fragment key={s.key}>
              {groupBy === 'machine' && <MachineSection s={s} />}
              {s.groups.map((g) => {
                const machine = (m: Monitor) => (groupBy !== 'machine' && manyMachines ? machineOf(m.place?.machineId)?.name : undefined)
                if (g.all.length === 1) return <MonitorRow key={g.key} m={g.shown[0]} machine={machine(g.shown[0])} />
                const open = opened[g.key] ?? (g.shown.some(problem) || nq !== '' || filter !== 'all')
                return (
                  <Fragment key={g.key}>
                    <GroupRow g={g} open={open} onToggle={() => setOpened((o) => ({ ...o, [g.key]: !open }))} />
                    {open && g.shown.map((m) => <MonitorRow key={m.id} m={m} machine={machine(m)} member />)}
                  </Fragment>
                )
              })}
            </Fragment>
          ))}
        </div>
      )}
    </div>
  )
}

function MachineSection({ s }: { s: Section }) {
  const { t } = useI18n()
  const n = s.groups.reduce((acc, g) => acc + g.all.length, 0)
  return (
    <div className="list__section" role="row">
      <span role="cell" className="list__section-name">
        {s.machine ? (
          <>
            <StatusDot status={s.machine.status} />
            <Link to={`/machines/${s.machine.id}`} title={t('uptime.openMachine', { name: s.machine.name })}>
              {s.machine.name}
            </Link>
          </>
        ) : (
          <span>{s.machineId ? `#${s.machineId}` : t('uptime.noMachine')}</span>
        )}
        <span className="faint num">{t('uptime.groupCount', { n })}</span>
      </span>
    </div>
  )
}

function GroupRow({ g, open, onToggle }: { g: Group; open: boolean; onToggle: () => void }) {
  const { t, fmt } = useI18n()
  const worst = [...g.all].sort(byStatus)[0].status
  const problems = g.all.filter(problem).length
  const pcts = g.all.map((m) => m.uptime24h).filter((v): v is number => v != null)
  const low = pcts.length ? Math.min(...pcts) : null
  return (
    <div className="mrow mrow--group" role="row" data-status={worst}>
      <div className="mrow__main" role="cell">
        <button type="button" className="mrow__toggle" aria-expanded={open} onClick={onToggle}>
          <LiveDot status={worst} />
          <span style={{ minWidth: 0 }}>
            <span className="mrow__gname truncate">{g.label}</span>
            <span className="mrow__meta truncate">
              {t('uptime.groupCount', { n: g.all.length })}
              {problems > 0 && ` · ${t('uptime.groupProblems', { n: problems })}`}
            </span>
          </span>
        </button>
      </div>
      <div role="cell" className="mrow__bar">
        <span className="gdots" aria-hidden="true">
          {g.all.map((m) => (
            <span key={m.id} className="dot" data-status={m.status} title={`${monitorLabel(m)} · ${t(`status.${m.status}`)}`} />
          ))}
        </span>
      </div>
      <div className="mrow__latency" role="cell" />
      <div className="mrow__pct" role="cell" title={t('uptime.groupWorst', { n: g.all.length })}>
        {fmt.pct(low, low === 100 ? 1 : 2)}
      </div>
      <div role="cell" className="mrow__end">
        <ChevronRight className="mrow__chev" aria-hidden="true" />
      </div>
    </div>
  )
}

function ArchivedRow({ m }: { m: Monitor }) {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const actions = useMonitorActions(m)
  return (
    <div className="mrow mrow--archived" data-status="off">
      <div className="mrow__main">
        <Archive size={16} className="faint" aria-hidden="true" />
        <div style={{ minWidth: 0 }}>
          <Link to={`/uptime/${m.id}`} className="mrow__name truncate" style={{ display: 'block' }}>
            {m.name}
          </Link>
          <div className="mrow__meta truncate">
            <span className="mono">{m.type === 'push' ? t('type.push') : m.target.replace(/^https?:\/\//, '')}</span>
          </div>
        </div>
      </div>
      <span className="faint" style={{ fontSize: 'var(--text-sm)' }} title={m.archivedAt ? fmt.dateTime(m.archivedAt) : undefined}>
        {m.archivedAt ? t('archive.since', { when: fmt.rel(m.archivedAt) }) : ''}
      </span>
      <div className="row" style={{ justifyContent: 'flex-end' }}>
        {isAdmin && (
          <button className="btn btn--sm" onClick={actions.unarchive}>
            <ArchiveRestore /> {t('archive.unarchive')}
          </button>
        )}
      </div>
    </div>
  )
}

// Prefix invalidation: the lists, ?archived=1 and the detail.
function refreshMonitors() {
  invalidate('/monitors')
  invalidate('/services')
  invalidate('/uptime')
}

function useMonitorActions(m: Monitor) {
  const { t } = useI18n()
  const { confirm, toast } = useFeedback()
  const fail = (e: unknown) => toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
  return {
    async archive() {
      const ok = await confirm({ title: t('archive.monitorTitle', { name: m.name }), body: t('archive.monitorBody'), action: t('archive.monitorAction') })
      if (!ok) return
      try {
        await api.post<Monitor>(`/monitors/${m.id}/archive`)
      } catch (e) {
        return fail(e)
      }
      refreshMonitors()
      toast({ text: t('archive.archived', { name: m.name }), undo: { action: 'monitor.archive', target: m.name } })
    },
    async unarchive() {
      try {
        await api.post<Monitor>(`/monitors/${m.id}/unarchive`)
      } catch (e) {
        return fail(e)
      }
      refreshMonitors()
      toast({ text: t('archive.unarchived', { name: m.name }), undo: { action: 'monitor.unarchive', target: m.name } })
    },
    async pause() {
      const paused = !m.paused
      if (paused) {
        const ok = await confirm({ title: t('monitor.pauseTitle', { name: m.name }), body: t('monitor.pauseBody'), action: t('monitor.pause') })
        if (!ok) return
      }
      await api.post(`/monitors/${m.id}/pause`, { paused })
      invalidate('/monitors')
      invalidate('/uptime')
      toast({ text: paused ? t('monitor.paused', { name: m.name }) : t('monitor.resumed', { name: m.name }), undo: { action: 'monitor.pause', target: m.name } })
    },
    async remove() {
      const ok = await confirm({ title: t('monitor.deleteTitle', { name: m.name }), body: t('monitor.deleteBody'), action: t('monitor.delete'), danger: true })
      if (!ok) return
      await api.del(`/monitors/${m.id}`)
      invalidate('/monitors')
      invalidate('/services')
      navigate('/uptime')
      toast({ text: t('monitor.deleted', { name: m.name }), undo: { action: 'monitor.delete', target: m.name } })
    },
    async check() {
      await api.post(`/monitors/${m.id}/check`)
      invalidate(`/monitors/${m.id}`)
      invalidate('/monitors')
      toast({ text: t('monitor.checked', { name: m.name }) })
    },
  }
}

function MonitorRow({ m, machine, member }: { m: Monitor; machine?: string; member?: boolean }) {
  const { t, fmt } = useI18n()
  const { isAdmin, can } = useSession()
  const beats = useQuery<Heartbeat[]>(`/monitors/${m.id}/heartbeats?limit=60`)
  const actions = useMonitorActions(m)
  const latencies = (beats.data ?? []).map((b) => b.latency).filter((v): v is number => v != null).slice(-30)
  // A container check has no response time: leave the cell empty instead of a column of dashes.
  const noLatency = m.type === 'docker' && m.latencyMs == null
  const where = m.type === 'push' ? t('type.push') : m.type === 'docker' ? t('type.docker') : m.target.replace(/^https?:\/\//, '')
  return (
    <div className={member ? 'mrow mrow--member' : 'mrow'} role="row" data-status={m.status}>
      <div className="mrow__main" role="cell">
        <LiveDot status={m.status} />
        <div style={{ minWidth: 0 }}>
          <Link to={`/uptime/${m.id}`} className="mrow__name truncate" style={{ display: 'block' }}>
            {monitorLabel(m)}
          </Link>
          <div className="mrow__meta truncate">
            {m.status === 'up' || m.status === 'unknown' ? (
              <span className={m.type === 'docker' || m.type === 'push' ? undefined : 'mono'}>{where}</span>
            ) : (
              <span>
                {t(`status.${m.status}`)}
                {m.statusSince && ` · ${t('monitor.for', { d: fmt.since(m.statusSince) })}`}
                {m.suppressedBy ? ` · ${t('monitor.silenced')}` : ''}
              </span>
            )}
            {machine && <span> · {machine}</span>}
          </div>
        </div>
      </div>
      <div role="cell" className="mrow__bar" style={{ minWidth: 0 }}>
        {beats.data ? <HeartbeatBar beats={beats.data} count={60} /> : <Skeleton h={24} />}
      </div>
      <div className="mrow__latency" role="cell">
        {!noLatency && (
          <>
            <Sparkline values={latencies} width={44} height={16} />
            <span className="num">{fmt.ms(m.latencyMs)}</span>
          </>
        )}
      </div>
      <div className="mrow__pct" role="cell">
        {fmt.pct(m.uptime24h, m.uptime24h === 100 ? 1 : 2)}
      </div>
      <div className="mrow__menu" role="cell">
        {isAdmin && (
          <Menu
            label={t('monitor.menu', { name: m.name })}
            trigger={<MoreHorizontal />}
            items={[
              { label: t('monitor.checkNow'), icon: <RefreshCw />, onSelect: actions.check },
              { label: t('action.edit'), icon: <Pencil />, href: `#/uptime/${m.id}/edit` },
              { label: m.paused ? t('monitor.resume') : t('monitor.pause'), icon: m.paused ? <Play /> : <Pause />, onSelect: actions.pause },
              ...(can('destructive')
                ? [
                    { separator: true, label: '' },
                    { label: t('monitor.delete'), icon: <Trash2 />, onSelect: actions.remove, danger: true },
                  ]
                : []),
            ]}
          />
        )}
      </div>
    </div>
  )
}

export function MonitorDetail({ id }: { id: number }) {
  const { t, fmt } = useI18n()
  const { isAdmin, can } = useSession()
  const { toast } = useFeedback()
  const mon = useQuery<Monitor>(`/monitors/${id}`)
  const all = useQuery<Monitor[]>('/monitors')
  const [range, setRange] = useState<Range>('24h')
  const hist = useQuery<History>(`/monitors/${id}/history?range=${range}`)
  const beats = useQuery<Heartbeat[]>(`/monitors/${id}/heartbeats?limit=90`)
  const incidents = useQuery<Incident[]>(`/incidents?monitorId=${id}`)
  const machines = useQuery<Machine[]>('/machines')
  const m = mon.data
  const machine = machines.data?.find((x) => x.id === m?.place?.machineId)
  const actions = useMonitorActions(m ?? ({ id } as Monitor))
  const nameOf = (mid: number) => all.data?.find((x) => x.id === mid)?.name ?? `#${mid}`

  const back = (
    <Link to="/uptime" className="back-link">
      <ArrowLeft /> {t('nav.uptime')}
    </Link>
  )
  if (mon.error) return <div className="page">{back}<ErrorState error={mon.error} onRetry={mon.reload} /></div>
  if (!m)
    return (
      <div className="page" aria-busy="true">
        {back}
        <Skeleton w={240} h={28} />
        <div style={{ height: 24 }} />
        <div className="kpis">
          {[0, 1, 2, 3].map((i) => (
            <Skeleton key={i} h={64} r={10} />
          ))}
        </div>
        <Skeleton h={260} r={14} />
      </div>
    )

  const explain = (() => {
    const since = fmt.since(m.statusSince)
    switch (m.status) {
      case 'up':
        return t('explain.up', { d: since })
      case 'degraded':
        return t('explain.degraded', { d: since, msg: m.lastMessage })
      case 'down':
        return t('explain.down', { d: since, msg: m.lastMessage })
      case 'maintenance':
        return t('explain.maintenance')
      case 'paused':
        return t('explain.paused')
      case 'retired':
        return t('explain.retired', { d: since })
      case 'off':
        return t('explain.off', { d: since })
      default:
        return t('explain.unknown')
    }
  })()

  const typeLabel = t(`type.${m.type}` as Key)
  const copy = async (text: string) => {
    await navigator.clipboard?.writeText(text)
    toast({ text: t('action.copied') })
  }

  return (
    <div className="page">
      <PageHeader
        back={back}
        title={m.name}
        sub={
          <span className="row" style={{ flexWrap: 'wrap' }}>
            <StatusBadge status={m.status} />
            <span className="mono faint truncate">{m.type === 'push' ? typeLabel : m.target}</span>
            {(machine || m.place?.app) && (
              <span className="faint">
                {machine && <Link to={`/machines/${machine.id}`}>{machine.name}</Link>}
                {machine && m.place?.app && ' · '}
                {m.place?.app}
              </span>
            )}
          </span>
        }
        actions={
          isAdmin &&
          (m.archivedAt ? (
            <button className="btn btn--primary" onClick={actions.unarchive}>
              <ArchiveRestore /> {t('archive.unarchive')}
            </button>
          ) : (
            <>
              <button className="btn" onClick={actions.check}>
                <RefreshCw /> {t('monitor.checkNow')}
              </button>
              <button className="btn" onClick={actions.pause}>
                {m.paused ? <Play /> : <Pause />} {m.paused ? t('monitor.resume') : t('monitor.pause')}
              </button>
              <Link to={`/uptime/${m.id}/edit`} className="btn">
                <Pencil /> {t('action.edit')}
              </Link>
              <Menu
                label={t('monitor.menu', { name: m.name })}
                trigger={<MoreHorizontal />}
                items={[
                  { label: t('maint.new'), icon: <CalendarClock />, href: `#/uptime/maintenance?new=1&monitor=${m.id}` },
                  { label: t('archive.action'), icon: <Archive />, onSelect: actions.archive },
                  ...(can('destructive')
                    ? [
                        { separator: true, label: '' },
                        { label: t('monitor.delete'), icon: <Trash2 />, onSelect: actions.remove, danger: true },
                      ]
                    : []),
                ]}
              />
            </>
          ))
        }
      />

      {m.archivedAt && (
        <div className="explain archived-banner" role="status">
          <Archive />
          <div style={{ flex: 1, minWidth: 0 }}>
            <div>{t('archive.banner', { when: fmt.day(m.archivedAt) })}</div>
            <div className="muted" style={{ fontSize: 'var(--text-sm)' }}>
              {t('archive.bannerBody')}
            </div>
          </div>
        </div>
      )}

      {!m.archivedAt && (
      <div className="explain" data-status={m.status}>
        <Info />
        <div>
          <div>{explain}</div>
          {m.suppressedBy && <div className="muted">{t('explain.suppressed', { parent: nameOf(m.suppressedBy) })}</div>}
          {m.flapping && <div className="muted">{t('explain.flapping')}</div>}
          {m.lastCheck && (
            <div className="faint" style={{ fontSize: 'var(--text-sm)', marginTop: 2 }}>
              {t('monitor.lastCheck', { when: fmt.rel(m.lastCheck) })}
            </div>
          )}
        </div>
      </div>
      )}

      <div className="kpis">
        <div className="kpi">
          <div className="kpi__label">{t('monitor.kpi.current')}</div>
          <div className="kpi__value">{m.latencyMs == null ? '—' : <>{m.latencyMs}<small>ms</small></>}</div>
        </div>
        <div className="kpi">
          <div className="kpi__label">{t('monitor.kpi.uptime24')}</div>
          <div className="kpi__value">{fmt.pct(m.uptime24h)}</div>
        </div>
        <div className="kpi">
          <div className="kpi__label">{t('monitor.kpi.uptime30')}</div>
          <div className="kpi__value">{fmt.pct(m.uptime30d)}</div>
        </div>
        <div className="kpi">
          {m.certExpiresAt && (m.type === 'http' || m.type === 'tls') ? (
            <>
              <div className="kpi__label">{t('monitor.kpi.cert')}</div>
              <div className="kpi__value">
                {Math.max(0, Math.round((new Date(m.certExpiresAt).getTime() - Date.now()) / 86400000))}
                <small>{t('unit.days')}</small>
              </div>
            </>
          ) : (
            <>
              <div className="kpi__label">{t('monitor.kpi.interval')}</div>
              <div className="kpi__value">{fmt.dur(m.interval * 1000)}</div>
            </>
          )}
        </div>
      </div>

      <div className="detail-grid">
        <div className="stack" style={{ minWidth: 0 }}>
          <section className="panel" aria-labelledby="lat-title">
            <div className="panel__header" style={{ flexWrap: 'wrap' }}>
              <h2 className="panel__title" id="lat-title">
                {t('monitor.latency')}
              </h2>
              <span className="spacer" />
              <Segmented
                label={t('monitor.range')}
                value={range}
                onChange={setRange}
                options={[
                  { value: '24h', label: '24 h' },
                  { value: '7d', label: t('range.7d') },
                  { value: '30d', label: t('range.30d') },
                  { value: '1y', label: t('range.1y') },
                ]}
              />
            </div>
            <div className="panel__body">
              {hist.error ? (
                <ErrorState error={hist.error} onRetry={hist.reload} />
              ) : !hist.data ? (
                <Skeleton h={220} r={8} />
              ) : hist.data.points.every((p) => p.latency == null) ? (
                <EmptyState icon={<Activity />} title={t('monitor.noLatencyTitle')} body={m.type === 'push' ? t('monitor.noLatencyPush') : t('monitor.noLatencyBody')} />
              ) : (
                <LatencyChart points={hist.data.points} range={range} />
              )}
              {hist.data && (
                <p className="faint" style={{ fontSize: 'var(--text-xs)', marginTop: 8 }}>
                  {t('monitor.resolution', { r: t(`res.${hist.data.resolution}`) })}
                </p>
              )}
            </div>
          </section>
          <section className="panel" aria-labelledby="beats-title">
            <div className="panel__header">
              <h2 className="panel__title" id="beats-title">
                {t('monitor.recentChecks')}
              </h2>
              <span className="spacer" />
              <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
                {t('monitor.lastN', { n: beats.data?.length ?? 0 })}
              </span>
            </div>
            <div className="panel__body">{beats.data ? <HeartbeatBar beats={beats.data} large /> : <Skeleton h={36} />}</div>
          </section>
          <section className="panel" aria-labelledby="inc-title">
            <div className="panel__header">
              <h2 className="panel__title" id="inc-title">
                {t('uptime.incidents')}
              </h2>
            </div>
            {incidents.data?.length === 0 ? (
              <div className="panel__body muted">{t('incidents.noneForMonitor')}</div>
            ) : (
              <IncidentList items={incidents.data} />
            )}
          </section>
        </div>
        <aside className="stack">
          <section className="panel" aria-labelledby="cfg-title">
            <div className="panel__header">
              <h2 className="panel__title" id="cfg-title">
                {t('monitor.config')}
              </h2>
            </div>
            <div className="panel__body">
              <dl className="kv">
                <dt>{t('monitor.f.type')}</dt>
                <dd>{typeLabel}</dd>
                <dt>{t('monitor.f.interval')}</dt>
                <dd>{fmt.dur(m.interval * 1000)}</dd>
                {m.type === 'push' && (
                  <>
                    <dt>{t('monitor.f.grace')}</dt>
                    <dd>{fmt.dur((m.grace ?? 300) * 1000)}</dd>
                  </>
                )}
                <dt>{t('monitor.f.confirm')}</dt>
                <dd>{t('monitor.confirmRule', { n: m.retries, s: m.retryInterval })}</dd>
                {m.type === 'http' && (
                  <>
                    <dt>{t('monitor.f.expected')}</dt>
                    <dd className="num">{m.expectedStatus}</dd>
                    {m.degradedCodes.length > 0 && (
                      <>
                        <dt>{t('monitor.f.degraded')}</dt>
                        <dd className="num">{m.degradedCodes.join(', ')}</dd>
                      </>
                    )}
                    {m.keyword && (
                      <>
                        <dt>{m.keywordMode === 'absent' ? t('monitor.f.keywordAbsent') : t('monitor.f.keyword')}</dt>
                        <dd className="mono">{m.keyword}</dd>
                      </>
                    )}
                    {m.jsonPath && (
                      <>
                        <dt>JSON</dt>
                        <dd className="mono">
                          {m.jsonPath} = {m.jsonExpected}
                        </dd>
                      </>
                    )}
                  </>
                )}
                <dt>{t('monitor.f.dependsOn')}</dt>
                <dd>{m.parentIds.length ? m.parentIds.map(nameOf).join(', ') : t('common.none')}</dd>
                <dt>{t('monitor.f.notify')}</dt>
                <dd>{m.notify ? 'ntfy' : t('common.off')}</dd>
              </dl>
            </div>
          </section>
          {m.type === 'push' && m.pushUrl && (
            <section className="panel" aria-labelledby="push-title">
              <div className="panel__header">
                <h2 className="panel__title" id="push-title">
                  {t('monitor.pushTitle')}
                </h2>
              </div>
              <div className="panel__body stack" style={{ gap: 8 }}>
                <p className="muted" style={{ fontSize: 'var(--text-sm)' }}>
                  {t('monitor.pushBody')}
                </p>
                <div className="code-block">curl -fsS {m.pushUrl}</div>
                <button className="btn btn--sm" style={{ alignSelf: 'flex-start' }} onClick={() => copy(`curl -fsS ${m.pushUrl}`)}>
                  <Copy /> {t('action.copy')}
                </button>
              </div>
            </section>
          )}
        </aside>
      </div>
    </div>
  )
}

/** The vigilante's diagnosis of an incident: one line, opening to its cause, evidence and action. */
function Diagnosis({ d }: { d: IncidentDiagnosis }) {
  const { t, fmt } = useI18n()
  const who = t(d.kind === 'seguimiento' ? 'incidents.followUp' : 'incidents.diag')
  if (d.state !== 'done')
    return (
      <div className="diag faint">
        <Bot size={14} aria-hidden="true" /> {who}: {d.state === 'pending' ? t('incidents.diagPending') : t('incidents.diagFailed', { error: d.error })}
      </div>
    )
  return (
    <details className="diag">
      <summary>
        <Bot size={14} aria-hidden="true" /> <span className="muted">{who}:</span> {d.summary}
      </summary>
      <dl className="kv kv--text">
        {d.cause && (
          <>
            <dt>{t('incidents.diagCause')}</dt>
            <dd>{d.cause}</dd>
          </>
        )}
        {d.confidence && (
          <>
            <dt>{t('incidents.diagConfidence')}</dt>
            <dd>{d.confidence}</dd>
          </>
        )}
        {d.evidence.length > 0 && (
          <>
            <dt>{t('incidents.diagEvidence')}</dt>
            <dd>
              <ul>
                {d.evidence.map((x, k) => (
                  <li key={k}>{x}</li>
                ))}
              </ul>
            </dd>
          </>
        )}
        {d.recommendation && (
          <>
            <dt>{t('incidents.diagRecommendation')}</dt>
            <dd>{d.recommendation}</dd>
          </>
        )}
        {d.action && (
          <>
            <dt>{t('incidents.diagAction')}</dt>
            <dd>{d.actionId != null ? <Link to="/agents">{d.action}</Link> : d.action}</dd>
          </>
        )}
      </dl>
      <div className="faint">
        {d.model} · {fmt.rel(d.at)}
      </div>
    </details>
  )
}

export function IncidentList({ items, showMonitor }: { items?: Incident[]; showMonitor?: boolean }) {
  const { t, fmt } = useI18n()
  if (!items)
    return (
      <div className="panel__body stack" style={{ gap: 10 }}>
        <Skeleton />
        <Skeleton />
      </div>
    )
  return (
    <ul className="events">
      {items.map((i) => (
        <li key={i.id}>
          <StatusDot status={i.endedAt ? 'up' : i.status} />
          <div style={{ minWidth: 0 }}>
            <div>
              {showMonitor && (
                <Link to={`/uptime/${i.monitorId}`} style={{ color: 'var(--text)', fontWeight: 500, marginRight: 6 }}>
                  {i.monitorName}
                </Link>
              )}
              {i.endedAt
                ? t('incidents.resolved', { s: t(`status.${i.status}`), d: fmt.dur(new Date(i.endedAt).getTime() - new Date(i.startedAt).getTime()) })
                : t('incidents.ongoing', { s: t(`status.${i.status}`), d: fmt.since(i.startedAt) })}
            </div>
            <div className="muted">{i.message}</div>
            <div className="faint">
              {i.kind && i.kind !== 'down' && i.kind !== 'degraded' ? `${t(`kind.${i.kind}`)} · ` : ''}
              {t(`cause.${i.cause}`)} · {i.notified ? t('incidents.notified') : t('incidents.notNotified')}
              {i.escalated && (
                <>
                  {' '}
                  <span className="badge" data-status="down">
                    {t('incidents.escalated')}
                  </span>
                </>
              )}
            </div>
            {i.diagnoses?.map((d) => <Diagnosis key={d.kind} d={d} />)}
            {i.remediations && i.remediations.length > 0 && (
              <ul className="remediations">
                {i.remediations.map((r, k) => (
                  <li key={k}>
                    <StatusDot status={r.outcome === 'resolved' ? 'up' : r.outcome === 'unresolved' ? 'down' : 'pending'} />
                    <span>
                      {t('remediation.line', { who: r.actor.replace(/^key:/, ''), what: r.action })}
                      {r.runId != null && (
                        <>
                          {' · '}
                          <Link to={`/runbooks/runs/${r.runId}`}>{t('remediation.run')}</Link>
                        </>
                      )}
                      <span className="faint">
                        {' '}
                        · {t(`remediation.${r.outcome}`)} · {fmt.rel(r.at)}
                      </span>
                    </span>
                  </li>
                ))}
              </ul>
            )}
          </div>
          <span className="faint num">{fmt.dateTime(i.startedAt)}</span>
        </li>
      ))}
    </ul>
  )
}

export function Incidents() {
  const { t } = useI18n()
  const { data, error, reload } = useQuery<Incident[]>('/incidents')
  return (
    <div className="page">
      <PageHeader
        back={
          <Link to="/uptime" className="back-link">
            <ArrowLeft /> {t('nav.uptime')}
          </Link>
        }
        title={t('uptime.incidents')}
        sub={t('incidents.sub')}
      />
      <section className="panel">
        {error ? (
          <ErrorState error={error} onRetry={reload} />
        ) : data?.length === 0 ? (
          <EmptyState icon={<HistoryIcon />} title={t('incidents.emptyTitle')} body={t('incidents.emptyBody')} />
        ) : (
          <IncidentList items={data} showMonitor />
        )}
      </section>
    </div>
  )
}
