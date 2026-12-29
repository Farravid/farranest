import { useMemo, useState, type FormEvent, type ReactNode } from 'react'
import { AlertTriangle, ArrowLeft, ArrowRightLeft, CalendarClock, Plus, Trash2 } from 'lucide-react'
import { act, api, ApiError } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { BackupPlan, BackupsView, Job, Machine, Repo, Task, TaskDef, TaskDetail, TaskKind, TaskVersion } from '../api/types'
import { useFeedback } from '../components/feedback'
import { DraftInput, EmptyState, ErrorState, Field, PageHeader, Segmented, Skeleton, StatusDot, Switch } from '../components/ui'
import { useI18n, type Fmt, type Key, type T } from '../i18n'
import { parseList } from '../lib/lists'
import { Link, navigate } from '../lib/router'
import { jobPath } from '../lib/routes'
import { scheduleDays } from '../lib/scheduleDays'
import { useReadOnly, useSession } from '../session'
import { ADOPT_KEY, BackupsErrors, BackupsFoot, jobTitle, periodLabel, RunStrip } from './Backups'

const DAYS: Record<string, Key> = { mon: 'tk.day.mon', tue: 'tk.day.tue', wed: 'tk.day.wed', thu: 'tk.day.thu', fri: 'tk.day.fri', sat: 'tk.day.sat', sun: 'tk.day.sun' }

/**
 * A schedule as a person says it: «every 5m» → «every 5 min», «Sun 05:10» →
 * «Sundays at 05:10», «boot» → «at boot». Anything else stays as written.
 */
export function scheduleLabel(t: T, fmt: Fmt, s?: string) {
  if (!s) return ''
  if (s.trim() === 'boot') return t('tk.boot')
  if (s.trim() === 'manual') return t('tk.byHand')
  if (s.startsWith('path ')) return t('tk.path', { dir: s.slice(5).trim() })
  const iv =/^(every|after) (\d+)(ms|s|min|m|h|d)$/.exec(s.trim())
  if (iv) {
    const ms = Number(iv[2]) * { ms: 1, s: 1e3, min: 6e4, m: 6e4, h: 36e5, d: 864e5 }[iv[3] as 'ms']
    return t(iv[1] === 'every' ? 'tk.every' : 'tk.after', { d: fmt.dur(ms) })
  }
  const step = /^(?:\*-\*-\*\s+)?\*:0{0,2}\/(\d+)(?::00)?$/.exec(s.trim())
  if (step) return t('tk.every', { d: fmt.dur(Number(step[1]) * 6e4) })
  const cal = /^(?:([A-Za-z]{3}(?:[,.]+[A-Za-z]{3})*)\s+)?(?:\*-\*-\*\s+)?(\d{1,2}):(\d{2})(?::00)?$/.exec(s.trim())
  if (cal) {
    const time = `${cal[2].padStart(2, '0')}:${cal[3]}`
    if (!cal[1]) return t('tk.daily', { time })
    const days = scheduleDays(cal[1])
    if (days) return t('tk.weekly', { days: days.map((d) => t(DAYS[d])).join(', '), time })
  }
  return s
}

/** A job's schedule in words. The copies of a plan have none of their own: its backup starts them. */
export function jobSchedule(t: T, fmt: Fmt, j: Job) {
  return j.places?.some((p) => !p.primary && p.jobId === j.id) ? t('bk.afterMain') : scheduleLabel(t, fmt, j.schedule)
}

type Kind = 'all' | 'backup' | 'update' | 'task'
type Origin = 'all' | 'farranest' | 'proxmox' | 'manual'
const KINDS: Kind[] = ['all', 'backup', 'update', 'task']
const ORIGINS: Origin[] = ['all', 'farranest', 'proxmox', 'manual']

// Who keeps the job: Farranest (its task), Proxmox/PBS (their own jobs, edited there) or a person by hand.
const origin = (j: Job): Exclude<Origin, 'all'> => (j.task ? 'farranest' : j.source === 'pve' || j.source === 'pbs' ? 'proxmox' : 'manual')
const KIND_KEY: Record<Job['kind'], Key> = { backup: 'tk.k.backup', update: 'tk.k.update', task: 'tk.k.task' }
const ORIGIN_KEY: Record<Exclude<Origin, 'all'>, Key> = { farranest: 'ax.origin.farranest', proxmox: 'ax.origin.proxmox', manual: 'ax.origin.manual' }

/** The page's figures, as one line under the title: «6 tasks · 1 failing · 14 runs in 24 h». */
export function Figs({ items }: { items: (ReactNode | false | null | undefined)[] }) {
  return (
    <span className="figs">
      {items.filter(Boolean).map((x, i) => (
        <span key={i}>{x}</span>
      ))}
    </span>
  )
}

function lastCell(t: T, fmt: Fmt, j: Job) {
  const last = j.last
  if (!last) return <span className="faint">{t('bk.neverRan')}</span>
  if (last.result === 'running') return t('bk.runningNow')
  return (
    <>
      {fmt.rel(last.start)}
      {last.result !== 'ok' && (
        <span data-tone={last.result === 'failed' ? 'down' : 'degraded'}> · {t(`bk.result.${last.result}` as Key)}</span>
      )}
    </>
  )
}

