import {
  Bot,
  AlertTriangle,
  ArrowLeft,
  ArrowDown,
  ArrowRight,
  ArrowUp,
  ArrowUpCircle,
  Boxes,
  ExternalLink,
  GitCommitHorizontal,
  GitPullRequest,
  Lock,
  RefreshCw,
  RotateCcw,
  Search,
  SkipForward,
  MessageSquare,
  Trash2,
  Wrench,
} from 'lucide-react'
import { Fragment, useEffect, useMemo, useState, type FormEvent, type ReactNode } from 'react'
import { act, api, ApiError } from '../api/client'
import { invalidate, onLiveEvent, setQueryData, useQuery } from '../api/store'
import type {
  Assessment,
  Container,
  Machine,
  Settings as SettingsT,
  Status,
  UpdateChange,
  UpdateDetail,
  UpdateFix,
  UpdateDatabase,
  UpdateItem,
  UpdateRun,
  UpdateRunState,
  UpdateSettings,
  UpdateState,
  UpdateStrategy,
} from '../api/types'
import { useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, Field, PageHeader, Skeleton, StatusDot } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { actorName } from '../lib/actor'
import { nextSort, sortGroups, sortRows, type Sort, type SortKey } from '../lib/containerSort'
import { Link, navigate } from '../lib/router'
import { useReadOnly, useSession } from '../session'
import { ChatText, useChatStatus } from '../components/Chat'
import { openChat } from '../lib/chat'
import { SystemFigures, SystemUpdates } from './SystemUpdates'

// ---------- shared helpers ----------

/** Dot colour per state: only failures are red; rate limits and waits stay neutral. */
const STATE_DOT: Record<UpdateState, Status> = {
  up_to_date: 'up',
  available: 'unknown',
  waiting_age: 'paused',
  skipped: 'paused',
  awaiting_approval: 'pending',
  scheduled: 'paused',
  in_progress: 'pending',
  failed: 'down',
  pinned: 'paused',
  rate_limited: 'paused',
  error: 'degraded',
  disabled: 'off',
}

const RUN_DOT: Record<UpdateRunState, Status> = {
  planned: 'unknown',
  awaiting_approval: 'pending',
  hook: 'pending',
  applying: 'pending',
  pr_open: 'pending',
  deploying: 'pending',
  verifying: 'pending',
  succeeded: 'up',
  failed: 'down',
  reverted: 'degraded',
  revert_failed: 'down',
}

const FINAL_RUN: UpdateRunState[] = ['succeeded', 'failed', 'reverted', 'revert_failed']
const STEP_DOT = { pending: 'unknown', running: 'pending', ok: 'up', failed: 'down', skipped: 'paused' } as const
const KNOWN_STEPS = ['review', 'hook', 'maintenance', 'backup', 'pull', 'compose', 'commit', 'pr', 'merge', 'deploy', 'recreate', 'verify', 'review_after', 'revert', 'notify', 'review_day']

const imageBase = (image: string) => image.replace(/@sha256:[0-9a-f]+$/, '').replace(/:[^/:]+$/, '')
export const shortDigest = (d: string) => (d ? d.replace(/^sha256:/, '').slice(0, 12) : '')
const registryOf = (image: string) => {
  const first = image.split('/')[0]
  return image.includes('/') && /[.:]/.test(first) ? first : 'Docker Hub'
}

/** The verification window: 0 on an item means «the default in Settings → Updates». */
function useVerifyDefault() {
  return useQuery<UpdateSettings>('/settings/updates').data?.verifySeconds || 600
}

/** «Home Assistant» and «homeassistant» name the same thing; the app beside its container would repeat it. */
const sameName = (a: string, b: string) => a.toLowerCase().replace(/[^\p{L}\p{N}]/gu, '') === b.toLowerCase().replace(/[^\p{L}\p{N}]/gu, '')

export function ChangeBadge({ change }: { change: UpdateChange }) {
  const { t } = useI18n()
  return <span className="badge">{t(`upd.change.${change}` as Key)}</span>
}

export function RiskBadge({ a }: { a: Assessment }) {
  const { t } = useI18n()
  const status = a.risk === 'high' ? 'down' : a.risk === 'medium' ? 'degraded' : undefined
  return (
    <span className="badge" data-status={status} title={a.by === 'ai' ? t('upd.byAi') : t('upd.byHeuristic')}>
      {t(`upd.risk.${a.risk}` as Key)}
    </span>
  )
}

function SourceBadge({ item }: { item: UpdateItem }) {
  const { t } = useI18n()
  if (item.source === 'inplace') return <span className="badge">{t('upd.source.inplace')}</span>
  if (item.source === 'compose') return <span className="badge" title={item.compose?.path}>{t('upd.mode.compose')}</span>
  const mode = item.repo?.mode ?? 'commit'
  return (
    <span className="badge" title={item.repo ? `${item.repo.repo} · ${item.repo.path}` : undefined}>
      {mode === 'commit' ? <GitCommitHorizontal size={12} /> : <GitPullRequest size={12} />}
      {t(`upd.mode.${mode}` as Key)}
    </span>
  )
}

export function StateBadge({ state }: { state: UpdateState }) {
  const { t } = useI18n()
  return (
    <span className="badge">
      <StatusDot status={STATE_DOT[state]} />
      {t(`upd.state.${state}` as Key)}
    </span>
  )
}

export function RunStateBadge({ state, superseded }: { state: UpdateRunState; superseded?: boolean }) {
  const { t } = useI18n()
  if (superseded)
    return (
      <span className="badge">
        <StatusDot status="pending" />
        {t('upd.run.superseded')}
      </span>
    )
  return (
    <span className="badge" data-status={RUN_DOT[state] === 'pending' ? undefined : RUN_DOT[state]}>
      <StatusDot status={RUN_DOT[state]} />
      {t(`upd.run.${state}` as Key)}
    </span>
  )
}

/** One plain sentence for the state, e.g. «Waiting 1 more day: released 2 days ago». */
export function useStateLine() {
  const { t } = useI18n()
  const base = useBaseStateLine()
  return (it: UpdateItem): string => (it.beyond ? `${base(it)} · ${t(it.beyond.held ? 'upd.line.held' : 'upd.line.beyond', { tag: it.beyond.tag })}` : base(it))
}

function useBaseStateLine() {
  const { t, fmt } = useI18n()
  return (it: UpdateItem): string => {
    const a = it.available
    switch (it.state) {
      case 'up_to_date':
        return it.lastCheck ? t('upd.line.upToDate', { when: fmt.rel(it.lastCheck) }) : t('upd.state.up_to_date')
      case 'available':
        return t('upd.line.available', { tag: a?.tag ?? '' })
      case 'waiting_age': {
        const left = it.eligibleAt ? Math.max(1, Math.ceil((new Date(it.eligibleAt).getTime() - Date.now()) / 86400000)) : 1
        return t(left === 1 ? 'upd.line.waitingAge1' : 'upd.line.waitingAge', { n: left, age: a ? fmt.dur(a.ageDays * 86400000) : '—' })
      }
      case 'skipped':
        return t('upd.line.skipped', { tag: a?.tag ?? '' })
      case 'awaiting_approval':
        return a?.change === 'major' || it.assessment?.risk === 'high' ? t('upd.line.awaitingRisk') : t('upd.line.awaiting')
      case 'scheduled':
        return t('upd.line.scheduled')
      case 'in_progress':
        return t('upd.line.inProgress')
      case 'failed':
        return it.error ?? t('upd.line.failed')
      case 'pinned':
        return t('upd.line.pinned')
      case 'rate_limited':
        return t('upd.line.rateLimited', { registry: registryOf(it.image), time: it.retryAt ? fmt.time(it.retryAt) : '—' })
      case 'error':
        return it.error ?? t('upd.line.error')
      case 'disabled':
        return t('upd.line.disabled')
    }
  }
}

