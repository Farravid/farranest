import { ChevronRight, ExternalLink, History, Undo2 } from 'lucide-react'
import { Fragment, useEffect, useMemo, useState } from 'react'
import { ApiError, api } from '../api/client'
import { invalidate, onLiveEvent, useQuery } from '../api/store'
import type { AgentSummary, AuditEntry, PilotAction, Run, Status, UpdateRun, UpdateRunState } from '../api/types'
import { useFeedback } from '../components/feedback'
import { useDecisions } from '../components/Shell'
import { EmptyState, ErrorState, PageHeader, Skeleton, StatusDot } from '../components/ui'
import { useI18n, type Fmt, type Key, type T } from '../i18n'
import { actorName } from '../lib/actor'
import { cutAtLoadedEdge, mergeRows } from '../lib/feed'
import { Link } from '../lib/router'
import { useSession } from '../session'
import { STATE_TONE } from './Pilot'
import { RUN_STATUS, runBy } from './Runbooks'
import { Figs } from './Tasks'

// Automation › Activity: what Farranest did, merged from four lists the API already keeps:
// the pilot's actions (its rules and the agents' requests), the runbook runs, the update runs
// and the audit log (Farranest's own changes and the people's). Sign-ins stay in Settings › Audit log.

type Origin = 'rule' | 'agent' | 'runbook' | 'update' | 'farranest' | 'person'
const ORIGINS: Origin[] = ['rule', 'agent', 'runbook', 'update', 'farranest', 'person']

interface Item {
  key: string
  at: number
  origin: Origin
  title: string
  link: string | null
  by: string
  /** Empty for a change in the audit log: it has no outcome to mark. */
  status?: Status
  result: string
  action?: PilotAction
}