function JobTr({ j, showKind }: { j: Job; showKind: boolean }) {
  const { t, fmt } = useI18n()
  const problem = (j.status === 'down' || j.status === 'degraded') && j.message
  return (
    <tr data-status={j.status}>
      <td className="ax-name">
        <StatusDot status={j.status} />
        <Link to={jobPath(j)} className="truncate">
          {jobTitle(j)}
        </Link>
        {problem && (
          <span className="ax-reason truncate" data-tone={j.status} title={j.message}>
            {j.message}
          </span>
        )}
      </td>
      {showKind && <td className="muted ax-hide-sm">{t(KIND_KEY[j.kind])}</td>}
      <td className="muted ax-hide-sm">{t(ORIGIN_KEY[origin(j)])}</td>
      <td className="ax-hide-sm">{jobSchedule(t, fmt, j) || (j.periodSec ? periodLabel(t, fmt, j.periodSec) : '—')}</td>
      <td className="ax-nowrap">{lastCell(t, fmt, j)}</td>
      <td className="ax-nowrap ax-hide-sm">{j.next ? fmt.rel(j.next) : '—'}</td>
      <td className="ax-strip ax-hide-sm">
        <RunStrip runs={j.runs} periodSec={j.periodSec} days={14} />
      </td>
    </tr>
  )
}

/** A Farranest task the agent hasn't reported yet (just created, or refused). */
function PendingTr({ tk, showKind }: { tk: Task; showKind: boolean }) {
  const { t, fmt } = useI18n()
  const st = tk.applyError ? 'down' : 'pending'
  return (
    <tr data-status={st}>
      <td className="ax-name">
        <StatusDot status={st} />
        <Link to={`/automation/tasks/${tk.id}/edit`} className="truncate">
          {tk.title}
        </Link>
        <span className="ax-reason truncate" data-tone={tk.applyError ? 'down' : undefined}>
          {tk.applyError ? t('tk.refused', { e: tk.applyError }) : t('ax.notApplied')}
        </span>
      </td>
      {showKind && <td className="muted ax-hide-sm">{t(KIND_KEY[tk.kind])}</td>}
      <td className="muted ax-hide-sm">{t('ax.origin.farranest')}</td>
      <td className="ax-hide-sm">{scheduleLabel(t, fmt, tk.schedule)}</td>
      <td className="faint">—</td>
      <td className="faint ax-hide-sm">—</td>
      <td className="ax-hide-sm" />
    </tr>
  )
}

function TasksFigures({ jobs, backups }: { jobs: Job[]; backups: boolean }) {
  const { t, fmt } = useI18n()
  const view = useQuery<BackupsView>(backups ? '/backups' : null)
  const now = Date.now()
  const bad = jobs.filter((j) => j.status === 'down' || j.status === 'degraded').length
  const day = jobs.flatMap((j) => j.runs).filter((r) => r.start >= now - 86_400_000 && r.result !== 'running')
  const failed = day.filter((r) => r.result === 'failed').length
  const added = jobs.flatMap((j) => j.runs).filter((r) => r.start >= now - 7 * 86_400_000).reduce((a, r) => a + (r.restic?.addedBytes ?? 0), 0)
  const store = view.data?.stores[0]
  return (
    <Figs
      items={[
        <>
          <strong className="num">{jobs.length}</strong> {t(backups ? 'ax.fig.backups' : 'ax.fig.tasks', { n: jobs.length })}
        </>,
        bad > 0 ? (
          <span data-tone="down">
            <strong className="num">{bad}</strong> {t('ax.fig.failing', { n: bad })}
          </span>
        ) : (
          jobs.length > 0 && t('ax.fig.allOk')
        ),
        failed > 0 && (
          <span data-tone="down">
            <strong className="num">{failed}</strong> {t('ax.fig.runsFailed24', { n: failed })}
          </span>
        ),
        backups && added > 0 && (
          <>
            <strong className="num">{fmt.bytes(added)}</strong> {t('ax.fig.added7d')}
          </>
        ),
        backups && store && <StoreFigure name={store.name} pct={(store.usedBytes / Math.max(1, store.totalBytes)) * 100} />,
      ]}
    />
  )
}

/** «PBS “store” 91 % full», in the colour of the meter on the Backups page (80 % degraded, 90 % down). */
function StoreFigure({ name, pct }: { name: string; pct: number }) {
  const { t, fmt } = useI18n()
  const [before, after] = t('ax.fig.store', { name, pct: '\u0000' }).split('\u0000')
  return (
    <span data-tone={pct >= 90 ? 'down' : pct >= 80 ? 'degraded' : undefined}>
      {before}
      <strong className="num">{fmt.pct(pct, 0)}</strong>
      {after}
    </span>
  )
}

