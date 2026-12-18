import {
  Bot,
  AlertTriangle,
  ArrowLeft,
  ArrowRight,
  ArrowUpCircle,
  ExternalLink,
  GitCommitHorizontal,
  GitPullRequest,
  History,
  Lock,
  Plus,
  RefreshCw,
  RotateCcw,
  Search,
  SkipForward,
  MessageSquare,
  Trash2,
  Wrench,
} from 'lucide-react'
import { useEffect, useMemo, useState, type FormEvent, type ReactNode } from 'react'
import { act, api, ApiError } from '../api/client'
import { invalidate, onLiveEvent, setQueryData, useQuery } from '../api/store'
import type {
  Assessment,
  Settings as SettingsT,
  Status,
  GitProvider,
  UpdateChange,
  UpdateDetail,
  UpdateFix,
  UpdateItem,
  UpdateMode,
  UpdateRun,
  UpdateRunState,
  UpdateSettings,
  UpdateState,
  UpdatesWidget,
  UpdateStrategy,
} from '../api/types'
import { useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, Field, Forbidden, PageHeader, Skeleton, StatusDot, Switch } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { Link, navigate } from '../lib/router'
import { useReadOnly, useSession } from '../session'
import { ChatText, useChatStatus } from '../components/Chat'
import { openChat } from '../lib/chat'
import { SystemUpdates } from './SystemUpdates'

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
const shortDigest = (d: string) => (d ? d.replace(/^sha256:/, '').slice(0, 12) : '')
const registryOf = (image: string) => {
  const first = image.split('/')[0]
  return image.includes('/') && /[.:]/.test(first) ? first : 'Docker Hub'
}