const UPDATE_STATUS: Record<UpdateRunState, Status> = {
  planned: 'pending',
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

const PAGE = 100
const DAY = 86_400_000

function startOfDay(t: number) {
  const d = new Date(t)
  d.setHours(0, 0, 0, 0)
  return d.getTime()
}

function dayLabel(t: T, fmt: Fmt, day: number) {
  const today = startOfDay(Date.now())
  if (day === today) return t('ax.today')
  if (day === startOfDay(today - DAY / 2)) return t('ax.yesterday')
  return `${fmt.weekday(day)} ${fmt.day(day)}`
}

/** When an action last moved: the time the server orders them by. */
const pilotAt = (a: PilotAction) => new Date(a.verifiedAt ?? a.appliedAt ?? a.createdAt).getTime()

function build(t: T, data: { pilot?: PilotAction[]; runs?: Run[]; updates?: UpdateRun[]; audit?: AuditEntry[]; agents?: AgentSummary[] }): Item[] {
  const names = Object.fromEntries((data.agents ?? []).map((a) => [a.id, a.title]))
  const out: Item[] = []
  for (const a of data.pilot ?? []) {
    // A proposal waiting for a person is a decision, not something done: it lives in Overview.
    if (a.state === 'awaiting') continue
    const agent = a.source.startsWith('agent:') ? a.source.slice('agent:'.length) : ''
    out.push({
      key: `p${a.id}`,
      at: pilotAt(a),
      origin: agent ? 'agent' : 'rule',
      title: a.title,
      link: a.link,
      by: agent ? (names[agent] ?? agent) : a.source === 'ai' ? t('pilot.source.ai') : t('pilot.source.rule'),
      status: (STATE_TONE[a.state] ?? 'up') as Status,
      result: t(`pilot.state.${a.state}` as Key),
      action: a,
    })
  }
  for (const r of data.runs ?? []) {
    out.push({
      key: `r${r.id}`,
      at: new Date(r.startedAt).getTime(),
      origin: 'runbook',
      title: r.incidentId != null ? `${r.runbookName} · ${t('runbook.forIncident', { id: r.incidentId })}` : r.runbookName,
      link: `/automation/activity/runs/${r.id}`,
      by: runBy(r, t),
      status: RUN_STATUS[r.status],
      result: (r.dryRun ? `${t('runbook.dry')} · ` : '') + t(r.status === 'succeeded' ? 'ax.res.succeeded' : (`run.${r.status}` as Key)),
    })
  }
  for (const u of data.updates ?? []) {
    out.push({
      key: `u${u.id}`,
      at: new Date(u.startedAt).getTime(),
      origin: 'update',
      title: t('ax.updateTitle', { name: u.name, from: u.from.tag, to: u.to.tag }),
      link: `/containers/runs/${u.id}`,
      by: actorName(u, t),
      status: UPDATE_STATUS[u.state] ?? 'unknown',
      result: t(u.state === 'succeeded' ? 'ax.res.succeeded' : u.state === 'reverted' ? 'ax.res.reverted' : (`upd.run.${u.state}` as Key)),
    })
  }
  for (const e of data.audit ?? []) {
    if (e.action.startsWith('auth.')) continue
    const system = e.actorKind === 'system'
    out.push({
      key: `a${e.id}`,
      at: new Date(e.at).getTime(),
      origin: system ? 'farranest' : 'person',
      title: e.summary,
      link: null,
      by: actorName(e, t),
      status: e.undoneAt ? 'paused' : undefined,
      result: e.undoneAt ? t('pilot.state.undone') : '',
    })
  }
  return out.sort((a, b) => b.at - a.at)
}

function ActionDetail({ a, cols }: { a: PilotAction; cols: number }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { confirm, toast } = useFeedback()
  const [busy, setBusy] = useState(false)
  const undo = async () => {
    if (!(await confirm({ title: t('pilot.undoTitle', { title: a.title }), body: t('pilot.undoBody'), action: t('pilot.undo') }))) return
    setBusy(true)
    try {
      await api.post<PilotAction>(`/pilot/actions/${a.id}/undo`)
      invalidate('/pilot')
      toast({ text: t('pilot.undoneToast', { title: a.title }) })
    } catch (e) {
      toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
    } finally {
      setBusy(false)
    }
  }
  return (
    <tr className="ax-detail">
      <td colSpan={cols}>
        {a.reason && (
          <p style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
            <span className="faint">{t('pilot.why')}: </span>
            {a.reason}
          </p>
        )}
        {(a.result || a.note) && <p className="muted">{[a.result, a.note].filter(Boolean).join(' · ')}</p>}
        {(a.link || (a.undoable && isAdmin)) && (
          <div className="row" style={{ gap: 'var(--s-2)', flexWrap: 'wrap' }}>
            {a.link && (
              <Link to={a.link} className="btn btn--sm btn--ghost">
                <ExternalLink /> {t('pilot.open')}
              </Link>
            )}
            {a.undoable && isAdmin && (
              <button className="btn btn--sm" onClick={undo} disabled={busy} aria-busy={busy}>
                <Undo2 /> {t('pilot.undo')}
              </button>
            )}
          </div>
        )}
      </td>
    </tr>
  )
}

function Row({ it, open, toggle }: { it: Item; open: boolean; toggle: () => void }) {
  const { t, fmt } = useI18n()
  const expandable = !!it.action && !!(it.action.reason || it.action.result || it.action.note || it.action.undoable)
  return (
    <tr data-status={it.status}>
      <td className="num ax-nowrap ax-when">
        <time dateTime={new Date(it.at).toISOString()} title={fmt.dateTime(it.at)}>
          {fmt.time(it.at)}
        </time>
      </td>
      <td className="ax-name">
        {it.status ? <StatusDot status={it.status} /> : <span className="ax-nodot" aria-hidden="true" />}
        {expandable ? (
          <button type="button" className="ax-expand truncate" aria-expanded={open} onClick={toggle}>
            <span className="truncate">{it.title}</span>
            <ChevronRight size={14} aria-hidden="true" />
          </button>
        ) : it.link ? (
          <Link to={it.link} className="truncate">
            {it.title}
          </Link>
        ) : (
          <span className="truncate">{it.title}</span>
        )}
      </td>
      <td className="muted ax-nowrap ax-hide-sm">
        {it.origin === 'person' && it.by ? (
          <span className="ax-origin">{it.by}</span>
        ) : (
          <>
            <span className="ax-origin">{t(`ax.o.${it.origin}` as Key)}</span>
            {it.by && it.by !== t(`ax.o.${it.origin}` as Key) && <span className="faint"> · {it.by}</span>}
          </>
        )}
      </td>
      <td className="ax-nowrap" data-tone={it.status === 'down' ? 'down' : it.status === 'degraded' ? 'degraded' : undefined}>
        {it.result}
      </td>
    </tr>
  )
}

interface Feed<T> {
  rows: T[] | undefined
  error: ReturnType<typeof useQuery>['error']
  reload: () => void
  /** The last page came back full, so there may be older rows. */
  more: boolean
  /** The time of the last (oldest) row loaded, 0 when none. */
  edge: number
  loadMore: () => Promise<void>
}

/**
 * One source of the feed: its newest page live, and older pages added with the
 * `before` cursor (the id of the last row seen), which stays put while new rows arrive.
 * `atOf` is the time the server orders that source by.
 */
function useFeed<T extends { id: number }>(path: string, atOf: (row: T) => number): Feed<T> {
  const first = useQuery<T[]>(`${path}?limit=${PAGE}`, 60_000)
  const [older, setOlder] = useState<T[]>([])
  const [lastFull, setLastFull] = useState<boolean | null>(null)
  const rows = useMemo(() => first.data && mergeRows(first.data, older), [first.data, older])
  const last = rows?.[rows.length - 1]
  const more = lastFull ?? (first.data?.length ?? 0) >= PAGE
  const loadMore = async () => {
    if (!last) return
    const page = await api.get<T[]>(`${path}?limit=${PAGE}&before=${last.id}`)
    setOlder((o) => [...o, ...page])
    setLastFull(page.length >= PAGE)
  }
  return { rows, error: first.error, reload: first.reload, more, edge: last ? atOf(last) : 0, loadMore }
}

export function ActivityPage() {
  const { t, fmt } = useI18n()
  const pilot = useFeed<PilotAction>('/pilot/actions', pilotAt)
  const runs = useFeed<Run>('/runbooks/runs', (r) => new Date(r.startedAt).getTime())
  const updates = useFeed<UpdateRun>('/updates/runs', (r) => new Date(r.startedAt).getTime())
  const audit = useFeed<AuditEntry>('/audit', (e) => new Date(e.at).getTime())
  const agents = useQuery<AgentSummary[]>('/agents')
  const [origin, setOrigin] = useState<Origin | 'all'>('all')
  const [limit, setLimit] = useState(PAGE)
  const [open, setOpen] = useState<string | null>(null)
  const [loading, setLoading] = useState(false)
  const { toast } = useFeedback()
  useEffect(() => onLiveEvent((type) => type === 'runbook' && runs.reload()), [runs.reload]) // eslint-disable-line react-hooks/exhaustive-deps

  const sources = [pilot, runs, updates, audit]
  const error = sources.find((q) => q.error)
  const ready = sources.every((q) => q.rows || q.error)
  const agentsData = agents.data
  const { items, hasMore } = useMemo(() => {
    const all = build(t, { pilot: pilot.rows, runs: runs.rows, updates: updates.rows, audit: audit.rows, agents: agentsData })
    // A source with older rows still to load has only shown its newest ones: past the
    // oldest of those, another source's rows would be missing, so the list stops there.
    const edges = [pilot, runs, updates, audit].filter((q) => q.more).map((q) => q.edge)
    return { items: cutAtLoadedEdge(all, edges), hasMore: [pilot, runs, updates, audit].some((q) => q.more) }
  }, [t, pilot.rows, runs.rows, updates.rows, audit.rows, pilot.more, runs.more, updates.more, audit.more, pilot.edge, runs.edge, updates.edge, audit.edge, agentsData])
  const loadMore = async () => {
    setLoading(true)
    try {
      await Promise.all([pilot, runs, updates, audit].filter((q) => q.more).map((q) => q.loadMore()))
      setLimit((l) => l + PAGE)
    } catch (e) {
      toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
    } finally {
      setLoading(false)
    }
  }
  const count = (o: Origin) => items.filter((i) => i.origin === o).length
  const shown = origin === 'all' ? items : items.filter((i) => i.origin === origin)
  const page = shown.slice(0, limit)
  const today = startOfDay(Date.now())
  const doneToday = items.filter((i) => i.at >= today && i.origin !== 'person').length
  const failedWeek = items.filter((i) => i.at >= Date.now() - 7 * DAY && i.status === 'down').length
  const awaiting = useDecisions()
  const days: [number, Item[]][] = []
  for (const it of page) {
    const d = startOfDay(it.at)
    if (days.length && days[days.length - 1][0] === d) days[days.length - 1][1].push(it)
    else days.push([d, [it]])
  }

  return (
    <div className="page">
      <PageHeader
        title={t('sub.automation.activity')}
        sub={
          ready ? (
            <Figs
              items={[
                <>
                  <strong className="num">{doneToday}</strong> {t('ax.fig.byItselfToday', { n: doneToday })}
                </>,
                failedWeek > 0 && (
                  <span data-tone="down">
                    <strong className="num">{failedWeek}</strong> {t('ax.fig.failedWeek', { n: failedWeek })}
                  </span>
                ),
                awaiting > 0 && (
                  <Link to="/">
                    <strong className="num">{awaiting}</strong> {t('ax.fig.awaiting', { n: awaiting })}
                  </Link>
                ),
              ]}
            />
          ) : (
            t('ax.activitySub')
          )
        }
      />
      <div className="toolbar">
        <div className="filter-tabs" role="group" aria-label={t('ax.filterBy')}>
          <button aria-pressed={origin === 'all'} onClick={() => (setOrigin('all'), setLimit(PAGE))}>
            {t('uptime.f.all')} <span className="count">{ready ? items.length : ''}</span>
          </button>
          {ORIGINS.filter((o) => count(o) > 0 || origin === o).map((o) => (
            <button key={o} aria-pressed={origin === o} onClick={() => (setOrigin(o), setLimit(PAGE))}>
              {t(`ax.f.${o}` as Key)} <span className="count">{count(o)}</span>
            </button>
          ))}
        </div>
      </div>
      {error?.error && <ErrorState error={error.error} onRetry={() => sources.forEach((q) => q.reload())} />}
      {!ready ? (
        <div className="stack" aria-busy="true">
          {Array.from({ length: 10 }, (_, i) => (
            <Skeleton key={i} h={24} />
          ))}
        </div>
      ) : shown.length === 0 ? (
        <div className="panel">
          <EmptyState icon={<History />} title={t('ax.emptyTitle')} body={t('ax.emptyBody')} />
        </div>
      ) : (
        <div className="table-wrap">
          <table className="table ax-table ax-activity-table">
            <thead>
              <tr>
                <th>{t('ax.col.when')}</th>
                <th>{t('ax.col.what')}</th>
                <th className="ax-hide-sm">{t('ax.col.who')}</th>
                <th>{t('ax.col.result')}</th>
              </tr>
            </thead>
            {days.map(([d, list]) => (
              <tbody key={d}>
                <tr className="table__group">
                  <td colSpan={4}>{dayLabel(t, fmt, d)}</td>
                </tr>
                {list.map((it) => (
                  <Fragment key={it.key}>
                    <Row it={it} open={open === it.key} toggle={() => setOpen(open === it.key ? null : it.key)} />
                    {open === it.key && it.action && <ActionDetail a={it.action} cols={4} />}
                  </Fragment>
                ))}
              </tbody>
            ))}
          </table>
          {(shown.length > page.length || hasMore) && (
            <div className="ax-more">
              <button className="btn btn--sm btn--ghost" disabled={loading} aria-busy={loading} onClick={shown.length > page.length ? () => setLimit(limit + PAGE) : loadMore}>
                {shown.length > page.length ? t('ax.more', { n: shown.length - page.length }) : t('ax.loadMore')}
              </button>
            </div>
          )}
        </div>
      )}
    </div>
  )
}