export function TasksPage({ filter: initial }: { filter?: string | null }) {
  const { t } = useI18n()
  const { can } = useSession()
  const jobs = useQuery<Job[]>('/jobs')
  const tasks = useQuery<Task[]>('/tasks')
  const backups = initial === 'backup'
  const [kind, setKind] = useState<Kind>(backups ? 'backup' : KINDS.includes(initial as Kind) ? (initial as Kind) : 'all')
  const [org, setOrg] = useState<Origin>(ORIGINS.includes(initial as Origin) ? (initial as Origin) : 'all')
  const ofKind = (j: { kind: Job['kind'] }) => kind === 'all' || j.kind === kind
  const ofOrigin = (j: Job) => org === 'all' || origin(j) === org
  const all = jobs.data ?? []
  const groups = useMemo(() => {
    const g = new Map<string, { machineId: number; jobs: Job[]; pending: Task[] }>()
    const add = (name: string, machineId: number) => g.get(name) ?? (g.set(name, { machineId, jobs: [], pending: [] }), g.get(name)!)
    for (const j of all) if (ofKind(j) && ofOrigin(j)) add(j.machineName, j.machineId).jobs.push(j)
    if (org === 'all' || org === 'farranest') for (const tk of tasks.data ?? []) if (!tk.jobId && ofKind(tk)) add(tk.machineName, tk.machineId).pending.push(tk)
    return [...g.entries()].sort((a, b) => a[0].localeCompare(b[0]))
  }, [jobs.data, tasks.data, kind, org]) // eslint-disable-line react-hooks/exhaustive-deps
  const kindCount = (k: Kind) => all.filter((j) => (k === 'all' || j.kind === k) && ofOrigin(j)).length
  const showKind = kind === 'all'
  const cols = showKind ? 7 : 6
  return (
    <div className="page">
      <PageHeader
        title={backups ? t('nav.backups') : t('nav.tasks')}
        sub={jobs.data ? <TasksFigures jobs={all.filter(ofKind)} backups={backups} /> : t(backups ? 'ax.backupsSub' : 'ax.tasksSub')}
        actions={
          can('admin') && (
            <>
              {backups && (
                <Link to="/automation/backups/repos/new" className="btn">
                  <Plus /> {t('rp.add')}
                </Link>
              )}
              <Link to={backups ? '/automation/backups/new' : '/automation/tasks/new'} className="btn btn--primary">
                <Plus /> {backups ? t('pl.new') : t('tk.new')}
              </Link>
            </>
          )
        }
      />
      <div className="toolbar">
        {!backups && (
          <div className="filter-tabs" role="group" aria-label={t('ax.filterKind')}>
            {KINDS.map((k) => (
              <button key={k} aria-pressed={kind === k} onClick={() => setKind(k)}>
                {t(k === 'all' ? 'tk.f.all' : (`tk.f.${k}` as Key))} <span className="count">{jobs.data ? kindCount(k) : ''}</span>
              </button>
            ))}
          </div>
        )}
        <div className="toolbar__end">
          <Segmented<Origin>
            label={t('ax.filterOrigin')}
            value={org}
            onChange={setOrg}
            options={ORIGINS.map((o) => ({ value: o, label: t(o === 'all' ? 'ax.origin.any' : ORIGIN_KEY[o]) }))}
          />
        </div>
      </div>
      {backups && <BackupsErrors />}
      {(tasks.data ?? []).filter((tk) => tk.createsRepo && ofKind(tk)).map((tk) => (
        <div key={tk.id} className="explain" data-status="down">
          <AlertTriangle />
          <div>
            <Link to={`/automation/tasks/${tk.id}/edit`}>{tk.title}</Link> ({tk.machineName}): {t('tk.createsRepo')}
          </div>
        </div>
      ))}
      {jobs.error ? (
        <ErrorState error={jobs.error} onRetry={jobs.reload} />
      ) : !jobs.data ? (
        <div className="stack" aria-busy="true">
          {[0, 1, 2, 3, 4, 5, 6, 7].map((i) => (
            <Skeleton key={i} h={24} />
          ))}
        </div>
      ) : groups.length === 0 ? (
        <div className="panel">
          <EmptyState
            icon={<CalendarClock />}
            title={t(kind === 'all' && org === 'all' ? 'tk.emptyTitle' : 'ax.emptyFiltered')}
            body={kind === 'all' && org === 'all' ? t('tk.emptyBody') : ''}
          />
        </div>
      ) : (
        <div className="table-wrap">
          <table className="table ax-table">
            <thead>
              <tr>
                <th>{t(backups ? 'ax.col.backup' : 'ax.col.task')}</th>
                {showKind && <th className="ax-hide-sm">{t('tk.kind')}</th>}
                <th className="ax-hide-sm">{t('ax.col.keptBy')}</th>
                <th className="ax-hide-sm">{t('tk.schedule')}</th>
                <th>{t('ax.col.last')}</th>
                <th className="ax-hide-sm">{t('tk.next')}</th>
                <th className="ax-hide-sm">{t('ax.col.days14')}</th>
              </tr>
            </thead>
            {groups.map(([name, g]) => (
              <tbody key={name}>
                <tr className="table__group">
                  <td colSpan={cols}>
                    <Link to={`/infrastructure/machines/${g.machineId}`}>{name}</Link>
                  </td>
                </tr>
                {g.pending.map((tk) => (
                  <PendingTr key={`p${tk.id}`} tk={tk} showKind={showKind} />
                ))}
                {g.jobs.map((j) => (
                  <JobTr key={j.id} j={j} showKind={showKind} />
                ))}
              </tbody>
            ))}
          </table>
        </div>
      )}
      {backups && <BackupsFoot />}
    </div>
  )
}

// ---------- editor ----------

type Mode = 'calendar' | 'every' | 'after' | 'boot' | 'path' | 'manual'

function splitSchedule(s: string): { mode: Mode; value: string } {
  if (s === 'boot' || s === 'manual') return { mode: s, value: '' }
  const m = /^(every|after|path) (.*)$/.exec(s)
  return m ? { mode: m[1] as Mode, value: m[2] } : { mode: 'calendar', value: s }
}