/** Apply an update: confirm with what will happen, then follow the run (or say it awaits approval). */
function OfficialDocs({ href }: { href: string }) {
  const { t } = useI18n()
  return (
    <a href={href} target="_blank" rel="noopener noreferrer">
      {t('upd.officialDocs')}
    </a>
  )
}

function DatabaseNotice({ db }: { db: UpdateDatabase }) {
  const { t } = useI18n()
  return (
    <div className="callout" data-tone="warn">
      <AlertTriangle />
      <div className="stack" style={{ gap: 8 }}>
        <strong>{db.why}</strong>
        <span>{db.text}</span>
        {db.noCopy && <span>{t('upd.dbNoCopy')}</span>}
        <OfficialDocs href={db.doc} />
      </div>
    </div>
  )
}

function useApply() {
  const { t, fmt } = useI18n()
  const { confirm, toast } = useFeedback()
  const verifyDefault = useVerifyDefault()
  return async (it: UpdateItem, tag?: string) => {
    const to = tag ?? it.available?.tag ?? it.currentTag
    const verify = fmt.dur((it.verifySeconds || verifyDefault) * 1000)
    const db = it.available?.tag === to ? it.available.database : it.beyond?.tag === to ? it.beyond.database : undefined
    const body: ReactNode = (
      <div className="stack" style={{ gap: 8 }}>
        {db && <DatabaseNotice db={db} />}
        <span>
          {it.source === 'inplace'
            ? t('upd.confirm.inplace', { name: it.name, tag: to })
            : it.source === 'compose'
              ? t('upd.confirm.compose', { name: it.name, tag: to, path: it.compose?.path ?? '' })
              : t(`upd.confirm.${it.repo?.mode ?? 'commit'}` as Key, { name: it.name, tag: to, repo: it.repo?.repo ?? '', path: it.repo?.path ?? '' })}
        </span>
        <span>{t(it.source === 'inplace' ? 'upd.confirm.verifyInplace' : it.source === 'compose' ? 'upd.confirm.verifyCompose' : 'upd.confirm.verifyGit', { d: verify })}</span>
        {it.assessment && it.assessment.risk !== 'low' && (
          <span style={{ color: it.assessment.risk === 'high' ? 'var(--down)' : 'var(--warn)' }}>
            {t('upd.confirm.risk', { risk: t(`upd.risk.${it.assessment.risk}` as Key) })}
          </span>
        )}
      </div>
    )
    const ok = await confirm({ title: t('upd.confirm.title', { name: it.name, tag: to }), body, action: t('upd.apply') })
    if (!ok) return
    try {
      const res = await act<UpdateRun | { approval: { id: number } }>(`/updates/${encodeURIComponent(it.containerId)}/apply`, tag ? { tag } : {})
      invalidate('/updates')
      invalidate('/widgets/updates')
      if ('approval' in res) {
        toast({ text: t('upd.awaitsApproval') })
        return
      }
      navigate(`/containers/runs/${res.id}`)
    } catch (e) {
      toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
    }
  }
}

function useRevert() {
  const { t } = useI18n()
  const { confirm, toast } = useFeedback()
  return async (run: UpdateRun) => {
    const ok = await confirm({
      title: t('upd.revertTitle', { name: run.name, tag: run.from.tag }),
      body: run.mode === 'inplace' ? t('upd.revertBodyInplace', { tag: run.from.tag }) : t('upd.revertBodyGit', { tag: run.from.tag }),
      action: t('upd.revert'),
    })
    if (!ok) return
    try {
      const res = await act<UpdateRun | { approval: { id: number } }>(`/updates/runs/${run.id}/revert`)
      invalidate('/updates')
      if ('approval' in res) return toast({ text: t('upd.awaitsApproval') })
      navigate(`/containers/runs/${res.id}`)
    } catch (e) {
      toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
    }
  }
}

