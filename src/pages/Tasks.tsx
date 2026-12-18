import { useMemo, useState, type FormEvent } from 'react'
import { AlertTriangle, ArrowLeft, ArrowRightLeft, CalendarClock, Plus, Trash2 } from 'lucide-react'
import { act, api, ApiError } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { BackupPlan, Job, Machine, Repo, Task, TaskDef, TaskDetail, TaskKind, TaskVersion } from '../api/types'
import { useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, Field, PageHeader, Segmented, Skeleton, StatusDot, Switch } from '../components/ui'
import { useI18n, type Fmt, type Key, type T } from '../i18n'
import { Link, navigate } from '../lib/router'
import { useReadOnly, useSession } from '../session'
import { ADOPT_KEY, BackupsFoot, BackupsHead, jobTitle, RunStrip, toolLabel } from './Backups'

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
  const cal = /^(?:([A-Za-z]{3}(?:[,.]+[A-Za-z]{3})*)\s+)?(?:\*-\*-\*\s+)?(\d{1,2}):(\d{2})(?::00)?$/.exec(s.trim())
  if (cal) {
    const time = `${cal[2].padStart(2, '0')}:${cal[3]}`
    if (!cal[1]) return t('tk.daily', { time })
    const days = cal[1].split(/[,.]+/).map((d) => DAYS[d.toLowerCase()])
    if (days.every(Boolean)) return t('tk.weekly', { days: days.map((k) => t(k)).join(', '), time })
  }
  return s
}

type Filter = 'all' | 'backup' | 'update' | 'task' | 'farranest' | 'proxmox' | 'manual'

// Who keeps the job: Farranest (its task), Proxmox/PBS (their own jobs, edited there) or a person by hand.
const origin = (j: Job): 'farranest' | 'proxmox' | 'manual' => (j.task ? 'farranest' : j.source === 'pve' || j.source === 'pbs' ? 'proxmox' : 'manual')
const matches = (j: Job, f: Filter) => f === 'all' || (f === 'farranest' || f === 'proxmox' || f === 'manual' ? origin(j) === f : j.kind === f)

function TaskCard({ j }: { j: Job }) {
  const { t, fmt } = useI18n()
  const last = j.last
  return (
    <Link to={`/jobs/${j.id}`} className="tcard" data-status={j.status}>
      <div className="tcard__head">
        <StatusDot status={j.status} />
        <span className="tcard__title">{jobTitle(j)}</span>
      </div>
      <div className="tcard__meta">
        {toolLabel(t, j.tool)} · {t(`tk.${origin(j)}`)}
      </div>
      <dl className="tcard__kv">
        <dt>{t('tk.schedule')}</dt>
        <dd>{scheduleLabel(t, fmt, j.schedule) || '—'}</dd>
        <dt>{t('tk.last')}</dt>
        <dd>{last ? (last.result === 'running' ? t('bk.runningNow') : `${fmt.rel(last.start)} · ${t(`bk.result.${last.result}` as Key)}`) : t('bk.neverRan')}</dd>
        <dt>{t('tk.next')}</dt>
        <dd>{j.next ? fmt.rel(j.next) : '—'}</dd>
      </dl>
      <RunStrip runs={j.runs} periodSec={j.periodSec} days={14} />
    </Link>
  )
}

/** A Farranest task the agent hasn't reported yet (just created, or refused). */
function PendingCard({ tk }: { tk: Task }) {
  const { t, fmt } = useI18n()
  return (
    <Link to={`/tasks/${tk.id}/edit`} className="tcard" data-status={tk.applyError ? 'down' : 'unknown'}>
      <div className="tcard__head">
        <StatusDot status={tk.applyError ? 'down' : 'unknown'} />
        <span className="tcard__title">{tk.title}</span>
      </div>
      <div className="tcard__meta">{t('tk.farranest')}</div>
      <dl className="tcard__kv">
        <dt>{t('tk.schedule')}</dt>
        <dd>{scheduleLabel(t, fmt, tk.schedule)}</dd>
      </dl>
      <div className="tcard__note">{tk.applyError ? t('tk.refused', { e: tk.applyError }) : t('tk.notYet')}</div>
    </Link>
  )
}

const FILTERS: Filter[] = ['all', 'backup', 'update', 'task', 'farranest', 'proxmox', 'manual']