const MODE_DEFAULT: Record<Mode, string> = { calendar: '*-*-* 03:00:00', every: '30min', after: '30min', boot: '', path: '', manual: '' }

const EMPTY: TaskDef = { name: '', title: '', kind: 'task', schedule: '*-*-* 03:00:00', persistent: true, enabled: true, timeout: '', requires: [], script: '#!/bin/bash\nset -euo pipefail\n\n' }

const DAY_KEYS: Key[] = ['tk.day.mon', 'tk.day.tue', 'tk.day.wed', 'tk.day.thu', 'tk.day.fri', 'tk.day.sat', 'tk.day.sun']

function newPlan(repos: Repo[], machineId: number, name: string): BackupPlan {
  return { repo: repos.find((r) => r.machineId === machineId)?.id ?? 0, tag: name, paths: [], keep: { daily: 7, weekly: 4, monthly: 12 }, readDataOn: 0 }
}

/** A plan list in a textarea: one per line (empty lines stay while typing, go on save). */
const lines = (l?: string[]) => (l ?? []).join('\n')
const unlines = (s: string) => s.split('\n')
/** A plan's script and those of its copies to other repositories. */
const allScripts = (d: TaskDef) => [d.script, ...(d.plan?.copyTo ?? []).map((c) => c.script ?? '')].join('\n')
const clean = (l?: string[]) => (l ?? []).map((x) => x.trim()).filter(Boolean)
const cleanPlan = (p?: BackupPlan | null): BackupPlan | null =>
  p ? { ...p, copyTo: p.copyTo?.length ? p.copyTo.map(({ repo }) => ({ repo })) : undefined, paths: clean(p.paths), exclude: clean(p.exclude), sqlite: clean(p.sqlite), required: clean(p.required), waitLock: p.waitLock?.trim() || undefined, before: p.before?.trim() || undefined } : null