/** The verification window: 0 on an item means «the default in Settings → Updates». */
function useVerifyDefault() {
  return useQuery<UpdateSettings>('/settings/updates').data?.verifySeconds || 600
}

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
function useApply() {
  const { t, fmt } = useI18n()
  const { confirm, toast } = useFeedback()
  const verifyDefault = useVerifyDefault()
  return async (it: UpdateItem, tag?: string) => {
    const to = tag ?? it.available?.tag ?? it.currentTag
    const verify = fmt.dur((it.verifySeconds || verifyDefault) * 1000)
    const body: ReactNode = (
      <div className="stack" style={{ gap: 8 }}>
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
      navigate(`/updates/runs/${res.id}`)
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
      navigate(`/updates/runs/${res.id}`)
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

// ---------- list ----------

type Filter = 'available' | 'awaiting_approval' | 'waiting_age' | 'in_progress' | 'failed' | 'up_to_date' | 'pinned'
const FILTERS: Filter[] = ['available', 'awaiting_approval', 'waiting_age', 'in_progress', 'failed', 'up_to_date', 'pinned']

function inFilter(it: UpdateItem, f: Filter) {
  switch (f) {
    case 'available':
      return it.state === 'available' || it.state === 'scheduled' || it.state === 'skipped'
    case 'in_progress':
      return it.state === 'in_progress'
    case 'failed':
      return it.state === 'failed' || it.state === 'error'
    case 'up_to_date':
      return it.state === 'up_to_date' || it.state === 'rate_limited' || it.state === 'disabled'
    default:
      return it.state === f
  }
}

/** Containers and system packages are two views of one page: both answer «what is out of date». */
function UpdatesViews({ view }: { view: 'containers' | 'system' }) {
  const { t } = useI18n()
  return (
    <div className="filter-tabs" role="tablist" aria-label={t('nav.updates')} style={{ marginBottom: 'var(--s-4)' }}>
      {(['containers', 'system'] as const).map((v) => (
        <button key={v} role="tab" aria-selected={view === v} aria-pressed={view === v} onClick={() => navigate(v === 'system' ? '/updates?v=system' : '/updates', true)}>
          {t(v === 'system' ? 'sys.tab' : 'upd.tabContainers')}
        </button>
      ))}
    </div>
  )
}

export function Updates({ query }: { query: URLSearchParams }) {
  if (query.get('v') === 'system') return <SystemUpdatesView />
  return <ContainerUpdates query={query} />
}

function SystemUpdatesView() {
  const { t } = useI18n()
  return (
    <div className="page">
      <PageHeader title={t('nav.updates')} sub={t('sys.sub')} />
      <UpdatesViews view="system" />
      <SystemUpdates />
    </div>
  )
}

function ContainerUpdates({ query }: { query: URLSearchParams }) {
  const { t } = useI18n()
  const { can } = useSession()
  const { lock } = useReadOnly()
  const q = useQuery<UpdateItem[]>('/updates')
  const settings = useQuery<UpdateSettings>('/settings/updates')
  const all = useQuery<SettingsT>('/settings')
  const [filter, setFilter] = useState<Filter | 'all'>((query.get('f') as Filter) || 'all')
  const [search, setSearch] = useState('')
  const line = useStateLine()
  const apply = useApply()

  const counts = useMemo(() => {
    const c = Object.fromEntries(FILTERS.map((f) => [f, 0])) as Record<Filter, number>
    for (const it of q.data ?? []) for (const f of FILTERS) if (inFilter(it, f)) c[f]++
    return c
  }, [q.data])

  const rank: Record<UpdateState, number> = {
    failed: 0,
    error: 1,
    in_progress: 2,
    awaiting_approval: 3,
    available: 4,
    scheduled: 5,
    waiting_age: 6,
    skipped: 6,
    rate_limited: 7,
    up_to_date: 8,
    disabled: 9,
    pinned: 10,
  }
  const shown = useMemo(() => {
    const n = search.trim().toLowerCase()
    return (q.data ?? [])
      .filter((it) => filter === 'all' || inFilter(it, filter))
      .filter((it) => !n || `${it.name} ${it.image} ${it.service?.name ?? ''}`.toLowerCase().includes(n))
      .sort((a, b) => rank[a.state] - rank[b.state] || a.name.localeCompare(b.name))
  }, [q.data, filter, search]) // eslint-disable-line react-hooks/exhaustive-deps

  const disabled = settings.data ? !settings.data.enabled : false
  const airgap = !!all.data?.airgap

  const primary = (it: UpdateItem) => {
    if (it.state === 'in_progress' && it.runId)
      return (
        <Link to={`/updates/runs/${it.runId}`} className="btn btn--sm">
          {t('upd.viewProgress')}
        </Link>
      )
    if (it.state === 'failed' && it.runId)
      return (
        <Link to={`/updates/runs/${it.runId}`} className="btn btn--sm">
          {t('upd.whatHappened')}
        </Link>
      )
    if (!can('update') || !it.available) return null
    if (it.state === 'awaiting_approval')
      return (
        <button className="btn btn--sm" onClick={() => apply(it)} {...lock}>
          {t('upd.approveApply')}
        </button>
      )
    if (it.state === 'available' || it.state === 'scheduled' || it.state === 'waiting_age')
      return (
        <button className="btn btn--sm" onClick={() => apply(it)} {...lock}>
          {t('upd.apply')}
        </button>
      )
    return null
  }

  return (
    <div className="page">
      <PageHeader
        title={t('nav.updates')}
        sub={t('upd.sub')}
        actions={
          can('admin') &&
          !disabled && (
            <button
              className="btn"
              onClick={async () => {
                await api.post('/updates/check').catch(() => {})
                invalidate('/updates')
              }}
            >
              <RefreshCw /> {t('upd.checkNow')}
            </button>
          )
        }
      />
      <UpdatesViews view="containers" />
      {(disabled || airgap) && <DisabledBanner airgap={airgap} />}
      <div className="toolbar">
        <div className="filter-tabs" role="group" aria-label={t('uptime.filter')}>
          <button aria-pressed={filter === 'all'} onClick={() => setFilter('all')}>
            {t('uptime.f.all')} <span className="count">{q.data?.length ?? ''}</span>
          </button>
          {FILTERS.map((f) =>
            counts[f] === 0 && f !== 'available' ? null : (
              <button key={f} aria-pressed={filter === f} onClick={() => setFilter(f)}>
                {f === 'failed' && <StatusDot status="down" />}
                {t(`upd.f.${f}` as Key)} <span className="count">{q.data ? counts[f] : ''}</span>
              </button>
            ),
          )}
        </div>
        <div className="search-input">
          <Search />
          <input className="input" type="search" placeholder={t('upd.search')} aria-label={t('upd.search')} value={search} onChange={(e) => setSearch(e.target.value)} />
        </div>
      </div>
      {q.error ? (
        <ErrorState error={q.error} onRetry={q.reload} />
      ) : !q.data ? (
        <div className="panel" aria-busy="true">
          {[0, 1, 2, 3, 4].map((i) => (
            <div className="urow" key={i}>
              <div className="stack" style={{ gap: 6 }}>
                <Skeleton w="50%" />
                <Skeleton w="30%" h={10} />
              </div>
              <Skeleton h={14} />
              <Skeleton h={14} />
              <span />
            </div>
          ))}
        </div>
      ) : q.data.length === 0 ? (
        <div className="panel">
          <EmptyState icon={<ArrowUpCircle />} title={t('upd.emptyTitle')} body={disabled ? t('upd.emptyDisabled') : t('upd.emptyBody')} />
        </div>
      ) : shown.length === 0 ? (
        <div className="panel">
          <EmptyState
            icon={<Search />}
            title={filter === 'available' && !search ? t('upd.noneAvailableTitle') : t('uptime.noMatchTitle')}
            body={filter === 'available' && !search ? t('upd.noneAvailableBody') : t('uptime.noMatchBody')}
          />
        </div>
      ) : (
        <div className="panel">
          {shown.map((it) => (
            <div className="urow" key={it.containerId} data-state={it.state}>
              <div style={{ minWidth: 0 }}>
                <div className="row" style={{ flexWrap: 'wrap' }}>
                  <StatusDot status={STATE_DOT[it.state]} />
                  <Link to={`/updates/${encodeURIComponent(it.containerId)}`} className="urow__name">
                    {it.name}
                  </Link>
                  {it.service && it.service.name !== it.name && <span className="faint">· {it.service.name}</span>}
                </div>
                <div className="urow__line">{line(it)}</div>
              </div>
              <div className="urow__version">
                <span className="mono truncate">{it.currentTag || shortDigest(it.currentDigest)}</span>
                {it.available && (
                  <>
                    <ArrowRight size={14} className="faint" aria-label={t('upd.to')} />
                    <span className="mono truncate" style={{ color: 'var(--text)' }}>
                      {it.available.change === 'digest' ? `${it.available.tag} · ${shortDigest(it.available.digest)}` : it.available.tag}
                    </span>
                  </>
                )}
              </div>
              <div className="urow__badges">
                {it.available && <ChangeBadge change={it.available.change} />}
                {it.assessment && it.available && <RiskBadge a={it.assessment} />}
                {it.state === 'pinned' ? (
                  <span className="badge">
                    <Lock size={12} /> {t('upd.pinned')}
                  </span>
                ) : (
                  <SourceBadge item={it} />
                )}
              </div>
              <div className="urow__action">{primary(it)}</div>
            </div>
          ))}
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
    <Link to="/updates" className="back-link">
      <ArrowLeft /> {t('nav.updates')}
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
    <div className="page" style={{ maxWidth: 1080 }}>
      <PageHeader
        back={back}
        title={it.name}
        sub={
          <span className="row" style={{ flexWrap: 'wrap' }}>
            <StateBadge state={it.state} />
            <span className="mono faint truncate">{base}</span>
            {it.service && (
              <Link to={`/`} className="faint">
                {it.service.name}
              </Link>
            )}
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
              <button className="btn btn--primary" onClick={() => apply(it)} {...lock}>
                <ArrowUpCircle /> {it.state === 'awaiting_approval' ? t('upd.approveApply') : t('upd.applyNow')}
              </button>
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
                  {t('upd.availableTitle', { tag: it.available.tag })}
                </h2>
                <ChangeBadge change={it.available.change} />
                {it.assessment && <RiskBadge a={it.assessment} />}
                <span className="spacer" />
                <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
                  {t('upd.published', { when: fmt.rel(it.available.created) })}
                </span>
              </div>
              <div className="panel__body stack">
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
                {can('update') && it.state !== 'in_progress' && (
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
            <div className="panel">
              {it.history.length === 0 ? (
                <EmptyState icon={<History />} title={t('upd.noHistoryTitle')} body={t('upd.noHistoryBody')} />
              ) : (
                <ul className="events">
                  {it.history.map((r) => (
                    <li key={r.id} style={{ gridTemplateColumns: 'auto minmax(0,1fr) auto' }}>
                      <RunStateBadge state={r.state} superseded={r.superseded} />
                      <div style={{ minWidth: 0 }}>
                        <Link to={`/updates/runs/${r.id}`} style={{ color: 'var(--text)' }}>
                          <span className="mono">{r.from.tag}</span> → <span className="mono">{r.to.tag}</span>
                        </Link>
                        <div className="faint">
                          {r.actor.replace(/^key:/, '')} · {fmt.dateTime(r.startedAt)}
                        </div>
                      </div>
                      {can('update') && r.state === 'succeeded' ? (
                        <button className="btn btn--sm btn--ghost" onClick={() => revert(r)} {...lock}>
                          <RotateCcw /> {t('upd.revertTo', { tag: r.from.tag })}
                        </button>
                      ) : (
                        <span />
                      )}
                    </li>
                  ))}
                </ul>
              )}
            </div>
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
                        {it.repo.path.split('/').map((seg, i) => (
                          <span key={i}>
                            {i > 0 && <wbr />}
                            {i > 0 && '/'}
                            {seg}
                          </span>
                        ))}
                      </div>
                    </>
                  ) : it.compose ? (
                    <div className="mono faint">{it.compose.path}</div>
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

function UpdateExplain({ it }: { it: UpdateItem }) {
  const line = useStateLine()
  const status = STATE_DOT[it.state]
  if (it.state === 'up_to_date' || it.state === 'pinned') return null
  return (
    <div className="explain" data-status={status === 'down' ? 'down' : status === 'degraded' ? 'degraded' : undefined}>
      <AlertTriangle />
      <div>{line(it)}</div>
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
            <dt>{t('upd.minAge')}</dt>
            <dd>{t('upd.days', { n: s.minAgeDays })}</dd>
            <dt>{t('upd.verify')}</dt>
            <dd>{fmt.dur((it.verifySeconds || verifyDefault) * 1000)}</dd>
          </dl>
          <p className="faint" style={{ fontSize: 'var(--text-sm)' }}>
            {t(`upd.stratSource.${s.source}` as Key)}
            {s.reason ? `: ${s.reason}` : ''}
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
    <Link to={r ? `/updates/${encodeURIComponent(r.containerId)}` : '/updates'} className="back-link">
      <ArrowLeft /> {r?.name ?? t('nav.updates')}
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
    <div className="page" style={{ maxWidth: 960 }}>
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
              · {t(r.mode === 'inplace' ? 'upd.source.inplace' : (`upd.mode.${r.mode}` as Key))} · {r.actor.replace(/^key:/, '')}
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
              <GitCommitHorizontal /> {t('upd.commit')} <span className="mono">{r.commit.sha.slice(0, 8)}</span>
            </a>
          )}
          {r.pr && (
            <a className="btn btn--sm" href={r.pr.url} target="_blank" rel="noopener noreferrer">
              <GitPullRequest /> PR #{r.pr.number} <span className="faint">· {r.pr.state}</span>
            </a>
          )}
          {r.revertCommit && (
            <a className="btn btn--sm" href={r.revertCommit.url} target="_blank" rel="noopener noreferrer">
              <RotateCcw /> {t('upd.revertCommit')} <span className="mono">{r.revertCommit.sha.slice(0, 8)}</span>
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
                  <span className="badge">{t(`step.${s.status}` as Key)}</span>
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
                <Link to={`/updates/runs/${fix.prRunId}`} className="btn btn--sm">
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

// ---------- Home widget ----------

export function UpdatesWidgetView() {
  const { t } = useI18n()
  const { data, error, reload } = useQuery<UpdatesWidget>('/widgets/updates', 60000)
  if (data && data.available + data.awaiting + data.inProgress === 0 && data.items.length === 0) return null
  return (
    <section className="panel" aria-labelledby="w-updates">
      <div className="panel__header">
        <h2 className="panel__title" id="w-updates">
          <Link to="/updates">{t('nav.updates')}</Link>
        </h2>
      </div>
      <div className="panel__body">
        {error ? (
          <ErrorState error={error} onRetry={reload} />
        ) : !data ? (
          <Skeleton h={80} r={10} />
        ) : (
          <>
            <div className="stat-grid">
              <Link to="/updates?f=available" className="stat">
                <span className="stat__label">{t('upd.w.available')}</span>
                <span className="stat__value">{data.available}</span>
              </Link>
              <Link to="/updates?f=awaiting_approval" className="stat">
                <span className="stat__label">{t('upd.w.awaiting')}</span>
                <span className="stat__value">{data.awaiting}</span>
              </Link>
              <Link to="/updates?f=in_progress" className="stat">
                <span className="stat__label">{t('upd.w.inProgress')}</span>
                <span className="stat__value">{data.inProgress}</span>
              </Link>
            </div>
            {data.items.length > 0 && (
              <ul className="wlist">
                {data.items.slice(0, 5).map((it) => (
                  <li key={it.containerId}>
                    <Link to={`/updates/${encodeURIComponent(it.containerId)}`}>
                      <span className="truncate">{it.name}</span>
                      <span className="mono faint truncate">{it.available?.tag}</span>
                      {it.available && <ChangeBadge change={it.available.change} />}
                    </Link>
                  </li>
                ))}
              </ul>
            )}
          </>
        )}
      </div>
    </section>
  )
}

// ---------- Settings → Actualizaciones ----------

const DAYS = [1, 2, 3, 4, 5, 6, 7]

export function UpdatesSettingsSection() {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const { isAdmin } = useSession()
  const q = useQuery<UpdateSettings>('/settings/updates')
  const [d, setD] = useState<UpdateSettings | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  useEffect(() => {
    if (q.data && !d) setD(q.data)
  }, [q.data, d])
  if (!isAdmin) return <Forbidden />
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (!d)
    return (
      <div className="panel">
        <div className="panel__body stack">
          <Skeleton w="30%" />
          <Skeleton h={80} />
        </div>
      </div>
    )

  const save = async (e?: FormEvent) => {
    e?.preventDefault()
    const badWin = d.windows.find((w) => !/^\d{2}:\d{2}$/.test(w.from) || !/^\d{2}:\d{2}$/.test(w.to) || w.days.length === 0)
    if (badWin) return setErr(t('updset.err.window'))
    if (d.git.url && !/^https?:\/\//.test(d.git.url)) return setErr(t('form.invalidUrl'))
    setErr('')
    setBusy(true)
    try {
      const next = await api.put<UpdateSettings>('/settings/updates', d)
      setQueryData('/settings/updates', next)
      setD(next)
      invalidate('/updates')
      invalidate('/outbound')
      toast({ text: t('settings.saved'), undo: { action: 'settings.updates', target: 'updates' } })
    } catch (er) {
      setErr(er instanceof ApiError && er.message !== er.code ? er.message : t('error.generic.title'))
    } finally {
      setBusy(false)
    }
  }
  const setRepo = (i: number, patch: Partial<UpdateSettings['git']['repos'][number]>) =>
    setD({ ...d, git: { ...d.git, repos: d.git.repos.map((r, k) => (k === i ? { ...r, ...patch } : r)) } })
  const setReg = (i: number, patch: Partial<UpdateSettings['registries'][number]>) =>
    setD({ ...d, registries: d.registries.map((r, k) => (k === i ? { ...r, ...patch } : r)) })
  const setWin = (i: number, patch: Partial<UpdateSettings['windows'][number]>) =>
    setD({ ...d, windows: d.windows.map((w, k) => (k === i ? { ...w, ...patch } : w)) })

  return (
    <form onSubmit={save} noValidate>
      <section className="section">
        <h2>{t('settings.updates')}</h2>
        <p>{t('updset.intro')}</p>
        <div className="panel">
          <div className="setting-row">
            <div className="setting-row__text">
              <strong>{t('updset.enabled')}</strong>
              <span>{t('updset.enabledHint')}</span>
            </div>
            <Switch checked={d.enabled} onChange={(v) => setD({ ...d, enabled: v })} label={t('updset.enabled')} />
          </div>
          <div className="panel__body form-grid" style={{ borderTop: '1px solid var(--line)' }}>
            <Field label={t('updset.every')} hint={t('updset.everyHint')}>
              {(fid, h) => <input id={fid} aria-describedby={h} type="number" min={30} className="input num" value={d.checkEveryMinutes} onChange={(e) => setD({ ...d, checkEveryMinutes: Number(e.target.value) })} />}
            </Field>
            <Field label={t('upd.minAge')} hint={t('upd.minAgeHint')}>
              {(fid, h) => <input id={fid} aria-describedby={h} type="number" min={0} max={60} className="input num" value={d.minAgeDays} onChange={(e) => setD({ ...d, minAgeDays: Number(e.target.value) })} />}
            </Field>
            <Field label={t('upd.verify')} hint={t('updset.verifyHint')}>
              {(fid, h) => <input id={fid} aria-describedby={h} type="number" min={60} className="input num" value={d.verifySeconds} onChange={(e) => setD({ ...d, verifySeconds: Number(e.target.value) })} />}
            </Field>
            <Field label={t('updset.deploy')} hint={t('updset.deployHint')}>
              {(fid, h) => <input id={fid} aria-describedby={h} type="number" min={60} className="input num" value={d.deployTimeoutSeconds} onChange={(e) => setD({ ...d, deployTimeoutSeconds: Number(e.target.value) })} />}
            </Field>
          </div>
        </div>
      </section>

      <section className="section">
        <h2>{t('updset.windows')}</h2>
        <p>{t('updset.windowsIntro')}</p>
        <div className="panel">
          {d.windows.map((w, i) => (
            <div className="setting-row" key={i} style={{ flexWrap: 'wrap' }}>
              <div className="day-picker" role="group" aria-label={t('updset.days')}>
                {DAYS.map((day) => (
                  <button
                    type="button"
                    key={day}
                    aria-pressed={w.days.includes(day)}
                    onClick={() => setWin(i, { days: w.days.includes(day) ? w.days.filter((x) => x !== day) : [...w.days, day].sort() })}
                  >
                    {t(`updset.day.${day}` as Key)}
                  </button>
                ))}
              </div>
              <label className="row">
                <span className="faint">{t('updset.from')}</span>
                <input type="time" className="input num" style={{ width: 110 }} value={w.from} onChange={(e) => setWin(i, { from: e.target.value })} />
              </label>
              <label className="row">
                <span className="faint">{t('updset.to')}</span>
                <input type="time" className="input num" style={{ width: 110 }} value={w.to} onChange={(e) => setWin(i, { to: e.target.value })} />
              </label>
              <button type="button" className="icon-btn" aria-label={t('updset.removeWindow')} onClick={() => setD({ ...d, windows: d.windows.filter((_, k) => k !== i) })}>
                <Trash2 />
              </button>
            </div>
          ))}
          {d.windows.length === 0 && <p className="panel__body muted">{t('updset.noWindows')}</p>}
          <div className="panel__foot">
            <button type="button" className="btn btn--sm" onClick={() => setD({ ...d, windows: [...d.windows, { days: [1, 2, 3, 4, 5, 6, 7], from: '03:00', to: '06:00' }] })}>
              <Plus /> {t('updset.addWindow')}
            </button>
          </div>
        </div>
      </section>

      <section className="section">
        <h2>{t('updset.git')}</h2>
        <p>{t('updset.gitIntro')}</p>
        <div className="panel">
          <div className="panel__body stack">
            <div className="field">
              <span className="field__label" id="mode-label">
                {t('updset.mode')}
              </span>
              <div className="mode-options" role="radiogroup" aria-labelledby="mode-label">
                {(['commit', 'pr', 'pr_automerge'] as UpdateMode[]).map((m) => (
                  <label key={m} className="mode-option" data-checked={d.defaultMode === m || undefined}>
                    <input type="radio" name="mode" checked={d.defaultMode === m} onChange={() => setD({ ...d, defaultMode: m })} />
                    <span>
                      <strong>{t(`upd.mode.${m}` as Key)}</strong>
                      <span className="field__hint" style={{ display: 'block' }}>
                        {t(`updset.modeHint.${m}` as Key)}
                      </span>
                    </span>
                  </label>
                ))}
              </div>
            </div>
            <div className="form-grid">
              <Field label={t('updset.provider')}>
                {(fid) => (
                  <select id={fid} className="select" value={d.git.provider} onChange={(e) => setD({ ...d, git: { ...d.git, provider: e.target.value as GitProvider, url: '', token: undefined } })}>
                    <option value="gitea">{t('updset.provider.gitea')}</option>
                    <option value="github">{t('updset.provider.github')}</option>
                  </select>
                )}
              </Field>
              <Field label={t('updset.gitUrl')} hint={d.git.provider === 'github' ? t('updset.gitUrlGithubHint') : undefined}>
                {(fid) => <input id={fid} className="input mono" placeholder={d.git.provider === 'github' ? 'https://api.github.com' : 'https://git.home.arpa'} value={d.git.url} onChange={(e) => setD({ ...d, git: { ...d.git, url: e.target.value } })} />}
              </Field>
              <Field label={t('updset.gitToken')} hint={d.git.hasToken ? t('notif.tokenSaved') : t('updset.gitTokenHint')}>
                {(fid, h) => (
                  <input id={fid} aria-describedby={h} type="password" autoComplete="off" className="input mono" placeholder={d.git.hasToken ? '••••••••' : ''} value={d.git.token ?? ''} onChange={(e) => setD({ ...d, git: { ...d.git, token: e.target.value } })} />
                )}
              </Field>
            </div>
          </div>
          <div className="table-wrap" style={{ borderTop: '1px solid var(--line)' }}>
            <table className="table">
              <thead>
                <tr>
                  <th>{t('updset.repo')}</th>
                  <th>{t('updset.branch')}</th>
                  <th>{t('updset.hostPath')}</th>
                  <th>{t('updset.repoPath')}</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {d.git.repos.map((r, i) => (
                  <tr key={i}>
                    <td>
                      <input className="input mono" aria-label={t('updset.repo')} placeholder="alex/homelab" value={r.repo} onChange={(e) => setRepo(i, { repo: e.target.value })} />
                    </td>
                    <td>
                      <input className="input mono" aria-label={t('updset.branch')} style={{ width: 100 }} value={r.branch} onChange={(e) => setRepo(i, { branch: e.target.value })} />
                    </td>
                    <td>
                      <input className="input mono" aria-label={t('updset.hostPath')} placeholder="/srv/stacks" value={r.hostPath} onChange={(e) => setRepo(i, { hostPath: e.target.value })} />
                    </td>
                    <td>
                      <input className="input mono" aria-label={t('updset.repoPath')} placeholder="stacks" value={r.repoPath} onChange={(e) => setRepo(i, { repoPath: e.target.value })} />
                    </td>
                    <td>
                      <button type="button" className="icon-btn" aria-label={t('updset.removeRepo')} onClick={() => setD({ ...d, git: { ...d.git, repos: d.git.repos.filter((_, k) => k !== i) } })}>
                        <Trash2 />
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <div className="panel__foot row">
            <span className="faint" style={{ flex: 1, fontSize: 'var(--text-sm)' }}>
              {t('updset.repoHint')}
            </span>
            <button type="button" className="btn btn--sm" onClick={() => setD({ ...d, git: { ...d.git, repos: [...d.git.repos, { repo: '', branch: 'main', hostPath: '', repoPath: '' }] } })}>
              <Plus /> {t('updset.addRepo')}
            </button>
          </div>
        </div>
      </section>

      <section className="section">
        <h2>{t('updset.registries')}</h2>
        <p>{t('updset.registriesIntro')}</p>
        <div className="panel">
          {d.registries.map((r, i) => (
            <div className="setting-row" key={i} style={{ flexWrap: 'wrap' }}>
              <input className="input mono" style={{ flex: '1 1 160px' }} aria-label={t('updset.regHost')} placeholder="ghcr.io" value={r.host} onChange={(e) => setReg(i, { host: e.target.value })} />
              <input className="input" style={{ flex: '1 1 140px' }} aria-label={t('updset.regUser')} placeholder={t('updset.regUser')} value={r.username} onChange={(e) => setReg(i, { username: e.target.value })} />
              <input
                className="input mono"
                type="password"
                autoComplete="off"
                style={{ flex: '1 1 160px' }}
                aria-label={t('updset.regPassword')}
                placeholder={r.hasPassword ? '••••••••' : t('updset.regPassword')}
                value={r.password ?? ''}
                onChange={(e) => setReg(i, { password: e.target.value })}
              />
              <button type="button" className="icon-btn" aria-label={t('updset.removeRegistry')} onClick={() => setD({ ...d, registries: d.registries.filter((_, k) => k !== i) })}>
                <Trash2 />
              </button>
            </div>
          ))}
          {d.registries.length === 0 && <p className="panel__body muted">{t('updset.noRegistries')}</p>}
          <div className="panel__foot">
            <button type="button" className="btn btn--sm" onClick={() => setD({ ...d, registries: [...d.registries, { host: '', username: '', hasPassword: false }] })}>
              <Plus /> {t('updset.addRegistry')}
            </button>
          </div>
        </div>
      </section>

      <section className="section">
        <h2>{t('updset.notes')}</h2>
        <div className="panel">
          <div className="setting-row">
            <div className="setting-row__text">
              <strong>{t('updset.github')}</strong>
              <span>{t('updset.githubHint')}</span>
            </div>
            <Switch checked={d.releaseNotes.github} onChange={(v) => setD({ ...d, releaseNotes: { ...d.releaseNotes, github: v } })} label={t('updset.github')} />
          </div>
          <div className="panel__body" style={{ borderTop: '1px solid var(--line)' }}>
            <Field label={t('updset.githubToken')} hint={d.releaseNotes.hasGithubToken ? t('notif.tokenSaved') : t('updset.githubTokenHint')}>
              {(fid, h) => (
                <input
                  id={fid}
                  aria-describedby={h}
                  type="password"
                  autoComplete="off"
                  className="input mono"
                  placeholder={d.releaseNotes.hasGithubToken ? '••••••••' : 'github_pat_…'}
                  value={d.releaseNotes.githubToken ?? ''}
                  onChange={(e) => setD({ ...d, releaseNotes: { ...d.releaseNotes, githubToken: e.target.value } })}
                />
              )}
            </Field>
          </div>
        </div>
      </section>

      <section className="section">
        <h2>{t('upd.source.inplace')}</h2>
        <div className="panel">
          <div className="setting-row">
            <div className="setting-row__text">
              <strong>{t('updset.inPlace')}</strong>
              <span>{t('updset.inPlaceHint')}</span>
            </div>
            <Switch checked={d.inPlace} onChange={(v) => setD({ ...d, inPlace: v })} label={t('updset.inPlace')} />
          </div>
          {d.inPlace && (
            <div className="panel__foot">
              <div className="callout" data-tone="error">
                <AlertTriangle />
                <span>{t('updset.inPlaceWarn')}</span>
              </div>
            </div>
          )}
        </div>
      </section>

      {err && (
        <div className="callout" data-tone="error" role="alert" style={{ marginBottom: 'var(--s-4)' }}>
          <AlertTriangle /> {err}
        </div>
      )}
      <div className="row" style={{ justifyContent: 'flex-end' }}>
        <button className="btn btn--primary" disabled={busy} aria-busy={busy}>
          {t('action.save')}
        </button>
      </div>
    </form>
  )
}