function DisabledBanner({ airgap }: { airgap: boolean }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { toast } = useFeedback()
  const [busy, setBusy] = useState(false)
  const enable = async () => {
    setBusy(true)
    try {
      const cur = await api.get<UpdateSettings>('/settings/updates')
      const next = await api.put<UpdateSettings>('/settings/updates', { ...cur, enabled: true })
      setQueryData('/settings/updates', next)
      invalidate('/updates')
      invalidate('/widgets/updates')
      toast({ text: t('upd.enabled'), undo: { action: 'settings.updates', target: 'updates' } })
    } catch (e) {
      toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="callout" style={{ marginBottom: 'var(--s-4)', alignItems: 'center' }}>
      <ArrowUpCircle />
      <span style={{ flex: 1 }}>{airgap ? t('upd.airgapBanner') : t('upd.disabledBanner')}</span>
      {isAdmin && !airgap && (
        <button className="btn btn--sm btn--primary" onClick={enable} disabled={busy} aria-busy={busy}>
          {t('upd.enable')}
        </button>
      )}
      {airgap && (
        <Link to="/settings/outbound" className="btn btn--sm">
          {t('settings.outbound')}
        </Link>
      )}
    </div>
  )
}

// ---------- list: every container with its update ----------

type Filter = 'updates' | 'awaiting_approval' | 'in_progress' | 'failed' | 'stopped' | 'pinned'
const FILTERS: Filter[] = ['updates', 'awaiting_approval', 'in_progress', 'failed', 'stopped', 'pinned']
/** Filters from older links (?f=available, ?f=waiting_age…) land on the closest current one. */
const OLD_FILTER: Record<string, Filter> = { available: 'updates', waiting_age: 'updates', scheduled: 'updates' }

interface Row {
  id: string
  name: string
  machineId: number
  project: string | null
  c?: Container
  u?: UpdateItem
}

function runStatus(c?: Container): Status {
  if (!c) return 'unknown'
  if (c.state === 'running') return c.health === 'unhealthy' ? 'degraded' : 'up'
  if (c.state === 'restarting') return 'degraded'
  if (c.state === 'paused' || c.state === 'created') return 'paused'
  return 'down'
}

function inFilter(r: Row, f: Filter) {
  const s = r.u?.state
  switch (f) {
    // Every row with a newer version not applied, as Overview counts them: a rolled-back one too.
    case 'updates':
      return s === 'available' || s === 'scheduled' || s === 'skipped' || s === 'waiting_age' || s === 'awaiting_approval' || (s === 'failed' && !!r.u?.available)
    case 'failed':
      return s === 'failed' || s === 'error'
    case 'stopped':
      return !!r.c && r.c.state !== 'running'
    default:
      return s === f
  }
}

export function Updates({ query }: { query: URLSearchParams }) {
  if (query.get('v') === 'system') return <SystemUpdatesView />
  return <ContainerUpdates query={query} />
}

function SystemUpdatesView() {
  const { t } = useI18n()
  return (
    <div className="page">
      <PageHeader title={t('sub.containers.system')} sub={<SystemFigures />} />
      <SystemUpdates />
    </div>
  )
}

function ContainerUpdates({ query }: { query: URLSearchParams }) {
  const { t, fmt } = useI18n()
  const { can } = useSession()
  const { lock } = useReadOnly()
  const ups = useQuery<UpdateItem[]>('/updates')
  const ctrs = useQuery<Container[]>('/containers')
  const machines = useQuery<Machine[]>('/machines')
  const settings = useQuery<UpdateSettings>('/settings/updates')
  const all = useQuery<SettingsT>('/settings')
  const f0 = query.get('f') ?? ''
  const [filter, setFilter] = useState<Filter | 'all'>(OLD_FILTER[f0] ?? (FILTERS.includes(f0 as Filter) ? (f0 as Filter) : 'all'))
  const [machine, setMachine] = useState<number | null>(query.get('machine') ? Number(query.get('machine')) : null)
  const [search, setSearch] = useState('')
  const [checking, setChecking] = useState(false)
  const [sort, setSort] = useState<Sort>({ key: 'name', dir: 'asc' })
  const line = useStateLine()
  const apply = useApply()

  const rows = useMemo<Row[] | null>(() => {
    if (!ups.data || !ctrs.data) return null
    const byId = new Map<string, Row>()
    for (const c of ctrs.data) byId.set(c.id, { id: c.id, name: c.name, machineId: c.machineId, project: c.composeProject, c })
    for (const u of ups.data) {
      const r = byId.get(u.containerId)
      if (r) r.u = u
      else byId.set(u.containerId, { id: u.containerId, name: u.name, machineId: u.machineId, project: null, u })
    }
    return [...byId.values()]
  }, [ups.data, ctrs.data])

  const machineName = useMemo(() => new Map((machines.data ?? []).map((m) => [m.id, m.name])), [machines.data])
  const machineIds = useMemo(() => [...new Set((rows ?? []).map((r) => r.machineId))].sort((a, b) => (machineName.get(a) ?? '').localeCompare(machineName.get(b) ?? '')), [rows, machineName])
  const inMachine = useMemo(() => (rows ?? []).filter((r) => machine == null || r.machineId === machine), [rows, machine])

  const counts = useMemo(() => {
    const c = Object.fromEntries(FILTERS.map((f) => [f, 0])) as Record<Filter, number>
    for (const r of inMachine) for (const f of FILTERS) if (inFilter(r, f)) c[f]++
    return c
  }, [inMachine])

  const groups = useMemo(() => {
    const n = search.trim().toLowerCase()
    const shown = inMachine
      .filter((r) => filter === 'all' || inFilter(r, filter))
      .filter((r) => !n || `${r.name} ${r.u?.image ?? r.c?.image ?? ''} ${r.u?.service?.name ?? ''} ${r.project ?? ''}`.toLowerCase().includes(n))
    const many = machineIds.length > 1 && machine == null
    const map = new Map<string, { label: string; rows: Row[]; sort: string }>()
    for (const r of shown) {
      const m = machineName.get(r.machineId) ?? `#${r.machineId}`
      const p = r.project ?? t('ctr.noProject')
      const key = `${r.machineId}|${r.project ?? ''}`
      if (!map.has(key)) map.set(key, { label: many ? `${m} · ${p}` : p, rows: [], sort: `${m}\u0000${r.project ? '0' + r.project : '1'}` })
      map.get(key)!.rows.push(r)
    }
    const ordered = [...map.values()].sort((a, b) => a.sort.localeCompare(b.sort)).map((g) => ({ ...g, rows: sortRows(g.rows, sort) }))
    return sortGroups(ordered, sort)
  }, [inMachine, filter, search, machineIds, machine, machineName, sort, t])

  const disabled = settings.data ? !settings.data.enabled : false
  const airgap = !!all.data?.airgap
  const defaultMode = settings.data?.defaultMode ?? 'commit'
  const lastCheck = useMemo(() => (ups.data ?? []).reduce<string | null>((a, u) => (u.lastCheck && (!a || u.lastCheck > a) ? u.lastCheck : a), null), [ups.data])
  const running = inMachine.filter((r) => r.c?.state === 'running').length
  const error = ups.error ?? ctrs.error

  const ariaSort = (s: Sort, key: SortKey) => (s.key !== key ? undefined : s.dir === 'asc' ? ('ascending' as const) : ('descending' as const))
  const sortButton = (key: SortKey, label: string, right = false) => {
    const active = sort.key === key
    const Arrow = active && sort.dir === 'asc' ? ArrowUp : ArrowDown
    return (
      <button type="button" className={`th-sort${right ? ' th-sort--right' : ''}${active ? ' is-active' : ''}`} title={t('ctr.sortBy', { col: label })} onClick={() => setSort(nextSort(sort, key))}>
        {label}
        <Arrow aria-hidden="true" />
      </button>
    )
  }

  const check = async () => {
    setChecking(true)
    await api.post('/updates/check').catch(() => {})
    invalidate('/updates')
    setChecking(false)
  }

  const action = (it: UpdateItem) => {
    if (it.state === 'in_progress' && it.runId)
      return (
        <Link to={`/containers/runs/${it.runId}`} className="btn btn--sm btn--ghost">
          {t('upd.viewProgress')}
        </Link>
      )
    if (it.state === 'failed' && it.runId)
      return (
        <Link to={`/containers/runs/${it.runId}`} className="btn btn--sm btn--ghost">
          {t('upd.whatHappened')}
        </Link>
      )
    if (!can('update') || !it.available) return null
    if (it.state === 'awaiting_approval' || it.state === 'available' || it.state === 'scheduled' || it.state === 'waiting_age')
      return (
        <button className="btn btn--sm" onClick={() => apply(it)} aria-label={t(it.state === 'awaiting_approval' ? 'upd.approveApplyNamed' : 'upd.applyNamed', { name: it.name })} {...lock}>
          {it.state === 'awaiting_approval' ? t('upd.approveApply') : t('upd.apply')}
        </button>
      )
    return null
  }

  /** What the update column says: nothing when the container is current, the reason when something is off. */
  const note = (it: UpdateItem) => {
    switch (it.state) {
      case 'up_to_date':
      case 'available':
        return null
      case 'failed':
      case 'error':
        return <span className="ctr-note" data-tone="down">{line(it)}</span>
      case 'pinned':
        return (
          <span className="ctr-note">
            <Lock size={12} aria-hidden="true" /> {t('upd.pinned')}
          </span>
        )
      default:
        return <span className="ctr-note">{line(it)}</span>
    }
  }

  const deviates = (it: UpdateItem) => it.source !== 'gitops' || (it.repo?.mode ?? defaultMode) !== defaultMode

  return (
    <div className="page">
      <PageHeader
        title={t('nav.containers')}
        sub={
          rows && (
            <span className="figures">
              <span>{t('ctr.fig.count', { n: inMachine.length })}</span>
              {running < inMachine.length && <span data-tone="down">{t('ctr.fig.stopped', { n: inMachine.length - running })}</span>}
              <span>{counts.updates ? t('ctr.fig.updates', { n: counts.updates }) : t('ctr.fig.noUpdates')}</span>
              {counts.failed > 0 && <span data-tone="down">{t('ctr.fig.failed', { n: counts.failed })}</span>}
              {lastCheck && <span>{t('ctr.fig.checked', { when: fmt.rel(lastCheck) })}</span>}
            </span>
          )
        }
        actions={
          can('admin') &&
          !disabled && (
            <button className="btn" onClick={check} disabled={checking} aria-busy={checking}>
              <RefreshCw /> {t('upd.checkNow')}
            </button>
          )
        }
      />
      {(disabled || airgap) && <DisabledBanner airgap={airgap} />}
      <div className="toolbar">
        <div className="filter-tabs" role="group" aria-label={t('uptime.filter')}>
          <button aria-pressed={filter === 'all'} onClick={() => setFilter('all')}>
            {t('uptime.f.all')} <span className="count">{rows ? inMachine.length : ''}</span>
          </button>
          {FILTERS.map((f) =>
            counts[f] === 0 && f !== 'updates' && filter !== f ? null : (
              <button key={f} aria-pressed={filter === f} onClick={() => setFilter(f)}>
                {f === 'failed' && <StatusDot status="down" />}
                {t(`ctr.f.${f}` as Key)} <span className="count">{rows ? counts[f] : ''}</span>
              </button>
            ),
          )}
        </div>
        <div className="search-input">
          <Search />
          <input className="input" type="search" placeholder={t('upd.search')} aria-label={t('upd.search')} value={search} onChange={(e) => setSearch(e.target.value)} />
        </div>
      </div>
      {(machineIds.length > 1 || machine != null) && (
        <div className="filter-tabs ctr-machines" role="group" aria-label={t('ctr.machine')}>
          <button aria-pressed={machine == null} onClick={() => setMachine(null)}>
            {t('ctr.allMachines')}
          </button>
          {machineIds.map((id) => (
            <button key={id} aria-pressed={machine === id} onClick={() => setMachine(id)}>
              {machineName.get(id) ?? `#${id}`} <span className="count">{rows?.filter((r) => r.machineId === id).length}</span>
            </button>
          ))}
        </div>
      )}
      {error ? (
        <ErrorState error={error} onRetry={() => (ups.reload(), ctrs.reload())} />
      ) : !rows ? (
        <div className="table-wrap" aria-busy="true">
          <table className="table table--compact">
            <tbody>
              {Array.from({ length: 12 }, (_, i) => (
                <tr key={i}>
                  <td>
                    <Skeleton w={`${30 + ((i * 17) % 40)}%`} />
                  </td>
                  <td>
                    <Skeleton w={90} />
                  </td>
                  <td>
                    <Skeleton w={120} />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : rows.length === 0 ? (
        <div className="panel">
          <EmptyState icon={<Boxes />} title={t('ctr.emptyTitle')} body={disabled ? t('upd.emptyDisabled') : t('ctr.emptyBody')} />
        </div>
      ) : groups.length === 0 ? (
        <div className="panel">
          <EmptyState
            icon={<Search />}
            title={filter === 'updates' && !search ? t('upd.noneAvailableTitle') : t('uptime.noMatchTitle')}
            body={filter === 'updates' && !search ? t('upd.noneAvailableBody') : t('uptime.noMatchBody')}
          />
        </div>
      ) : (
        <div className="table-wrap">
          <table className="table table--compact ctr-table">
            <thead>
              <tr>
                <th aria-sort={ariaSort(sort, 'name')}>{sortButton('name', t('ctr.col.container'))}</th>
                <th className="ctr-hide-sm">{t('ctr.col.version')}</th>
                <th>{t('ctr.col.update')}</th>
                <th className="ctr-hide-sm" data-align="end" aria-sort={ariaSort(sort, 'cpu')}>
                  {sortButton('cpu', 'CPU', true)}
                </th>
                <th className="ctr-hide-sm" data-align="end" aria-sort={ariaSort(sort, 'mem')}>
                  {sortButton('mem', t('ctr.col.memory'), true)}
                </th>
                <th className="ctr-hide-sm">
                  <span className="sr-only">{t('ctr.col.action')}</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {groups.map((g) => (
                <Fragment key={g.label}>
                  <tr className="table__group">
                    <td colSpan={6}>
                      {g.label} <span className="ctr-group-count">{g.rows.length}</span>
                    </td>
                  </tr>
                  {g.rows.map((r) => {
                    const it = r.u
                    const st = runStatus(r.c)
                    const app = it?.service && !sameName(it.service.name, r.name) ? it.service.name : null
                    return (
                      <tr key={r.id} data-state={it?.state}>
                        <td>
                          <span className="ctr-name">
                            <StatusDot status={st} />
                            <Link to={`/containers/${encodeURIComponent(r.id)}`} className="cell-name truncate">
                              {r.name}
                            </Link>
                            {app && <span className="faint truncate">{app}</span>}
                            {st !== 'up' && r.c && <span className={`ctr-run${st === 'down' ? ' ctr-run--down' : ''}`}>{t(`cstate.${r.c.state}` as Key)}</span>}
                          </span>
                        </td>
                        <td className="ctr-hide-sm">
                          <span className="ctr-version mono">
                            <span className="truncate">{it ? it.currentTag || shortDigest(it.currentDigest) : (r.c?.image.split(':')[1] ?? '—')}</span>
                            {it?.available && (
                              <>
                                <ArrowRight size={12} aria-label={t('upd.to')} />
                                <strong className="truncate">{it.available.change === 'digest' ? shortDigest(it.available.digest) : it.available.tag}</strong>
                              </>
                            )}
                          </span>
                        </td>
                        <td>
                          {it && (
                            <Link to={`/containers/${encodeURIComponent(r.id)}/update`} className="ctr-update">
                              {it.available && it.state !== 'failed' && <ChangeBadge change={it.available.change} />}
                              {it.available && it.assessment && it.assessment.risk !== 'low' && <RiskBadge a={it.assessment} />}
                              {note(it)}
                              {it.state !== 'pinned' && deviates(it) && <SourceBadge item={it} />}
                            </Link>
                          )}
                        </td>
                        <td className="num ctr-hide-sm">{r.c?.state === 'running' && r.c.cpuPct != null ? fmt.pct(r.c.cpuPct, 1, true) : ''}</td>
                        <td className="num ctr-hide-sm">{r.c?.state === 'running' && r.c.memBytes != null ? fmt.bytes(r.c.memBytes, true) : ''}</td>
                        <td data-align="end" className="ctr-hide-sm">
                          {it && action(it)}
                        </td>
                      </tr>
                    )
                  })}
                </Fragment>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}


// ---------- detail ----------

export function UpdateDetailPage({ id }: { id: string }) {
  const { t, fmt } = useI18n()
  const { can } = useSession()
  const { lock } = useReadOnly()
  const { confirm, toast } = useFeedback()
  const q = useQuery<UpdateDetail>(`/updates/${encodeURIComponent(id)}`)
  const apply = useApply()
  const revert = useRevert()
  const chatOn = !!useChatStatus().data?.enabled
  const it = q.data
  const back = (
    <Link to="/containers" className="back-link">
      <ArrowLeft /> {t('nav.containers')}
    </Link>
  )
  if (q.error) return <div className="page">{back}<ErrorState error={q.error} onRetry={q.reload} /></div>
  if (!it)
    return (
      <div className="page" aria-busy="true">
        {back}
        <Skeleton w={240} h={28} />
        <div style={{ height: 20 }} />
        <Skeleton h={220} r={14} />
      </div>
    )

  const skip = async () => {
    if (!it.available) return
    const ok = await confirm({ title: t('upd.skipTitle', { tag: it.available.tag }), body: t('upd.skipBody'), action: t('upd.skip') })
    if (!ok) return
    try {
      await api.post(`/updates/${encodeURIComponent(it.containerId)}/skip`, { tag: it.available.tag })
      q.reload()
      invalidate('/updates')
      toast({ text: t('upd.skipped', { tag: it.available.tag }) })
    } catch (e) {
      toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
    }
  }

  const unskip = async () => {
    try {
      await api.post(`/updates/${encodeURIComponent(it.containerId)}/skip`, { tag: '' })
      q.reload()
      invalidate('/updates')
      toast({ text: t('upd.unskipped', { tag: it.available?.tag ?? '' }) })
    } catch (e) {
      toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
    }
  }

  const base = imageBase(it.image)
  return (
    <div className="page">
      <PageHeader
        back={back}
        title={it.name}
        sub={
          <span className="row" style={{ flexWrap: 'wrap' }}>
            <StateBadge state={it.state} />
            <span className="mono faint truncate">{base}</span>
            {it.service && !sameName(it.service.name, it.name) && <span className="faint">{it.service.name}</span>}
          </span>
        }
        actions={
          <>
            {chatOn && it.available && (
              <button
                className="btn"
                onClick={() => openChat({ prompt: t('chat.askUpdate', { name: it.name, from: it.currentTag, to: it.available!.tag }), send: true, fresh: true })}
              >
                <MessageSquare /> {t('chat.askAi')}
              </button>
            )}
            {can('update') &&
          it.available &&
          it.state !== 'in_progress' && (
            <>
              {can('admin') && it.state === 'skipped' && (
                <button className="btn" onClick={unskip}>
                  <RefreshCw /> {t('upd.unskip')}
                </button>
              )}
              {can('admin') && it.state !== 'skipped' && (
                <button className="btn" onClick={skip}>
                  <SkipForward /> {t('upd.skip')}
                </button>
              )}
              {!it.available?.database?.noCopy && (
                <button className="btn btn--primary" onClick={() => apply(it)} {...lock}>
                  <ArrowUpCircle /> {it.state === 'awaiting_approval' ? t('upd.approveApply') : t('upd.applyNow')}
                </button>
              )}
            </>
          )}
          </>
        }
      />
      <UpdateExplain it={it} />
      <div className="detail-grid">
        <div className="stack" style={{ minWidth: 0 }}>
          {it.available ? (
            <section className="panel" aria-labelledby="avail-title">
              <div className="panel__header" style={{ flexWrap: 'wrap' }}>
                <h2 className="panel__title" id="avail-title">
                  {t('upd.availableTitle')}
                </h2>
                <ChangeBadge change={it.available.change} />
                {it.assessment && <RiskBadge a={it.assessment} />}
                <span className="spacer" />
                <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
                  {t('upd.published', { when: fmt.rel(it.available.created) })}
                </span>
              </div>
              <div className="panel__body stack">
                {it.available.database && <DatabaseNotice db={it.available.database} />}
                {it.assessment ? <AssessmentView a={it.assessment} notesUrl={it.notesUrl} /> : <p className="muted">{t('upd.noAssessment')}</p>}
                <ChangePreview it={it} />
              </div>
            </section>
          ) : (
            <section className="panel">
              <EmptyState
                icon={it.state === 'pinned' ? <Lock /> : <ArrowUpCircle />}
                title={it.state === 'pinned' ? t('upd.pinnedTitle') : t('upd.upToDateTitle')}
                body={it.state === 'pinned' ? it.strategy.reason ?? t('upd.line.pinned') : t('upd.upToDateBody', { tag: it.currentTag })}
              />
            </section>
          )}
          {it.stop && (
            <section className="panel" aria-labelledby="stop-title">
              <div className="panel__header">
                <h2 className="panel__title" id="stop-title">
                  {t('upd.stopTitle', { tag: it.stop.tag || it.stop.missing || '' })}
                </h2>
              </div>
              <div className="panel__body stack">
                <p className="muted" style={{ margin: 0 }}>
                  {it.stop.text}
                </p>
                {it.stopRule ? <OfficialDocs href={it.stopRule.doc} /> : <p className="muted" style={{ margin: 0 }}>{t('upd.stopAsked')}</p>}
              </div>
            </section>
          )}
          {it.beyond && (
            <section className="panel" aria-labelledby="beyond-title">
              <div className="panel__header" style={{ flexWrap: 'wrap' }}>
                <h2 className="panel__title" id="beyond-title">
                  {t(it.beyond.held ? 'upd.heldTitle' : 'upd.beyondTitle', { tag: it.beyond.tag })}
                </h2>
                <ChangeBadge change={it.beyond.change} />
              </div>
              <div className="panel__body stack">
                <p className="muted" style={{ margin: 0 }}>
                  {it.beyond.held
                    ? `${t('upd.heldBody', { tag: it.beyond.tag })} ${it.beyond.held}`
                    : `${t('upd.beyondBody', { tag: it.beyond.tag })}${it.strategy.reason ? ` ${it.strategy.reason}` : ''}`}
                </p>
                {it.beyond.database && <DatabaseNotice db={it.beyond.database} />}
                {can('update') && it.state !== 'in_progress' && !it.beyond.database?.noCopy && (
                  <div className="row">
                    <button className="btn" onClick={() => apply(it, it.beyond!.tag)} {...lock}>
                      <ArrowUpCircle /> {t('upd.beyondApply', { tag: it.beyond.tag })}
                    </button>
                  </div>
                )}
              </div>
            </section>
          )}
          <section className="section" style={{ marginBottom: 0 }}>
            <h2>{t('upd.history')}</h2>
            {it.history.length === 0 ? (
              <p className="muted">{t('upd.noHistoryBody')}</p>
            ) : (
              <div className="table-wrap">
                <table className="table">
                  <thead>
                    <tr>
                      <th>{t('upd.histCol.result')}</th>
                      <th>{t('ctr.col.version')}</th>
                      <th>{t('upd.histCol.who')}</th>
                      <th>{t('upd.histCol.when')}</th>
                      <th>
                        <span className="sr-only">{t('ctr.col.action')}</span>
                      </th>
                    </tr>
                  </thead>
                  <tbody>
                    {it.history.map((r) => (
                      <tr key={r.id}>
                        <td>
                          <RunStateBadge state={r.state} superseded={r.superseded} />
                        </td>
                        <td>
                          <Link to={`/containers/runs/${r.id}`} className="ctr-version mono">
                            {r.from.tag} <ArrowRight size={12} aria-label={t('upd.to')} /> <strong>{r.to.tag}</strong>
                          </Link>
                        </td>
                        <td className="muted">{actorName(r, t)}</td>
                        <td className="muted">{fmt.dateTime(r.startedAt)}</td>
                        <td data-align="end">
                          {can('update') && r.state === 'succeeded' && (
                            <button className="btn btn--sm btn--ghost" onClick={() => revert(r)} {...lock}>
                              <RotateCcw /> {t('upd.revertTo', { tag: r.from.tag })}
                            </button>
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </section>
        </div>
        <aside className="stack">
          <StrategyCard it={it} onSaved={q.reload} />
          <section className="panel">
            <div className="panel__header">
              <h2 className="panel__title">{t('upd.current')}</h2>
            </div>
            <div className="panel__body">
              <dl className="kv">
                <dt>{t('upd.tag')}</dt>
                <dd className="mono">{it.currentTag}</dd>
                <dt>Digest</dt>
                <dd className="mono">{shortDigest(it.currentDigest)}</dd>
                <dt>{t('upd.where')}</dt>
                <dd>
                  {it.repo ? (
                    <>
                      <div>{it.repo.repo}</div>
                      <div className="mono faint">
                        {pathBreaks(it.repo.path)}
                      </div>
                    </>
                  ) : it.compose ? (
                    <div className="mono faint">{pathBreaks(it.compose.path)}</div>
                  ) : (
                    t('upd.source.inplace')
                  )}
                </dd>
                <dt>{t('upd.lastCheck')}</dt>
                <dd>{it.lastCheck ? fmt.rel(it.lastCheck) : '—'}</dd>
              </dl>
            </div>
          </section>
        </aside>
      </div>
    </div>
  )
}

/** Lets a long path wrap after a slash, never before one. */
function pathBreaks(path: string) {
  return path.split('/').map((seg, i, a) => (
    <span key={i}>
      {seg}
      {i < a.length - 1 && '/'}
      <wbr />
    </span>
  ))
}

function UpdateExplain({ it }: { it: UpdateDetail }) {
  const { t } = useI18n()
  const line = useStateLine()
  const status = STATE_DOT[it.state]
  if (it.state === 'up_to_date' || it.state === 'pinned' || it.state === 'available') return null
  // The item may not carry the run's id: the newest run in the history is the one that failed.
  const failedRun = it.state === 'failed' ? (it.history.find((r) => r.id === it.runId) ?? it.history.reduce<UpdateRun | undefined>((a, r) => (!a || r.startedAt > a.startedAt ? r : a), undefined)) : undefined
  return (
    <div className="explain" data-status={status === 'down' ? 'down' : status === 'degraded' ? 'degraded' : undefined}>
      <AlertTriangle />
      <div className="stack" style={{ gap: 'var(--s-1)' }}>
        <div>{line(it)}</div>
        {failedRun?.diagnosis && <div className="muted">{failedRun.diagnosis}</div>}
        {failedRun && <Link to={`/containers/runs/${failedRun.id}`}>{t('upd.whatHappened')}</Link>}
      </div>
    </div>
  )
}

/** Notes and summaries come from outside: shown as plain text only. */
function AssessmentView({ a, notesUrl }: { a: Assessment; notesUrl: string | null }) {
  const { t } = useI18n()
  const list = (title: string, items: string[]) =>
    items.length > 0 && (
      <div>
        <div className="field__label" style={{ marginBottom: 4 }}>
          {title}
        </div>
        <ul style={{ margin: 0, paddingLeft: 18, display: 'grid', gap: 2 }}>
          {items.map((x, i) => (
            <li key={i} className={title === t('upd.breaking') ? '' : 'muted'}>
              {x}
            </li>
          ))}
        </ul>
      </div>
    )
  return (
    <div className="stack" style={{ gap: 'var(--s-3)' }}>
      <p style={{ maxWidth: '70ch' }}>{a.summary}</p>
      {list(t('upd.breaking'), a.breaking)}
      {list(t('upd.migrations'), a.migrations)}
      {a.newEnv.length > 0 && (
        <div>
          <div className="field__label" style={{ marginBottom: 4 }}>
            {t('upd.newEnv')}
          </div>
          <div className="row" style={{ flexWrap: 'wrap', gap: 4 }}>
            {a.newEnv.map((v) => (
              <span key={v} className="badge mono">
                {v}
              </span>
            ))}
          </div>
        </div>
      )}
      <div className="row faint" style={{ fontSize: 'var(--text-sm)', flexWrap: 'wrap' }}>
        <span>{a.by === 'ai' ? t('upd.byAi') : t('upd.byHeuristic')}</span>
        {notesUrl && (
          <a href={notesUrl} target="_blank" rel="noopener noreferrer nofollow" className="row" style={{ gap: 4 }}>
            {t('upd.notes')} <ExternalLink size={13} />
          </a>
        )}
      </div>
    </div>
  )
}

function ChangePreview({ it }: { it: UpdateItem }) {
  const { t } = useI18n()
  if (!it.available) return null
  const base = imageBase(it.image)
  if (it.source === 'inplace' || it.available.change === 'digest')
    return (
      <div className="callout">
        <RefreshCw />
        <span>
          {it.available.change === 'digest'
            ? t('upd.previewDigest', { tag: it.currentTag, from: shortDigest(it.currentDigest), to: shortDigest(it.available.digest) })
            : t('upd.previewInplace')}
        </span>
      </div>
    )
  return (
    <div>
      <div className="field__label" style={{ marginBottom: 6 }}>
        {it.compose
          ? t('upd.preview.compose')
          : t(`upd.preview.${it.repo?.mode ?? 'commit'}` as Key, { repo: it.repo?.repo ?? '', branch: it.repo?.branch ?? '' })}
      </div>
      <div className="diff" role="figure" aria-label={t('upd.diffLabel')}>
        <div className="diff__file mono">{it.compose?.path ?? it.repo?.path}</div>
        <div className="diff__line" data-kind="del">
          <span aria-hidden="true">-</span>
          <span className="mono">    image: {base}:{it.currentTag}</span>
        </div>
        <div className="diff__line" data-kind="add">
          <span aria-hidden="true">+</span>
          <span className="mono">    image: {base}:{it.available.tag}</span>
        </div>
      </div>
      <p className="faint" style={{ fontSize: 'var(--text-xs)', marginTop: 6 }}>
        {t('upd.onlyThisLine')}
      </p>
    </div>
  )
}

function StrategyCard({ it, onSaved }: { it: UpdateDetail; onSaved: () => void }) {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const verifyDefault = useVerifyDefault()
  const { toast } = useFeedback()
  const [editing, setEditing] = useState(false)
  const [d, setD] = useState({
    kind: it.strategy.kind,
    constraint: it.strategy.constraint ?? '',
    pattern: it.strategy.pattern ?? '',
    auto: it.strategy.auto,
    minAgeDays: it.strategy.minAgeDays,
    oneMajor: !!it.strategy.oneMajor,
    verifySeconds: it.verifySeconds || verifyDefault,
  })
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const s: UpdateStrategy = it.strategy

  const patternOk = (() => {
    if (d.kind !== 'pattern' || !d.pattern) return null
    try {
      return new RegExp(`^(?:${d.pattern})$`).test(it.currentTag)
    } catch {
      return 'bad' as const
    }
  })()

  const save = async (e: FormEvent) => {
    e.preventDefault()
    if (d.kind === 'semver' && !/^(\^|~|>=?|<=?|=)?\s*v?\d/.test(d.constraint.trim())) return setErr(t('upd.err.constraint'))
    if (d.kind === 'pattern' && patternOk === 'bad') return setErr(t('upd.err.pattern'))
    if (d.minAgeDays < 0 || d.minAgeDays > 60) return setErr(t('upd.err.minAge'))
    setErr('')
    setBusy(true)
    try {
      await api.put(`/updates/${encodeURIComponent(it.containerId)}/policy`, {
        kind: d.kind,
        constraint: d.kind === 'semver' ? d.constraint.trim() : '',
        pattern: d.kind === 'pattern' ? d.pattern : '',
        auto: d.auto,
        minAgeDays: d.minAgeDays,
        oneMajor: d.oneMajor,
        verifySeconds: !it.verifySeconds && d.verifySeconds === verifyDefault ? 0 : d.verifySeconds,
      })
      setEditing(false)
      onSaved()
      invalidate('/updates')
      toast({ text: t('upd.policySaved') })
    } catch (er) {
      setErr(er instanceof ApiError && er.message !== er.code ? er.message : t('error.generic.title'))
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="panel" aria-labelledby="strat-title">
      <div className="panel__header">
        <h2 className="panel__title" id="strat-title">
          {t('upd.strategy')}
        </h2>
        <span className="spacer" />
        {isAdmin && !editing && (
          <button className="btn btn--sm btn--ghost" onClick={() => setEditing(true)}>
            {t('action.edit')}
          </button>
        )}
      </div>
      {!editing ? (
        <div className="panel__body stack" style={{ gap: 'var(--s-3)' }}>
          <dl className="kv">
            <dt>{t('upd.kind')}</dt>
            <dd>
              {t(`upd.kind.${s.kind}` as Key)}
              {s.kind === 'semver' && s.constraint && <span className="mono"> {s.constraint}</span>}
              {s.kind === 'pattern' && s.pattern && <span className="mono"> {s.pattern}</span>}
            </dd>
            <dt>{t('upd.auto')}</dt>
            <dd>{t(`upd.auto.${s.auto}` as Key)}</dd>
            {(it.stopRule || s.oneMajor) && (
              <>
                <dt>{t('upd.stops')}</dt>
                <dd>
                  {t(it.stopRule?.kind === 'versions' ? 'upd.stops.versions' : 'upd.oneMajor')}
                  {it.stopRule && (
                    <>
                      {' · '}
                      <OfficialDocs href={it.stopRule.doc} />
                    </>
                  )}
                </dd>
              </>
            )}
            <dt>{t('upd.minAge')}</dt>
            <dd>{t('upd.days', { n: s.minAgeDays })}</dd>
            <dt>{t('upd.verify')}</dt>
            <dd>{fmt.dur((it.verifySeconds || verifyDefault) * 1000)}</dd>
          </dl>
          <p className="faint" style={{ fontSize: 'var(--text-sm)' }}>
            {t(`upd.stratSource.${s.source}` as Key)}
            {s.reason && (
              <>
                <br />
                {s.reason}
              </>
            )}
          </p>
        </div>
      ) : (
        <form className="panel__body stack" onSubmit={save} noValidate>
          <Field label={t('upd.kind')} hint={t(`upd.kindHint.${d.kind}` as Key)}>
            {(fid, h) => (
              <select id={fid} aria-describedby={h} className="select" value={d.kind} onChange={(e) => setD({ ...d, kind: e.target.value as UpdateStrategy['kind'] })}>
                {(['digest', 'semver', 'pattern', 'pinned'] as const).map((k) => (
                  <option key={k} value={k}>
                    {t(`upd.kind.${k}` as Key)}
                  </option>
                ))}
              </select>
            )}
          </Field>
          {d.kind === 'semver' && (
            <Field label={t('upd.constraint')} hint={t('upd.constraintHint')}>
              {(fid, h) => <input id={fid} aria-describedby={h} className="input mono" value={d.constraint} placeholder="^2.2" onChange={(e) => setD({ ...d, constraint: e.target.value })} />}
            </Field>
          )}
          {d.kind === 'pattern' && (
            <Field
              label={t('upd.pattern')}
              hint={patternOk === 'bad' ? t('upd.err.pattern') : patternOk === false ? t('upd.patternNoMatch', { tag: it.currentTag }) : t('upd.patternHint')}
            >
              {(fid, h) => <input id={fid} aria-describedby={h} className="input mono" value={d.pattern} placeholder="\d+\.\d+-alpine" onChange={(e) => setD({ ...d, pattern: e.target.value })} />}
            </Field>
          )}
          {d.kind !== 'pinned' && (
            <>
              <Field label={t('upd.auto')} hint={t('upd.autoHint')}>
                {(fid, h) => (
                  <select id={fid} aria-describedby={h} className="select" value={d.auto} onChange={(e) => setD({ ...d, auto: e.target.value as UpdateStrategy['auto'] })}>
                    {(['none', 'digest', 'patch', 'minor', 'major'] as const).map((k) => (
                      <option key={k} value={k}>
                        {t(`upd.auto.${k}` as Key)}
                      </option>
                    ))}
                  </select>
                )}
              </Field>
              {it.stopRule?.kind !== 'versions' && (
                <label className="row" style={{ gap: 8 }}>
                  <input type="checkbox" checked={d.oneMajor || !!it.stopRule} disabled={!!it.stopRule} onChange={(e) => setD({ ...d, oneMajor: e.target.checked })} />
                  {t('upd.oneMajor')}
                </label>
              )}
              <Field label={t('upd.minAge')} hint={t('upd.minAgeHint')}>
                {(fid, h) => <input id={fid} aria-describedby={h} type="number" min={0} max={60} className="input num" value={d.minAgeDays} onChange={(e) => setD({ ...d, minAgeDays: Number(e.target.value) })} />}
              </Field>
              <Field label={t('upd.verify')} hint={t('unit.secondsHint')}>
                {(fid, h) => <input id={fid} aria-describedby={h} type="number" min={60} max={7200} className="input num" value={d.verifySeconds} onChange={(e) => setD({ ...d, verifySeconds: Number(e.target.value) })} />}
              </Field>
            </>
          )}
          {err && (
            <div className="callout" data-tone="error" role="alert">
              <AlertTriangle /> {err}
            </div>
          )}
          <div className="row" style={{ justifyContent: 'flex-end' }}>
            <button type="button" className="btn btn--ghost" onClick={() => setEditing(false)}>
              {t('action.cancel')}
            </button>
            <button className="btn btn--primary" disabled={busy} aria-busy={busy}>
              {t('action.save')}
            </button>
          </div>
        </form>
      )}
    </section>
  )
}

// ---------- run ----------

export function UpdateRunPage({ id }: { id: number }) {
  const { t, fmt } = useI18n()
  const { can } = useSession()
  const { lock } = useReadOnly()
  const verifyDefault = useVerifyDefault()
  const q = useQuery<UpdateRun>(`/updates/runs/${id}`)
  const revert = useRevert()
  const r = q.data
  const [now, setNow] = useState(Date.now())
  const final = r ? FINAL_RUN.includes(r.state) : true

  useEffect(() => onLiveEvent((type) => type === 'update' && q.reload()), [q.reload])
  useEffect(() => {
    if (final) return
    const poll = window.setInterval(() => q.reload(), 2000)
    const tick = window.setInterval(() => setNow(Date.now()), 1000)
    return () => {
      window.clearInterval(poll)
      window.clearInterval(tick)
    }
  }, [final]) // eslint-disable-line react-hooks/exhaustive-deps

  const back = (
    <Link to={r ? `/containers/${encodeURIComponent(r.containerId)}/update` : '/containers'} className="back-link">
      <ArrowLeft /> {r?.name ?? t('nav.containers')}
    </Link>
  )
  if (q.error) return <div className="page">{back}<ErrorState error={q.error} onRetry={q.reload} /></div>
  if (!r)
    return (
      <div className="page" aria-busy="true">
        {back}
        <Skeleton w={300} h={28} />
        <div style={{ height: 20 }} />
        <Skeleton h={260} r={14} />
      </div>
    )

  const verifyStep = r.steps.find((s) => s.name === 'verify' && s.status === 'running')
  const left = verifyStep?.at ? Math.max(0, new Date(verifyStep.at).getTime() + (r.verifySeconds || verifyDefault) * 1000 - now) : null
  const took = r.endedAt ? fmt.dur(new Date(r.endedAt).getTime() - new Date(r.startedAt).getTime()) : null
  const stepName = (n: string) => (KNOWN_STEPS.includes(n) ? t(`upd.step.${n}` as Key) : n)

  return (
    <div className="page">
      <PageHeader
        back={back}
        title={t('upd.runTitle', { name: r.name })}
        sub={
          <span className="row" style={{ flexWrap: 'wrap' }}>
            <RunStateBadge state={r.state} superseded={r.superseded} />
            <span className="mono">{r.from.tag}</span>
            <ArrowRight size={14} className="faint" />
            <span className="mono">{r.to.tag}</span>
            <span className="faint">
              · {t(r.mode === 'inplace' ? 'upd.source.inplace' : (`upd.mode.${r.mode}` as Key))} · {actorName(r, t)}
              {r.actorKind === 'apikey' && ` (${t('audit.viaKey')})`} · {fmt.dateTime(r.startedAt)}
              {took && ` · ${t('run.took', { d: took })}`}
            </span>
          </span>
        }
        actions={
          can('update') &&
          r.state === 'succeeded' && (
            <button className="btn" onClick={() => revert(r)} {...lock}>
              <RotateCcw /> {t('upd.revertTo', { tag: r.from.tag })}
            </button>
          )
        }
      />
      {r.diagnosis && (
        <div className="explain" data-status={r.superseded ? undefined : r.state === 'reverted' ? 'degraded' : 'down'}>
          <AlertTriangle />
          <div>
            <div style={{ fontWeight: 500 }}>{r.superseded ? t('upd.supersededTitle') : r.state === 'reverted' ? t('upd.revertedTitle') : t('upd.failedTitle')}</div>
            <div className="muted" style={{ whiteSpace: 'pre-wrap' }}>
              {r.diagnosis}
            </div>
          </div>
        </div>
      )}
      {['reverted', 'failed', 'revert_failed'].includes(r.state) && !r.superseded && r.mode !== 'inplace' && <FixPanel run={r} />}
      {(r.commit || r.pr || r.revertCommit) && (
        <div className="row" style={{ flexWrap: 'wrap', marginBottom: 'var(--s-4)', gap: 'var(--s-2)' }}>
          {r.commit && (
            <a className="btn btn--sm" href={r.commit.url} target="_blank" rel="noopener noreferrer">
              <GitCommitHorizontal /> {t('upd.commit')} <span className="mono">{r.commit.sha.slice(0, 7)}</span>
            </a>
          )}
          {r.pr && (
            <a className="btn btn--sm" href={r.pr.url} target="_blank" rel="noopener noreferrer">
              <GitPullRequest /> PR #{r.pr.number} <span className="faint">· {r.pr.state}</span>
            </a>
          )}
          {r.revertCommit && (
            <a className="btn btn--sm" href={r.revertCommit.url} target="_blank" rel="noopener noreferrer">
              <RotateCcw /> {t('upd.revertCommit')} <span className="mono">{r.revertCommit.sha.slice(0, 7)}</span>
            </a>
          )}
        </div>
      )}
      <section className="panel" aria-labelledby="utl-title" style={{ marginBottom: 'var(--s-4)' }}>
        <div className="panel__header">
          <h2 className="panel__title" id="utl-title">
            {t('run.timeline')}
          </h2>
          <span className="spacer" />
          {left != null && (
            <span className="badge num" aria-live="off">
              {t('upd.verifyLeft', { d: fmt.dur(left) })}
            </span>
          )}
        </div>
        <ol className="rb-timeline" aria-live="polite">
          {r.steps.map((s, i) => (
            <li key={i} data-status={s.status}>
              <span className="rb-timeline__dot">
                <StatusDot status={STEP_DOT[s.status]} />
              </span>
              <div style={{ minWidth: 0, flex: 1 }}>
                <div className="row" style={{ flexWrap: 'wrap' }}>
                  <span style={{ fontWeight: 500 }}>{stepName(s.name)}</span>
                  {s.status !== 'ok' && (
                    <span className="badge" data-status={s.status === 'failed' ? 'down' : undefined}>
                      {t(`step.${s.status}` as Key)}
                    </span>
                  )}
                </div>
                {s.message && (
                  <div style={{ fontSize: 'var(--text-sm)', color: s.status === 'failed' ? 'var(--down)' : 'var(--text-2)' }}>{s.message}</div>
                )}
              </div>
              <span className="faint num" style={{ fontSize: 'var(--text-xs)' }}>
                {s.at ? fmt.time(s.at, true) : ''}
              </span>
            </li>
          ))}
        </ol>
      </section>
      {r.assessment && (
        <section className="panel">
          <div className="panel__header">
            <h2 className="panel__title">{t('upd.assessment')}</h2>
            <RiskBadge a={r.assessment} />
          </div>
          <div className="panel__body">
            <AssessmentView a={r.assessment} notesUrl={r.notesUrl} />
          </div>
        </section>
      )}
    </div>
  )
}

// ---------- AI fix proposal for a failed update (phase 6) ----------

const FIX_TONE: Record<UpdateFix['confidence'], Status> = { low: 'degraded', medium: 'unknown', high: 'up' }

function FixPanel({ run }: { run: UpdateRun }) {
  const { t, fmt } = useI18n()
  const { can } = useSession()
  const { lock } = useReadOnly()
  const { toast } = useFeedback()
  const chatOn = useChatStatus().data?.enabled
  const key = `/updates/runs/${run.id}/fix`
  const q = useQuery<UpdateFix>(key)
  const [busy, setBusy] = useState<'generate' | 'pr' | 'discard' | null>(null)
  const fix = q.data
  const none = !fix && q.error?.status === 404
  // A third-party app's fix is written to the compose on its machine, not a PR.
  const host = run.mode === 'compose'
  const fail = (e: unknown) => toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })

  const generate = async () => {
    setBusy('generate')
    try {
      setQueryData(key, await api.post<UpdateFix>(key))
      invalidate(`/updates/runs/${run.id}`, true)
    } catch (e) {
      fail(e)
    } finally {
      setBusy(null)
    }
  }
  const openPr = async () => {
    if (!fix) return
    setBusy('pr')
    try {
      const f = await act<UpdateFix>(`/updates/fixes/${fix.id}/pr`)
      setQueryData(key, f)
      toast({ text: host ? t('fix.applying') : f.pr ? t('fix.prOpened', { n: f.pr.number }) : t('fix.prOpenedShort') })
    } catch (e) {
      fail(e)
    } finally {
      setBusy(null)
    }
  }
  const discard = async () => {
    if (!fix) return
    setBusy('discard')
    try {
      setQueryData(key, await api.post<UpdateFix>(`/updates/fixes/${fix.id}/discard`))
    } catch (e) {
      fail(e)
    } finally {
      setBusy(null)
    }
  }

  if (q.error && !none) return null
  // Without AI and without an earlier proposal there is nothing to offer here.
  if (none && !chatOn) return null
  if (!fix && !none) return <Skeleton h={120} r={14} />

  const canAct = can('update')
  const generating = busy === 'generate'
  return (
    <section className="panel fix" aria-labelledby="fix-title" style={{ marginBottom: 'var(--s-4)' }}>
      <div className="panel__header" style={{ flexWrap: 'wrap' }}>
        <Wrench size={16} className="faint" aria-hidden="true" />
        <h2 className="panel__title" id="fix-title">
          {t('fix.title')}
        </h2>
        {fix && fix.state !== 'failed' && (
          <span className="badge" data-status={FIX_TONE[fix.confidence]}>
            {t(`fix.confidence.${fix.confidence}` as Key)}
          </span>
        )}
        {fix && fix.state !== 'proposed' && <span className="badge">{t(`fix.state.${fix.state}` as Key)}</span>}
        <span className="spacer" />
        {fix && (
          <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
            {fix.model} · {fmt.rel(fix.createdAt)}
          </span>
        )}
      </div>
      <div className="panel__body stack" aria-busy={generating}>
        {generating ? (
          <p className="muted row">
            <span className="spin-dot" aria-hidden="true" /> {t('fix.generating')}
          </p>
        ) : !fix ? (
          <>
            <p className="muted">{chatOn ? t(host ? 'fix.introCompose' : 'fix.intro') : t('fix.noAi')}</p>
            {canAct && chatOn && (
              <div>
                <button className="btn btn--primary" onClick={generate}>
                  <Bot /> {t('fix.propose')}
                </button>
              </div>
            )}
          </>
        ) : (
          <>
            {fix.state === 'failed' ? (
              <div className="callout" data-tone="error">
                <AlertTriangle />
                <span>{fix.error || t('fix.failed')}</span>
              </div>
            ) : (
              <ChatText text={fix.explanation} />
            )}
            {fix.files.map((f) => (
              <div className="diff" key={f.path}>
                <div className="diff__file mono">
                  {f.path} <span className="faint">· {t(f.kind === 'env' ? 'fix.kind.env' : 'fix.kind.compose')}</span>
                </div>
                {f.diff.map((l, i) => (
                  <div key={i} className="diff__line mono" data-kind={l.op === '-' ? 'del' : l.op === '+' ? 'add' : l.text === '⋯' ? 'gap' : undefined}>
                    <span aria-label={l.op === '-' ? t('fix.removed') : l.op === '+' ? t('fix.added') : undefined}>{l.op.trim()}</span>
                    <span>{l.text}</span>
                  </div>
                ))}
              </div>
            ))}
            {fix.state === 'proposed' && <p className="faint" style={{ fontSize: 'var(--text-sm)' }}>{t(host ? 'fix.reviewNoteCompose' : 'fix.reviewNote')}</p>}
            {fix.prRunId != null && (
              <div>
                <Link to={`/containers/runs/${fix.prRunId}`} className="btn btn--sm">
                  <GitPullRequest /> {t('fix.followRun')}
                </Link>
              </div>
            )}
            {fix.pr && (
              <div>
                <a className="btn btn--sm" href={fix.pr.url} target="_blank" rel="noopener noreferrer">
                  <GitPullRequest /> PR #{fix.pr.number} <span className="faint">· {fix.pr.state}</span> <ExternalLink />
                </a>
              </div>
            )}
            {canAct && (
              <div className="row" style={{ flexWrap: 'wrap' }}>
                {fix.state === 'proposed' && (
                  <button className="btn btn--primary" onClick={openPr} disabled={busy != null} {...lock}>
                    {host ? <Wrench /> : <GitPullRequest />} {t(host ? 'fix.apply' : 'fix.openPr')}
                  </button>
                )}
                {chatOn && ['proposed', 'discarded', 'failed', 'closed'].includes(fix.state) && (
                  <button className="btn" onClick={generate} disabled={busy != null}>
                    <RefreshCw /> {t('fix.again')}
                  </button>
                )}
                {fix.state === 'proposed' && (
                  <button className="btn btn--ghost" onClick={discard} disabled={busy != null}>
                    <Trash2 /> {t('fix.discard')}
                  </button>
                )}
              </div>
            )}
          </>
        )}
      </div>
    </section>
  )
}