function PlanFields({ part, plan, set, repos, machineId, readOnly }: { part: 'what' | 'where' | 'advanced'; plan: BackupPlan; set: (p: BackupPlan) => void; repos: Repo[]; machineId: number; readOnly: boolean }) {
  const { t } = useI18n()
  const mine = repos.filter((r) => r.machineId === machineId)
  const others = mine.filter((r) => r.id !== plan.repo)
  const copies = plan.copyTo ?? []
  const up = (p: Partial<BackupPlan>) => set({ ...plan, ...p })
  const list = (k: 'paths' | 'exclude' | 'sqlite' | 'required', label: Key, hint: Key, rows: number, placeholder: string) => (
    <Field label={t(label)} hint={t(hint)}>
      {(fid, d) => (
        <textarea
          id={fid}
          aria-describedby={d}
          className="textarea mono plist"
          rows={rows}
          value={lines(plan[k])}
          placeholder={placeholder}
          onChange={(e) => up({ [k]: unlines(e.target.value) })}
          spellCheck={false}
          readOnly={readOnly}
          required={k === 'paths'}
        />
      )}
    </Field>
  )
  const keep = (k: 'daily' | 'weekly' | 'monthly' | 'yearly') => (
    <label className="pkeep">
      <input
        type="number"
        className="input num"
        min={0}
        max={1000}
        value={plan.keep[k] ?? 0}
        onChange={(e) => up({ keep: { ...plan.keep, [k]: Math.max(0, Number(e.target.value) || 0) } })}
        readOnly={readOnly}
      />
      <span className="muted">{t(`pl.keep.${k}` as Key)}</span>
    </label>
  )
  if (part === 'what')
    return (
      <>
        {list('paths', 'pl.paths', 'pl.pathsHint', 6, '/etc\n/opt/appdata')}
        {list('exclude', 'pl.exclude', 'pl.excludeHint', 6, '/root/.cache\n/opt/appdata/*/cache')}
        {list('sqlite', 'pl.sqlite', 'pl.sqliteHint', 3, '/opt/appdata/app/app.db')}
        {list('required', 'pl.required', 'pl.requiredHint', 3, '/opt/appdata/app/config.yaml')}
      </>
    )
  if (part === 'advanced')
    return (
      <>
        <Field label={t('pl.waitLock')} hint={t('pl.waitLockHint')}>
          {(fid, d) => (
            <input id={fid} aria-describedby={d} className="input mono" value={plan.waitLock ?? ''} placeholder="/run/lock/…" onChange={(e) => up({ waitLock: e.target.value })} readOnly={readOnly} />
          )}
        </Field>
        <Field label={t('pl.before')} hint={t('pl.beforeHint')}>
          {(fid, d) => (
            <textarea
              id={fid}
              aria-describedby={d}
              className="textarea mono plist"
              rows={3}
              value={plan.before ?? ''}
              placeholder="dpkg --get-selections > /var/backups/packages.txt"
              onChange={(e) => up({ before: e.target.value })}
              spellCheck={false}
              readOnly={readOnly}
            />
          )}
        </Field>
      </>
    )
  return (
    <>
      <Field label={t('pl.repo')} hint={mine.length ? t('pl.repoHint') : undefined}>
        {(fid, d) =>
          mine.length ? (
            <select id={fid} aria-describedby={d} className="select" value={plan.repo} onChange={(e) => up({ repo: Number(e.target.value), copyTo: plan.copyTo?.filter((c) => c.repo !== Number(e.target.value)) })} disabled={readOnly}>
              {!mine.some((r) => r.id === plan.repo) && <option value={0}>—</option>}
              {mine.map((r) => (
                <option key={r.id} value={r.id}>
                  {r.name}
                </option>
              ))}
            </select>
          ) : (
            <span id={fid} className="muted pnorepo">
              {t('pl.noRepo')} <Link to="/automation/backups/repos/new">{t('pl.addRepo')}</Link>
            </span>
          )
        }
      </Field>
      <Field label={t('pl.tag')} hint={t('pl.tagHint')}>
        {(fid, d) => (
          <input
            id={fid}
            aria-describedby={d}
            className="input mono"
            value={plan.tag}
            onChange={(e) => up({ tag: e.target.value.toLowerCase().replace(/[^a-z0-9-]/g, '-') })}
            required
            maxLength={40}
            readOnly={readOnly}
          />
        )}
      </Field>
      {mine.length > 0 && (
        <div className="field span-2" role="group" aria-label={t('pl.copyTo')}>
          <span className="field__label">{t('pl.copyTo')}</span>
          {others.length > 0 && (
            <div className="row" style={{ gap: 'var(--s-2) var(--s-4)', flexWrap: 'wrap', minHeight: 36 }}>
              {others.map((r) => (
                <label key={r.id} className="row" style={{ gap: 'var(--s-2)' }}>
                  <input
                    type="checkbox"
                    checked={copies.some((c) => c.repo === r.id)}
                    onChange={(e) => up({ copyTo: e.target.checked ? [...copies, { repo: r.id }] : copies.filter((c) => c.repo !== r.id) })}
                    disabled={readOnly}
                  />
                  {r.name}
                </label>
              ))}
            </div>
          )}
          <span className="field__hint">
            {others.length > 0 ? t('pl.copyToHint') : t('pl.copyToNone')}
            {others.length === 0 && (
              <>
                {' '}
                <Link to="/automation/backups/repos/new">{t('pl.addRepo')}</Link>
              </>
            )}
          </span>
        </div>
      )}
      <div className="field span-2">
        <span className="field__label">{t('pl.keep')}</span>
        <div className="row" style={{ gap: 'var(--s-4)', flexWrap: 'wrap', minHeight: 36 }}>
          {keep('daily')}
          {keep('weekly')}
          {keep('monthly')}
          {keep('yearly')}
        </div>
        <span className="field__hint">{t('pl.keepHint')}</span>
      </div>
      <Field label={t('pl.readData')} hint={t('pl.readDataHint')}>
        {(fid, d) => (
          <select id={fid} aria-describedby={d} className="select" value={plan.readDataOn ?? 0} onChange={(e) => up({ readDataOn: Number(e.target.value) })} disabled={readOnly}>
            <option value={0}>{t('pl.readData.never')}</option>
            {DAY_KEYS.map((k, i) => (
              <option key={k} value={i + 1}>
                {t(k)}
              </option>
            ))}
          </select>
        )}
      </Field>
      {(plan.readDataOn ?? 0) > 0 && (
        <Field label={t('pl.readDataPct')} hint={t('pl.readDataPctHint')}>
          {(fid, d) => (
            <input
              id={fid}
              aria-describedby={d}
              type="number"
              className="input num"
              min={0}
              max={99}
              value={plan.readDataPct ?? 0}
              onChange={(e) => up({ readDataPct: Math.min(99, Math.max(0, Number(e.target.value) || 0)) })}
              readOnly={readOnly}
            />
          )}
        </Field>
      )}
      <Field label={t('pl.prune')} hint={t('pl.pruneHint')}>
        {(fid, d) => (
          <select id={fid} aria-describedby={d} className="select" value={plan.pruneOn ?? 0} onChange={(e) => up({ pruneOn: Number(e.target.value) })} disabled={readOnly}>
            <option value={0}>{t('pl.prune.always')}</option>
            {DAY_KEYS.map((k, i) => (
              <option key={k} value={i + 1}>
                {t(k)}
              </option>
            ))}
          </select>
        )}
      </Field>
    </>
  )
}

function adoptedProposal(): (TaskDef & { machineId: number }) | null {
  if (!location.hash.includes('adopt=1')) return null
  try {
    return JSON.parse(sessionStorage.getItem(ADOPT_KEY) ?? 'null')
  } catch {
    return null
  }
}