export function TasksPage({ filter: initial }: { filter?: string | null }) {
  const { t } = useI18n()
  const { can } = useSession()
  const jobs = useQuery<Job[]>('/jobs')
  const tasks = useQuery<Task[]>('/tasks')
  const [filter, setFilter] = useState<Filter>(FILTERS.includes(initial as Filter) ? (initial as Filter) : 'all')
  const inFilter = (j: Job) => matches(j, filter)
  const groups = useMemo(() => {
    const g = new Map<string, { machineId: number; jobs: Job[]; pending: Task[] }>()
    const add = (name: string, machineId: number) => g.get(name) ?? (g.set(name, { machineId, jobs: [], pending: [] }), g.get(name)!)
    for (const j of jobs.data ?? []) if (inFilter(j)) add(j.machineName, j.machineId).jobs.push(j)
    if (filter === 'all' || filter === 'farranest')
      for (const tk of tasks.data ?? []) if (!tk.jobId) add(tk.machineName, tk.machineId).pending.push(tk)
    return [...g.entries()].sort((a, b) => a[0].localeCompare(b[0]))
  }, [jobs.data, tasks.data, filter]) // eslint-disable-line react-hooks/exhaustive-deps
  const count = (f: Filter) => (jobs.data ?? []).filter((j) => matches(j, f)).length
  const filters: [Filter, Key][] = [
    ['all', 'uptime.f.all'],
    ['backup', 'tk.f.backup'],
    ['update', 'tk.f.update'],
    ['task', 'tk.f.task'],
    ['farranest', 'tk.f.farranest'],
    ['proxmox', 'tk.f.proxmox'],
    ['manual', 'tk.f.manual'],
  ]
  return (
    <div className="page">
      <PageHeader
        title={t('nav.tasks')}
        sub={t('tk.sub')}
        actions={
          can('admin') && (
            <Link to={filter === 'backup' ? '/tasks/new?plan=1' : '/tasks/new'} className="btn btn--primary">
              <Plus /> {filter === 'backup' ? t('pl.new') : t('tk.new')}
            </Link>
          )
        }
      />
      <div className="filter-tabs" role="group" aria-label={t('uptime.filter')} style={{ marginBottom: 'var(--s-4)' }}>
        {filters.map(([f, k]) => (
          <button key={f} aria-pressed={filter === f} onClick={() => setFilter(f)}>
            {t(k)} <span className="count">{jobs.data ? count(f) : ''}</span>
          </button>
        ))}
      </div>
      {filter === 'backup' && <BackupsHead />}
      {jobs.error ? (
        <ErrorState error={jobs.error} onRetry={jobs.reload} />
      ) : !jobs.data ? (
        <div className="tgrid" aria-busy="true">
          {[0, 1, 2, 3, 4, 5].map((i) => (
            <Skeleton key={i} h={190} r={14} />
          ))}
        </div>
      ) : groups.length === 0 ? (
        <div className="panel">
          <EmptyState icon={<CalendarClock />} title={t('tk.emptyTitle')} body={t('tk.emptyBody')} />
        </div>
      ) : (
        groups.map(([name, g]) => (
          <section key={name} className="tgroup" aria-label={name}>
            <h2 className="tgroup__title">
              <Link to={`/machines/${g.machineId}`}>{name}</Link>
              <span className="faint">{t(g.jobs.length + g.pending.length === 1 ? 'tk.n1' : 'tk.n', { n: g.jobs.length + g.pending.length })}</span>
            </h2>
            <div className="tgrid">
              {g.pending.map((tk) => (
                <PendingCard key={`p${tk.id}`} tk={tk} />
              ))}
              {g.jobs.map((j) => (
                <TaskCard key={j.id} j={j} />
              ))}
            </div>
          </section>
        ))
      )}
      {filter === 'backup' && <BackupsFoot />}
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
const clean = (l?: string[]) => (l ?? []).map((x) => x.trim()).filter(Boolean)
const cleanPlan = (p?: BackupPlan | null): BackupPlan | null =>
  p ? { ...p, paths: clean(p.paths), exclude: clean(p.exclude), sqlite: clean(p.sqlite), required: clean(p.required), waitLock: p.waitLock?.trim() || undefined, before: p.before?.trim() || undefined } : null

function PlanFields({ plan, set, repos, machineId, readOnly }: { plan: BackupPlan; set: (p: BackupPlan) => void; repos: Repo[]; machineId: number; readOnly: boolean }) {
  const { t } = useI18n()
  const mine = repos.filter((r) => r.machineId === machineId)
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
  return (
    <>
      {list('paths', 'pl.paths', 'pl.pathsHint', 6, '/etc\n/opt/appdata')}
      {list('exclude', 'pl.exclude', 'pl.excludeHint', 6, '/root/.cache\n/opt/appdata/*/cache')}
      {list('sqlite', 'pl.sqlite', 'pl.sqliteHint', 3, '/opt/appdata/app/app.db')}
      {list('required', 'pl.required', 'pl.requiredHint', 3, '/opt/appdata/app/config.yaml')}
      <Field label={t('pl.repo')} hint={mine.length ? t('pl.repoHint') : undefined}>
        {(fid, d) =>
          mine.length ? (
            <select id={fid} aria-describedby={d} className="select" value={plan.repo} onChange={(e) => up({ repo: Number(e.target.value) })} disabled={readOnly}>
              {!mine.some((r) => r.id === plan.repo) && <option value={0}>—</option>}
              {mine.map((r) => (
                <option key={r.id} value={r.id}>
                  {r.name}
                </option>
              ))}
            </select>
          ) : (
            <span id={fid} className="muted pnorepo">
              {t('pl.noRepo')} <Link to="/repos/new">{t('pl.addRepo')}</Link>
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
            placeholder="dpkg --get-selections > /srv/config/paquetes.txt"
            onChange={(e) => up({ before: e.target.value })}
            spellCheck={false}
            readOnly={readOnly}
          />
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
  const { confirm, toast } = useFeedback()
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
    <Link to={loaded?.jobId ? `/jobs/${loaded.jobId}` : '/tasks'} className="back-link">
      <ArrowLeft /> {loaded?.jobId ? loaded.title : t('nav.tasks')}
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
        navigate(`/tasks/${out.id}/edit`)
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
      navigate('/tasks')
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
    setShown(shown?.version === v ? null : await api.get<TaskVersion>(`/tasks/${loaded.id}/versions/${v}`))
  }

  return (
    <div className="page" style={{ maxWidth: 960 }}>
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
                      set({ machineId: m, plan: f.plan && { ...f.plan, repo: newPlan(repos.data ?? [], m, '').repo } })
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
          <div className="field">
            <span className="field__label">{t('tk.enabled')}</span>
            <span className="row" style={{ gap: 'var(--s-2)', minHeight: 36 }}>
              <Switch checked={f.enabled} onChange={(v) => set({ enabled: v })} label={t('tk.enabled')} disabled={readOnly} />
              <span className="muted">{f.enabled ? t('tk.on') : t('tk.off')}</span>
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
          {f.plan && <PlanFields plan={f.plan} set={(plan) => set({ plan })} repos={repos.data ?? []} machineId={f.machineId} readOnly={readOnly} />}
          <div className="field span-2">
            <span className="field__label">{t('tk.schedule')}</span>
            <div className="row" style={{ gap: 'var(--s-2)', flexWrap: 'wrap' }}>
              <Segmented<Mode>
                label={t('tk.schedule')}
                value={sch.mode}
                onChange={(m) => !readOnly && setSch(m, MODE_DEFAULT[m])}
                options={[
                  { value: 'calendar', label: t('tk.mode.calendar') },
                  { value: 'every', label: t('tk.mode.every') },
                  { value: 'after', label: t('tk.mode.after') },
                  { value: 'boot', label: t('tk.mode.boot') },
                  { value: 'path', label: t('tk.mode.path') },
                  { value: 'manual', label: t('tk.mode.manual') },
                ]}
              />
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
          <Field label={t('tk.timeout')} hint={t('tk.timeoutHint')}>
            {(fid, d) => <input id={fid} aria-describedby={d} className="input mono" value={f.timeout ?? ''} placeholder="6h" onChange={(e) => set({ timeout: e.target.value.trim() })} readOnly={readOnly} />}
          </Field>
          <Field label={t('tk.requires')} hint={t('tk.requiresHint')}>
            {(fid, d) => (
              <input
                id={fid}
                aria-describedby={d}
                className="input mono"
                value={(f.requires ?? []).join(', ')}
                placeholder="docker.service"
                onChange={(e) => set({ requires: e.target.value.split(',').map((x) => x.trim()) })}
                readOnly={readOnly}
              />
            )}
          </Field>
          <Field label={t('tk.mounts')} hint={t('tk.mountsHint')}>
            {(fid, d) => (
              <input
                id={fid}
                aria-describedby={d}
                className="input mono"
                value={(f.requiresMounts ?? []).join(', ')}
                placeholder="/mnt/storage"
                onChange={(e) => set({ requiresMounts: e.target.value.split(',').map((x) => x.trim()) })}
                readOnly={readOnly}
              />
            )}
          </Field>
          {f.plan ? (
            loaded?.plan && (
              <details className="span-2 pscript">
                <summary>{t('pl.script')}</summary>
                <pre className="code-block">{loaded.script}</pre>
              </details>
            )
          ) : (
            <Field label={t('tk.script')} hint={t('tk.scriptHint')} className="span-2">
              {(fid, d) => <textarea id={fid} aria-describedby={d} className="input mono tscript" value={f.script} onChange={(e) => set({ script: e.target.value })} spellCheck={false} rows={18} required readOnly={readOnly} />}
            </Field>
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
                    {`${scheduleLabel(t, fmt, shown.def.schedule)} · ${shown.def.enabled ? t('tk.on') : t('tk.off')}\n\n${shown.def.script}`}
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