export function TaskEditorPage({ id, plan: asPlan }: { id?: number; plan?: boolean }) {
  const { t, fmt } = useI18n()
  const { can } = useSession()
  const { lock } = useReadOnly()
  const { confirm, toast, failed } = useFeedback()
  const q = useQuery<TaskDetail>(id ? `/tasks/${id}` : null)
  const machines = useQuery<Machine[]>(id ? null : '/machines')
  const repos = useQuery<Repo[]>('/backups/repos')
  const [form, setForm] = useState<(TaskDef & { machineId: number }) | null>(() => (id ? null : adoptedProposal()))
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [shown, setShown] = useState<TaskVersion | null>(null)

  const loaded = id ? q.data?.task : undefined
  const linux = (machines.data ?? []).filter((m) => m.os === 'linux' && m.status !== 'pending')
  const first = linux[0]?.id ?? 0
  const f =
    form ??
    (loaded
      ? { ...loaded, machineId: loaded.machineId }
      : id
        ? null
        : asPlan
          ? { ...EMPTY, kind: 'backup' as const, script: '', machineId: first, plan: newPlan(repos.data ?? [], first, '') }
          : { ...EMPTY, machineId: first })
  const back = (
    <Link to={loaded?.jobId ? `/automation/tasks/${loaded.jobId}` : asPlan ? '/automation/backups' : '/automation/tasks'} className="back-link">
      <ArrowLeft /> {loaded?.jobId ? loaded.title : asPlan ? t('nav.backups') : t('nav.tasks')}
    </Link>
  )
  if (id && q.error) return <div className="page">{back}<ErrorState error={q.error} onRetry={q.reload} /></div>
  if (!f)
    return (
      <div className="page" aria-busy="true">
        {back}
        <Skeleton h={420} r={14} />
      </div>
    )
  const set = (p: Partial<TaskDef & { machineId: number }>) => setForm({ ...f, ...p })
  const sch = splitSchedule(f.schedule)
  const setSch = (mode: Mode, value: string) =>
    set({ schedule: mode === 'calendar' ? value : mode === 'boot' || mode === 'manual' ? mode : `${mode} ${value}` })
  const readOnly = !can('admin')
  const planProps = { set: (plan: BackupPlan) => set({ plan }), repos: repos.data ?? [], machineId: f.machineId, readOnly }
  const advancedSet = !!(f.timeout || f.requires?.some(Boolean) || f.requiresMounts?.some(Boolean) || f.plan?.waitLock || f.plan?.before)

  const save = async (e: FormEvent) => {
    e.preventDefault()
    setErr('')
    const plan = cleanPlan(f.plan)
    const scriptChanged = !loaded || (!plan && loaded.script !== f.script) || JSON.stringify(cleanPlan(loaded.plan)) !== JSON.stringify(plan)
    const where = loaded?.machineName ?? linux.find((m) => m.id === f.machineId)?.name ?? ''
    if (
      scriptChanged &&
      !(await confirm({
        title: plan ? t('pl.saveTitle') : t('tk.rootTitle'),
        body: t(plan ? 'pl.saveBody' : 'tk.rootBody', { machine: where }),
        action: loaded ? t('tk.save') : plan ? t('pl.create') : t('tk.create'),
      }))
    )
      return
    setBusy(true)
    try {
      const body = { ...f, plan, requires: (f.requires ?? []).filter(Boolean), requiresMounts: (f.requiresMounts ?? []).filter(Boolean) }
      const out = !loaded
        ? await api.post<Task>('/tasks', body)
        : await api.put<Task>(scriptChanged ? `/tasks/${loaded.id}/script` : `/tasks/${loaded.id}`, body)
      invalidate('/tasks')
      invalidate('/jobs')
      toast({ text: loaded ? t('tk.saved', { v: out.version }) : t('tk.created') })
      if (!loaded) {
        sessionStorage.removeItem(ADOPT_KEY)
        navigate(`/automation/tasks/${out.id}/edit`)
      }
      else {
        setForm(null)
        q.reload()
      }
    } catch (x) {
      setErr(x instanceof ApiError ? x.message : String(x))
    } finally {
      setBusy(false)
    }
  }
  const remove = async () => {
    if (!loaded || !(await confirm({ title: t('tk.deleteTitle', { name: loaded.title }), body: t('tk.deleteBody', { machine: loaded.machineName }), action: t('tk.delete'), danger: true }))) return
    try {
      await api.del(`/tasks/${loaded.id}`)
      invalidate('/tasks')
      invalidate('/jobs')
      toast({ text: t('tk.deleted') })
      navigate(f.kind === 'backup' ? '/automation/backups' : '/automation/tasks')
    } catch (x) {
      toast({ text: x instanceof ApiError ? x.message : t('error.generic.title'), tone: 'error' })
    }
  }
  const restore = async (v: number) => {
    if (!loaded || !(await confirm({ title: t('tk.restoreTitle', { v }), body: t('tk.restoreBody'), action: t('tk.restore') }))) return
    try {
      await act(`/tasks/${loaded.id}/versions/${v}/restore`)
      setForm(null)
      setShown(null)
      q.reload()
      toast({ text: t('tk.restored', { v }) })
    } catch (x) {
      toast({ text: x instanceof ApiError ? x.message : t('error.generic.title'), tone: 'error' })
    }
  }
  const show = async (v: number) => {
    if (!loaded) return
    try {
      setShown(shown?.version === v ? null : await api.get<TaskVersion>(`/tasks/${loaded.id}/versions/${v}`))
    } catch (err) {
      failed(err)
    }
  }

  return (
    <div className="page ax-narrow">
      {back}
      <PageHeader
        title={loaded ? loaded.title : f.replaces ? t('tk.adoptTitle') : f.plan ? t('pl.new') : t('tk.new')}
        sub={loaded ? `${loaded.machineName} · farranest-task-${loaded.name} · ${t('tk.version', { v: loaded.version })}` : f.plan ? t('pl.newSub') : t('tk.newSub')}
      />
      {f.replaces && (
        <div className="explain" data-status="maintenance">
          <ArrowRightLeft />
          <div>{loaded?.applied ? t('tk.replacedBody', { unit: f.replaces }) : t('tk.adoptBody', { unit: f.replaces })}</div>
        </div>
      )}
      {loaded?.applyError && (
        <div className="explain" data-status="down">
          <AlertTriangle />
          <div>{t('tk.refused', { e: loaded.applyError })}</div>
        </div>
      )}
      {loaded?.createsRepo && (
        <div className="explain" data-status="down">
          <AlertTriangle />
          <div>{t(!loaded.plan ? 'tk.createsRepoScript' : /\sinit\b/.test(loaded.plan.before ?? '') ? 'tk.createsRepoBefore' : 'tk.createsRepoPlan')}</div>
        </div>
      )}
      {loaded && !loaded.applied && !loaded.applyError && (
        <div className="explain" data-status="unknown">
          <CalendarClock />
          <div>{t('tk.notYet')}</div>
        </div>
      )}
      <form className="panel panel__body" style={{ marginBottom: 'var(--s-4)' }} onSubmit={save}>
        <div className="form-grid">
          {!loaded && (
            <>
              <Field label={t('tk.machine')}>
                {(fid) => (
                  <select
                    id={fid}
                    className="select"
                    value={f.machineId}
                    onChange={(e) => {
                      const m = Number(e.target.value)
                      set({ machineId: m, plan: f.plan && { ...f.plan, repo: newPlan(repos.data ?? [], m, '').repo, copyTo: undefined } })
                    }}
                    disabled={readOnly}
                  >
                    {linux.map((m) => (
                      <option key={m.id} value={m.id}>
                        {m.name}
                      </option>
                    ))}
                  </select>
                )}
              </Field>
              <Field label={t('tk.name')} hint={t('tk.nameHint')}>
                {(fid, d) => (
                  <input id={fid} aria-describedby={d} className="input mono" value={f.name} onChange={(e) => {
                      const name = e.target.value.toLowerCase().replace(/[^a-z0-9-]/g, '-')
                      set({ name, plan: f.plan && f.plan.tag === f.name ? { ...f.plan, tag: name } : f.plan })
                    }} required maxLength={40} readOnly={readOnly} />
                )}
              </Field>
            </>
          )}
          <Field label={t('tk.title')} className="span-2">
            {(fid) => <input id={fid} className="input" value={f.title} onChange={(e) => set({ title: e.target.value.replace(/[\r\n]/g, ' ') })} required maxLength={120} readOnly={readOnly} />}
          </Field>
          {!(asPlan && !loaded) && (
          <div className="field">
            <span className="field__label">{t('tk.kind')}</span>
            <Segmented<TaskKind>
              label={t('tk.kind')}
              value={f.kind}
              onChange={(k) => !readOnly && set({ kind: k, plan: k === 'backup' ? f.plan : null })}
              options={[
                { value: 'backup', label: t('tk.k.backup') },
                { value: 'update', label: t('tk.k.update') },
                { value: 'task', label: t('tk.k.task') },
              ]}
            />
          </div>
          )}
          <div className="field">
            <span className="field__label">{t('tk.enabled')}</span>
            <span className="row" style={{ gap: 'var(--s-2)', minHeight: 36 }}>
              <Switch checked={f.enabled} onChange={(v) => set({ enabled: v })} label={t('tk.enabled')} disabled={readOnly} />
            </span>
          </div>
          {f.kind === 'backup' && (
            <div className="field span-2">
              <span className="field__label">{t('pl.how')}</span>
              <Segmented<'plan' | 'script'>
                label={t('pl.how')}
                value={f.plan ? 'plan' : 'script'}
                onChange={(v) => !readOnly && set({ plan: v === 'plan' ? (loaded?.plan ?? newPlan(repos.data ?? [], f.machineId, f.name)) : null })}
                options={[
                  { value: 'plan', label: t('pl.how.plan') },
                  { value: 'script', label: t('pl.how.script') },
                ]}
              />
              <span className="field__hint">{f.plan ? t('pl.how.planHint') : t('pl.how.scriptHint')}</span>
            </div>
          )}
          {f.plan ? (
            <>
              <fieldset className="form-group span-2">
                <legend>{t('pl.g.what')}</legend>
                <div className="form-grid">
                  <PlanFields part="what" {...planProps} plan={f.plan} />
                </div>
              </fieldset>
              <fieldset className="form-group span-2">
                <legend>{t('pl.g.where')}</legend>
                <div className="form-grid">
                  <PlanFields part="where" {...planProps} plan={f.plan} />
                </div>
              </fieldset>
            </>
          ) : (
            <Field label={t('tk.script')} hint={t('tk.scriptHint')} className="span-2">
              {(fid, d) => <textarea id={fid} aria-describedby={d} className="input mono tscript" value={f.script} onChange={(e) => set({ script: e.target.value })} spellCheck={false} rows={18} required readOnly={readOnly} />}
            </Field>
          )}
          <fieldset className="form-group span-2">
            <legend>{t('tk.g.when')}</legend>
          <div className="field">
            <span className="field__label">{t('tk.schedule')}</span>
            <div className="row" style={{ gap: 'var(--s-2)', flexWrap: 'wrap' }}>
              <select
                className="select"
                style={{ width: 'auto', minWidth: 160 }}
                aria-label={t('tk.schedule')}
                value={sch.mode}
                disabled={readOnly}
                onChange={(e) => setSch(e.target.value as Mode, MODE_DEFAULT[e.target.value as Mode])}
              >
                {(['calendar', 'every', 'after', 'boot', 'path', 'manual'] as const).map((m) => (
                  <option key={m} value={m}>
                    {t(`tk.mode.${m}` as Key)}
                  </option>
                ))}
              </select>
              {sch.mode !== 'boot' && sch.mode !== 'manual' && (
                <input
                  className="input mono"
                  style={{ flex: '1 1 200px' }}
                  value={sch.value}
                  placeholder={sch.mode === 'path' ? '/srv/alertas' : undefined}
                  onChange={(e) => setSch(sch.mode, e.target.value)}
                  required
                  readOnly={readOnly}
                  aria-label={t('tk.schedule')}
                />
              )}
            </div>
            <span className="field__hint">
              {sch.mode === 'calendar' || sch.mode === 'every' || sch.mode === 'after'
                ? scheduleLabel(t, fmt, f.schedule) !== f.schedule
                  ? scheduleLabel(t, fmt, f.schedule)
                  : t(`tk.mode.${sch.mode}.hint` as Key)
                : t(`tk.mode.${sch.mode}.hint` as Key)}
            </span>
            {sch.mode === 'calendar' && (
              <label className="row" style={{ gap: 'var(--s-2)', fontSize: 'var(--text-sm)', marginTop: 'var(--s-2)' }}>
                <input type="checkbox" checked={!!f.persistent} onChange={(e) => set({ persistent: e.target.checked })} disabled={readOnly} />
                {t('tk.persistent')}
              </label>
            )}
          </div>
          </fieldset>
          <details className="form-group span-2" open={advancedSet || undefined}>
            <summary>{t('tk.g.advanced')}</summary>
            <div className="form-grid">
          {f.plan && <PlanFields part="advanced" {...planProps} plan={f.plan} />}
          <Field label={t('tk.timeout')} hint={t('tk.timeoutHint')}>
            {(fid, d) => <input id={fid} aria-describedby={d} className="input mono" value={f.timeout ?? ''} placeholder="6h" onChange={(e) => set({ timeout: e.target.value.trim() })} readOnly={readOnly} />}
          </Field>
          <Field label={t('tk.requires')} hint={t('tk.requiresHint')}>
            {(fid, d) => (
              <DraftInput
                id={fid}
                aria-describedby={d}
                className="input mono"
                value={(f.requires ?? []).join(', ')}
                placeholder="docker.service"
                onText={(v) => set({ requires: parseList(v) })}
                readOnly={readOnly}
              />
            )}
          </Field>
          <Field label={t('tk.mounts')} hint={t('tk.mountsHint')}>
            {(fid, d) => (
              <DraftInput
                id={fid}
                aria-describedby={d}
                className="input mono"
                value={(f.requiresMounts ?? []).join(', ')}
                placeholder="/mnt/storage"
                onText={(v) => set({ requiresMounts: parseList(v) })}
                readOnly={readOnly}
              />
            )}
          </Field>
            </div>
          </details>
          {f.plan && loaded?.plan && (
            <details className="span-2 pscript">
              <summary>{t('pl.script')}</summary>
              <pre className="code-block">{allScripts(loaded)}</pre>
            </details>
          )}
        </div>
        {err && (
          <div className="field__error" role="alert" style={{ marginTop: 'var(--s-3)' }}>
            {err}
          </div>
        )}
        {!readOnly && (
          <div className="row" style={{ justifyContent: 'space-between', marginTop: 'var(--s-4)' }}>
            <span>
              {loaded && (
                <button type="button" className="btn btn--ghost" onClick={remove} {...lock}>
                  <Trash2 /> {t('tk.delete')}
                </button>
              )}
            </span>
            <button type="submit" className="btn btn--primary" disabled={busy || (!!loaded && !form)} aria-busy={busy} {...lock}>
              {loaded ? t('tk.save') : f.plan ? t('pl.create') : t('tk.create')}
            </button>
          </div>
        )}
      </form>
      {q.data && q.data.versions.length > 0 && (
        <section className="panel" style={{ marginBottom: 'var(--s-4)' }}>
          <div className="panel__header">
            <h2 className="panel__title">{t('tk.versions')}</h2>
          </div>
          <div className="jlist">
            {q.data.versions.map((v) => (
              <div key={v.version}>
                <div className="vrow">
                  <span className="num">{t('tk.version', { v: v.version })}</span>
                  <span className="faint truncate">
                    {fmt.dateTime(v.at)} · {v.by}
                  </span>
                  <span className="row" style={{ gap: 'var(--s-2)', justifyContent: 'flex-end' }}>
                    <button className="btn btn--sm btn--ghost" onClick={() => show(v.version)} aria-expanded={shown?.version === v.version}>
                      {t('tk.view')}
                    </button>
                    {can('admin') && v.version !== loaded?.version && (
                      <button className="btn btn--sm" onClick={() => restore(v.version)} {...lock}>
                        {t('tk.restore')}
                      </button>
                    )}
                  </span>
                </div>
                {shown?.version === v.version && shown.def && (
                  <pre className="code-block" style={{ margin: '0 var(--s-4) var(--s-3)', whiteSpace: 'pre-wrap' }}>
                    {`${scheduleLabel(t, fmt, shown.def.schedule)} · ${shown.def.enabled ? t('tk.on') : t('tk.off')}\n\n${allScripts(shown.def)}`}
                  </pre>
                )}
              </div>
            ))}
          </div>
        </section>
      )}
    </div>
  )
}
