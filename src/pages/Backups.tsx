import { useMemo, useRef, useState, type KeyboardEvent } from 'react'
import { AlertTriangle, ArrowLeft, ArrowRightLeft, Pencil, Play, ScrollText } from 'lucide-react'
import { act, api, ApiError } from '../api/client'
import { useQuery } from '../api/store'
import type { BackupGroup, BackupStore, BackupsView, Job, JobRun, Machine, MetricSeries, Status, TaskDef } from '../api/types'
import { SeriesChart } from '../components/charts'
import { useFeedback } from '../components/feedback'
import { ErrorState, PageHeader, Segmented, Skeleton, StatusDot } from '../components/ui'
import { useI18n, type Fmt, type Key, type T } from '../i18n'
import { Link, navigate } from '../lib/router'
import { useReadOnly, useSession } from '../session'
import { Kpi, LogViewer, Meter } from './Machines'
import { ReposPanel } from './Repos'
import { scheduleLabel } from './Tasks'

const DAY = 86_400_000

/** Where «Pasar a Farranest» leaves the agent's proposal for the task editor. */
export const ADOPT_KEY = 'farranest.adopt'

function startOfDay(t: number) {
  const d = new Date(t)
  d.setHours(0, 0, 0, 0)
  return d.getTime()
}

function took(r: JobRun) {
  return r.end && r.end > r.start ? r.end - r.start : null
}

// Worst result of a day decides its cell.
const RANK: Record<JobRun['result'], number> = { failed: 3, warning: 2, running: 1, ok: 0 }
const CELL: Record<JobRun['result'], string> = { failed: 'down', warning: 'degraded', running: 'running', ok: 'up' }

/** apt-daily-upgrade is how Debian runs unattended-upgrades: say so. */
export function jobTitle(j: Job) {
  return j.unit === 'apt-daily-upgrade.service' ? 'unattended-upgrades' : j.title
}

export function toolLabel(t: T, tool: string) {
  const k = `bk.tool.${tool}` as Key
  const s = t(k)
  return s === k ? tool : s
}

/**
 * How often the job runs, as measured between runs and rounded the way a
 * person says it: timers add random delays, so 23 h 59 min is «every day».
 */
export function periodLabel(t: T, fmt: Fmt, sec: number) {
  if (sec >= 20 * 3600) {
    const d = Math.round(sec / 86400)
    return d === 1 ? t('bk.daily') : d === 7 ? t('bk.weekly') : t('bk.everyDays', { n: d })
  }
  if (sec >= 3600) return t('bk.every', { d: fmt.dur(Math.round(sec / 3600) * 3_600_000) })
  return t('bk.every', { d: fmt.dur(Math.round(sec / 60) * 60_000) })
}

export function everyLabel(t: T, fmt: Fmt, j: Job) {
  return j.periodSec > 0 ? periodLabel(t, fmt, j.periodSec) : null
}

// ---------- the 35-day strip ----------

interface Day {
  t: number
  runs: JobRun[]
  cell: string
}

/**
 * One cell per day, its colour the worst run of that day. A day without a run
 * is hollow when the job runs every day: that is the copy that never ran,
 * which a notification can't show.
 */
export function RunStrip({ runs, periodSec, days = 35 }: { runs: JobRun[]; periodSec: number; days?: number }) {
  const { t, fmt } = useI18n()
  const [tip, setTip] = useState<{ x: number; d: Day } | null>(null)
  const ref = useRef<HTMLDivElement>(null)
  const cells = useMemo(() => {
    const today = startOfDay(Date.now())
    const first = runs.length ? startOfDay(runs[0].start) : Infinity
    const daily = periodSec > 0 && periodSec <= 26 * 3600
    const out: Day[] = []
    for (let i = days - 1; i >= 0; i--) {
      // Days are counted on the calendar, not in 24 h steps, so a DST change doesn't skip one.
      const d = new Date(today)
      d.setDate(d.getDate() - i)
      const from = d.getTime()
      const e = new Date(from)
      e.setDate(e.getDate() + 1)
      const rs = runs.filter((r) => r.start >= from && r.start < e.getTime())
      let cell = 'empty'
      if (rs.length) cell = CELL[rs.reduce((a, r) => (RANK[r.result] > RANK[a.result] ? r : a)).result]
      else if (daily && from >= first && from < today) cell = 'missed'
      out.push({ t: from, runs: rs, cell })
    }
    return out
  }, [runs, periodSec, days])
  const count = (c: string) => cells.filter((d) => d.cell === c).length
  return (
    <div className="rstrip-wrap" ref={ref} onPointerLeave={() => setTip(null)}>
      <div
        className="rstrip"
        role="img"
        aria-label={t('bk.stripLabel', { n: days, ok: count('up'), failed: count('down'), warn: count('degraded'), missed: count('missed') })}
      >
        {cells.map((d) => (
          <span
            key={d.t}
            className="rstrip__day"
            data-status={d.cell}
            onPointerEnter={(e) => {
              const r = ref.current!.getBoundingClientRect()
              setTip({ x: e.currentTarget.getBoundingClientRect().left - r.left, d })
            }}
          />
        ))}
      </div>
      {tip && (
        <div className="tooltip" style={{ left: Math.max(0, Math.min(tip.x - 80, (ref.current?.clientWidth ?? 200) - 200)), bottom: 'calc(100% + 6px)' }}>
          <strong>{fmt.weekday(tip.d.t)} {fmt.day(tip.d.t)}</strong>
          {tip.d.runs.length === 0 ? (
            <div className="faint">{tip.d.cell === 'missed' ? t('bk.noRunMissed') : t('bk.noRun')}</div>
          ) : (
            tip.d.runs.map((r) => (
              <div key={r.id}>
                {fmt.time(r.start)} · {t(`bk.result.${r.result}` as Key)}
                {took(r) != null && <> · {fmt.dur(took(r)!)}</>}
                {r.restic && r.restic.snapshots > 0 && <> · {t('bk.added', { b: fmt.bytes(r.restic.addedBytes) })}</>}
              </div>
            ))
          )}
        </div>
      )}
    </div>
  )
}

// ---------- page ----------

function JobRow({ j }: { j: Job }) {
  const { t, fmt } = useI18n()
  const last = j.last
  const meta = [toolLabel(t, j.tool), everyLabel(t, fmt, j), j.next ? t('bk.next', { when: fmt.rel(j.next) }) : null].filter(Boolean).join(' · ')
  return (
    <div className="jrow" data-status={j.status}>
      <div className="jrow__main">
        <StatusDot status={j.status} />
        <div style={{ minWidth: 0 }}>
          <Link to={`/jobs/${j.id}`} className="jrow__name">
            {jobTitle(j)}
          </Link>
          <div className="jrow__meta">{meta}</div>
          {j.message && <div className="jrow__line">{j.message}</div>}
        </div>
      </div>
      <RunStrip runs={j.runs} periodSec={j.periodSec} />
      <div className="jrow__last">
        {last ? (
          <>
            <span>{last.result === 'running' ? t('bk.runningNow') : fmt.rel(last.start)}</span>
            <span className="faint">
              {[took(last) != null ? fmt.dur(took(last)!) : null, last.restic && last.restic.snapshots > 0 ? t('bk.added', { b: fmt.bytes(last.restic.addedBytes) }) : null]
                .filter(Boolean)
                .join(' · ')}
            </span>
          </>
        ) : (
          <span className="faint">{t('bk.neverRan')}</span>
        )}
      </div>
    </div>
  )
}

export function JobList({ jobs, byMachine = true }: { jobs: Job[]; byMachine?: boolean }) {
  const { t } = useI18n()
  const groups = useMemo(() => {
    const g = new Map<string, Job[]>()
    for (const j of jobs) g.set(byMachine ? j.machineName : '', [...(g.get(byMachine ? j.machineName : '') ?? []), j])
    return [...g.entries()]
  }, [jobs, byMachine])
  return (
    <>
      {groups.map(([name, js]) => (
        <section className="panel" key={name} style={{ marginBottom: 'var(--s-4)' }} aria-label={name || undefined}>
          {name && (
            <div className="panel__header">
              <h2 className="panel__title">
                <Link to={`/machines/${js[0].machineId}`}>{name}</Link>
              </h2>
              <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
                {t(js.length === 1 ? 'bk.jobsN1' : 'bk.jobsN', { n: js.length })}
              </span>
            </div>
          )}
          <div className="jlist">
            {js.map((j) => (
              <JobRow key={j.id} j={j} />
            ))}
          </div>
        </section>
      ))}
    </>
  )
}

function Summary({ v }: { v: BackupsView }) {
  const { t, fmt } = useI18n()
  const now = Date.now()
  const ok = v.jobs.filter((j) => j.status === 'up').length
  const bad = v.jobs.filter((j) => j.status === 'down' || j.status === 'degraded').length
  const runs = v.jobs.flatMap((j) => j.runs)
  const day = runs.filter((r) => r.start >= now - DAY && r.result !== 'running')
  const fails24 = day.filter((r) => r.result === 'failed').length
  const added = (from: number, to: number) => runs.filter((r) => r.start >= from && r.start < to).reduce((a, r) => a + (r.restic?.addedBytes ?? 0), 0)
  const hasRestic = runs.some((r) => r.restic)
  const week = added(now - 7 * DAY, now)
  const prev = added(now - 14 * DAY, now - 7 * DAY)
  const store = v.stores[0]
  return (
    <div className="kpis">
      <Kpi label={t('bk.kpi.upToDate')} value={t('bk.kpi.ofN', { a: ok, n: v.jobs.length })} sub={bad ? t(bad === 1 ? 'bk.kpi.problems1' : 'bk.kpi.problems', { n: bad }) : t('bk.kpi.allOk')} />
      <Kpi
        label={t('bk.kpi.lastDay')}
        value={t('bk.kpi.ofN', { a: day.filter((r) => r.result === 'ok').length, n: day.length })}
        sub={fails24 ? t(fails24 === 1 ? 'bk.kpi.someFailed1' : 'bk.kpi.someFailed', { n: fails24 }) : t('bk.kpi.runsOk')}
      />
      {hasRestic && <Kpi label={t('bk.kpi.added7d')} value={fmt.bytes(week)} sub={t('bk.kpi.vsPrev', { b: fmt.bytes(prev) })} />}
      {store && (
        <Kpi
          label={t('bk.kpi.store', { name: store.name })}
          value={fmt.pct((store.usedBytes / Math.max(1, store.totalBytes)) * 100, 1)}
          sub={t('bk.kpi.storeSub', { used: fmt.bytes(store.usedBytes), total: fmt.bytes(store.totalBytes) })}
        />
      )}
    </div>
  )
}

function groupLabel(t: T, g: BackupGroup) {
  return t(`bk.group.${g.type}` as Key, { id: g.id }) + (g.ns ? ` · ${g.ns}` : '')
}

function StorePanel({ s }: { s: BackupStore }) {
  const { t, fmt } = useI18n()
  const m = useQuery<Machine>(`/machines/${s.machineId}`)
  // The datastore's mount: the longest one that contains its path.
  const mount = (m.data?.disks ?? [])
    .map((d) => d.mount)
    .filter((p) => s.path === p || s.path.startsWith(p.endsWith('/') ? p : p + '/'))
    .sort((a, b) => b.length - a.length)[0]
  const series = useQuery<MetricSeries>(mount ? `/machines/${s.machineId}/metrics?range=30d&metrics=${encodeURIComponent(`disk:${mount}`)}` : null)
  const pct = (s.usedBytes / Math.max(1, s.totalBytes)) * 100
  const dedup = s.gc && s.gc.diskBytes > 0 ? s.gc.indexBytes / s.gc.diskBytes : null
  return (
    <section className="panel" style={{ marginBottom: 'var(--s-4)' }}>
      <div className="panel__header">
        <h2 className="panel__title">{t('bk.store.title', { name: s.name })}</h2>
        <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
          {s.machineName} · <span className="mono">{s.path}</span>
        </span>
      </div>
      <div className="panel__body store">
        <div className="stack" style={{ gap: 'var(--s-3)' }}>
          <Meter label={t('bk.store.used')} value={pct} />
          <div className="faint num" style={{ fontSize: 'var(--text-xs)', marginTop: -8 }}>
            {t('bk.store.usedSub', { used: fmt.bytes(s.usedBytes), total: fmt.bytes(s.totalBytes), free: fmt.bytes(s.totalBytes - s.usedBytes) })}
          </div>
          <dl className="kv">
            {dedup != null && (
              <>
                <dt>{t('bk.store.dedup')}</dt>
                <dd className="num">{t('bk.store.dedupVal', { x: fmt.num(dedup), logical: fmt.bytes(s.gc!.indexBytes), disk: fmt.bytes(s.gc!.diskBytes) })}</dd>
              </>
            )}
            {s.gc && (
              <>
                <dt>{t('bk.store.gc')}</dt>
                <dd className="num">{t('bk.store.gcVal', { when: fmt.rel(s.gc.at), b: fmt.bytes(s.gc.removedBytes) })}</dd>
              </>
            )}
            {s.gc && (s.gc.stillBad > 0 || s.gc.pendingBytes > 0) && (
              <>
                <dt>{t('bk.store.pending')}</dt>
                <dd className="num">{t('bk.store.pendingVal', { b: fmt.bytes(s.gc.pendingBytes), bad: s.gc.stillBad })}</dd>
              </>
            )}
          </dl>
        </div>
        <div style={{ minWidth: 0 }}>
          <div className="faint" style={{ fontSize: 'var(--text-xs)', marginBottom: 'var(--s-2)' }}>
            {t('bk.store.trend')}
          </div>
          {!mount ? (
            <div className="faint" style={{ fontSize: 'var(--text-sm)' }}>
              {m.data ? t('bk.store.noMount') : <Skeleton h={120} />}
            </div>
          ) : series.data ? (
            <SeriesChart
              points={series.data.points.map((p) => ({ t: p.t, v: p.v[`disk:${mount}`] ?? null }))}
              format={(v) => `${Math.round(v)} %`}
              max={100}
              height={140}
              label={t('bk.store.trend')}
              range="30d"
            />
          ) : (
            <Skeleton h={140} />
          )}
        </div>
      </div>
      {s.groups.length > 0 && (
        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr>
                <th>{t('bk.store.group')}</th>
                <th style={{ textAlign: 'right' }}>{t('bk.store.count')}</th>
                <th>{t('bk.store.newest')}</th>
                <th className="store__oldest">{t('bk.store.oldest')}</th>
              </tr>
            </thead>
            <tbody>
              {s.groups.map((g) => (
                <tr key={`${g.ns}/${g.type}/${g.id}`}>
                  <td>{groupLabel(t, g)}</td>
                  <td className="num" style={{ textAlign: 'right', whiteSpace: 'nowrap' }}>
                    {g.count}
                  </td>
                  <td className="num">
                    {fmt.rel(g.last)} <span className="faint">· {fmt.dateTime(g.last)}</span>
                  </td>
                  <td className="num faint store__oldest">{fmt.dateTime(g.first)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  )
}

export function AgentErrors({ errors }: { errors: Record<string, string[]> }) {
  const { t } = useI18n()
  const list = Object.entries(errors).filter(([, e]) => e.length > 0)
  if (!list.length) return null
  return (
    <div className="explain" data-status="degraded">
      <AlertTriangle />
      <div>
        <div>{t('bk.errors')}</div>
        {list.map(([m, es]) =>
          es.map((e) => (
            <div key={m + e} className="faint mono" style={{ fontSize: 'var(--text-sm)' }}>
              {m}: {e}
            </div>
          )),
        )}
      </div>
    </div>
  )
}

/**
 * What the «Copias» filter of Tareas adds around the backup jobs: the
 * figures on top, and what the agents could not read and the PBS datastores
 * below.
 */
export function BackupsHead() {
  const q = useQuery<BackupsView>('/backups')
  return q.data && q.data.jobs.length > 0 ? <Summary v={q.data} /> : null
}

export function BackupsFoot() {
  const q = useQuery<BackupsView>('/backups')
  if (!q.data) return null
  return (
    <>
      <AgentErrors errors={q.data.errors} />
      <ReposPanel />
      {q.data.stores.map((s) => (
        <StorePanel key={`${s.machineId}/${s.name}`} s={s} />
      ))}
    </>
  )
}

// ---------- job detail ----------

// A job's state in its own words: «up» is «Up to date», not Uptime's «Running».
const JOB_STATUS: Partial<Record<Status, Key>> = {
  up: 'bk.status.up',
  degraded: 'bk.status.degraded',
  down: 'bk.status.down',
  off: 'bk.status.off',
  maintenance: 'status.maintenance',
  paused: 'status.paused',
}

/** Duration of each run as a bar; failures carry the colour. */
function RunBars({ runs, from, height = 180 }: { runs: JobRun[]; from: number; height?: number }) {
  const { t, fmt } = useI18n()
  const [idx, setIdx] = useState<number | null>(null)
  const ref = useRef<HTMLDivElement>(null)
  const [width, setWidth] = useState(0)
  const measured = useRef<ResizeObserver | null>(null)
  const setRef = (el: HTMLDivElement | null) => {
    ref.current = el
    measured.current?.disconnect()
    if (el) {
      measured.current = new ResizeObserver(([e]) => setWidth(Math.floor(e.contentRect.width)))
      measured.current.observe(el)
    }
  }
  const L = 56
  const B = 22
  const T = 8
  const w = Math.max(0, width - L - 8)
  const h = height - T - B
  const ds = runs.map((r) => took(r) ?? 0)
  const top = niceDur(Math.max(60_000, ...ds) * 1.05)
  // Bars sit at their time, so a day the job didn't run is a visible gap.
  const to = Date.now()
  const span = Math.max(1, to - from)
  const xAt = (t: number) => L + ((t - from) / span) * w
  let gap = Infinity
  for (let i = 1; i < runs.length; i++) gap = Math.min(gap, runs[i].start - runs[i - 1].start)
  const slot = Number.isFinite(gap) ? (Math.max(gap, span / 400) / span) * w : w
  const bw = Math.max(2, Math.min(18, slot * 0.7))
  const nearest = (px: number) => {
    let best = -1
    let bd = Infinity
    runs.forEach((r, i) => {
      const d = Math.abs(xAt(r.start) - px)
      if (d < bd) [best, bd] = [i, d]
    })
    return bd <= Math.max(slot, 8) ? best : -1
  }
  const y = (v: number) => T + h - (Math.min(v, top) / top) * h
  const r = idx != null ? runs[idx] : null
  const onKey = (e: KeyboardEvent) => {
    if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return
    e.preventDefault()
    setIdx((i) => Math.max(0, Math.min(runs.length - 1, (i ?? runs.length - 1) + (e.key === 'ArrowRight' ? 1 : -1))))
  }
  const label = (r: JobRun) =>
    `${fmt.dateTime(r.start)}: ${t(`bk.result.${r.result}` as Key)}${took(r) != null ? `, ${fmt.dur(took(r)!)}` : ''}${r.restic && r.restic.snapshots > 0 ? `, ${t('bk.added', { b: fmt.bytes(r.restic.addedBytes) })}` : ''}`
  return (
    <div className="chart" ref={setRef} tabIndex={0} role="group" aria-label={t('bk.durationChart')} onKeyDown={onKey} onBlur={() => setIdx(null)}>
      {width > 0 && (
        <svg
          height={height}
          onPointerMove={(e) => {
            const b = e.currentTarget.getBoundingClientRect()
            const i = nearest(e.clientX - b.left)
            setIdx(i >= 0 ? i : null)
          }}
          onPointerLeave={() => setIdx(null)}
        >
          <g className="chart__grid">
            {[0, top / 2, top].map((v) => (
              <line key={v} x1={L} x2={L + w} y1={y(v)} y2={y(v)} />
            ))}
          </g>
          <g className="chart__axis">
            {[0, top / 2, top].map((v) => (
              <text key={v} x={L - 8} y={y(v) + 4} textAnchor="end">
                {v ? fmt.dur(v) : '0'}
              </text>
            ))}
            {[from, from + span / 2, to].map((v, k) => (
              <text key={k} x={xAt(v)} y={height - 5} textAnchor={k === 0 ? 'start' : k === 2 ? 'end' : 'middle'}>
                {fmt.day(v)}
              </text>
            ))}
          </g>
          {runs.map((r, i) => {
            const d = took(r)
            // A failure with no duration still shows, as a short bar.
            const v = d ?? (r.result === 'running' ? Date.now() - r.start : top * 0.04)
            return (
              <rect
                key={r.id}
                className="rbar"
                data-status={CELL[r.result]}
                data-active={idx === i || undefined}
                x={Math.min(L + w - bw, Math.max(L, xAt(r.start) - bw / 2))}
                y={y(Math.max(v, top * 0.02))}
                width={bw}
                height={T + h - y(Math.max(v, top * 0.02))}
                rx={2}
              />
            )
          })}
        </svg>
      )}
      {r && (
        <div className="tooltip" style={{ left: Math.max(0, Math.min(xAt(r.start) - 80, width - 220)), top: 0 }}>
          <strong>{t(`bk.result.${r.result}` as Key)}</strong>
          <div className="faint">{fmt.dateTime(r.start)}</div>
          {took(r) != null && <div>{t('bk.took', { d: fmt.dur(took(r)!) })}</div>}
          {r.restic && r.restic.snapshots > 0 && <div>{t('bk.added', { b: fmt.bytes(r.restic.addedBytes) })}</div>}
        </div>
      )}
      <span className="sr-only" aria-live="polite">
        {r ? label(r) : ''}
      </span>
    </div>
  )
}

function niceDur(ms: number) {
  const steps = [60_000, 300_000, 600_000, 1_800_000, 3_600_000, 7_200_000, 14_400_000, 28_800_000, 86_400_000]
  return steps.find((s) => s >= ms) ?? Math.ceil(ms / 86_400_000) * 86_400_000
}

type JobRange = '30d' | '90d' | '1y'

export function JobDetailPage({ id }: { id: number }) {
  const { t, fmt } = useI18n()
  const { can } = useSession()
  const { lock } = useReadOnly()
  const { confirm, toast } = useFeedback()
  const [range, setRange] = useState<JobRange>('30d')
  const [logs, setLogs] = useState(false)
  const [all, setAll] = useState(false)
  const q = useQuery<Job>(`/jobs/${id}?range=${range}`)
  const j = q.data
  const backTo = j?.kind === 'update' ? '/updates?v=system' : j?.kind === 'backup' ? '/tasks?f=backup' : '/tasks'
  const back = (
    <Link to={backTo} className="back-link">
      <ArrowLeft /> {j?.kind === 'update' ? t('sys.title') : t('nav.tasks')}
    </Link>
  )
  if (q.error) return <div className="page">{back}<ErrorState error={q.error} onRetry={q.reload} /></div>
  if (!j)
    return (
      <div className="page" aria-busy="true">
        {back}
        <Skeleton h={28} w="40%" />
        <div style={{ height: 16 }} />
        <Skeleton h={240} r={14} />
      </div>
    )
  // At boot, by folder or by hand: there is no period nor next run to show.
  const byEvent = /^(boot$|manual$|path )/.test(j.schedule ?? '')

  const run = async () => {
    const ok = await confirm({ title: t('bk.runTitle', { name: jobTitle(j) }), body: t('bk.runBody', { machine: j.machineName }), action: t('bk.run') })
    if (!ok) return
    try {
      await act(`/jobs/${j.id}/run`)
      toast({ text: t('bk.runDone', { name: jobTitle(j) }) })
      q.reload()
    } catch (e) {
      toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
    }
  }
  const adopt = async () => {
    try {
      const prop = await api.get<TaskDef & { machineId: number }>(`/jobs/${j.id}/adopt`)
      sessionStorage.setItem(ADOPT_KEY, JSON.stringify(prop))
      navigate('/tasks/new?adopt=1')
    } catch (e) {
      toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
    }
  }
  const runs = j.runs
  const newest = [...runs].reverse()
  const shown = all ? newest : newest.slice(0, 14)
  const restic = runs.some((r) => r.restic)
  const stored = runs.some((r) => (r.restic?.storedBytes ?? 0) > 0)
  const fails = runs.filter((r) => r.result === 'failed').length
  const sub = [j.machineName, toolLabel(t, j.tool), j.unit].filter(Boolean)

  return (
    <div className="page" style={{ maxWidth: 1080 }}>
      {back}
      <PageHeader
        title={jobTitle(j)}
        sub={
          <span className="row" style={{ flexWrap: 'wrap', gap: 'var(--s-2)' }}>
            <span className="badge" data-status={j.status}>
              <span className="dot" data-status={j.status} aria-hidden="true" />
              {t(JOB_STATUS[j.status] ?? 'bk.status.unknown')}
            </span>
            <span>
              {sub.map((s, i) => (
                <span key={i} className={s === j.unit ? 'mono' : undefined}>
                  {i ? ' · ' : ''}
                  {s}
                </span>
              ))}
            </span>
          </span>
        }
        actions={
          <>
            {j.unit && can('logs') && (
              <button className="btn" onClick={() => setLogs((v) => !v)} aria-expanded={logs}>
                <ScrollText /> {t('bk.journal')}
              </button>
            )}
            {!j.task && j.source === 'systemd' && j.unit && can('admin') && (
              <button className="btn" onClick={adopt} {...lock}>
                <ArrowRightLeft /> {t('tk.adopt')}
              </button>
            )}
            {j.taskId && can('admin') && (
              <Link to={`/tasks/${j.taskId}/edit`} className="btn">
                <Pencil /> {t('tk.edit')}
              </Link>
            )}
            {j.runnable && can('restart') && (
              <button className="btn" onClick={run} {...lock}>
                <Play /> {t('bk.run')}
              </button>
            )}
          </>
        }
      />
      {j.message && (
        <div className="explain" data-status={j.status} style={{ alignItems: 'center' }}>
          <StatusDot status={j.status as Status} />
          <div>{j.message}</div>
        </div>
      )}
      {(j.reviews ?? []).length > 0 && (
        <section className="panel" style={{ marginBottom: 'var(--s-4)' }}>
          <div className="panel__header">
            <h2 className="panel__title">{t('rv.title')}</h2>
          </div>
          <div className="jlist">
            {[...(j.reviews ?? [])]
              .sort((a, b) => (a.phase === 'antes' ? 1 : 0) - (b.phase === 'antes' ? 1 : 0))
              .map((r) => (
                <div key={r.phase} className="rvrow">
                  <span className="badge" data-status={r.verdict === 'ok' ? 'up' : r.verdict === 'revisar' ? 'degraded' : 'down'}>
                    {t(`rv.verdict.${r.verdict}` as Key)}
                  </span>
                  <div style={{ minWidth: 0 }}>
                    <div className="rvrow__phase">
                      {t(`rv.phase.${r.phase}` as Key)} · {r.by === 'ia' ? t('rv.byAi') : t('rv.byRules')} · {fmt.rel(r.at)}
                    </div>
                    <div>{r.text}</div>
                  </div>
                </div>
              ))}
          </div>
        </section>
      )}
      <div className="kpis">
        <Kpi label={t('bk.k.last')} value={j.last ? fmt.rel(j.last.start) : '—'} sub={j.last ? t(`bk.result.${j.last.result}` as Key) : t('bk.neverRan')} />
        <Kpi label={t('bk.k.usual')} value={j.usualSec ? fmt.dur(j.usualSec * 1000) : '—'} sub={t('bk.k.usualSub')} />
        <Kpi
          label={t('bk.k.every')}
          value={j.periodSec ? periodLabel(t, fmt, j.periodSec) : byEvent ? scheduleLabel(t, fmt, j.schedule) : '—'}
          sub={j.schedule ? t('bk.k.schedule', { s: j.schedule }) : t('bk.k.measured')}
        />
        <Kpi label={t('bk.k.next')} value={j.next ? fmt.rel(j.next) : '—'} sub={j.next ? fmt.dateTime(j.next) : byEvent ? scheduleLabel(t, fmt, j.schedule) : t('bk.k.nextUnknown')} />
      </div>
      {logs && j.unit && (
        <section className="panel" style={{ marginBottom: 'var(--s-4)' }}>
          <LogViewer path={`/jobs/${j.id}/logs`} />
        </section>
      )}
      <section className="panel" style={{ marginBottom: 'var(--s-4)' }}>
        <div className="panel__header">
          <h2 className="panel__title">{t('bk.durationChart')}</h2>
          <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
            {t('bk.runsSummary', { n: runs.length, failed: fails })}
          </span>
          <span style={{ marginLeft: 'auto' }}>
            <Segmented<JobRange>
              value={range}
              onChange={setRange}
              label={t('bk.range')}
              options={[
                { value: '30d', label: t('range.30d') },
                { value: '90d', label: t('range.90d') },
                { value: '1y', label: t('range.1y') },
              ]}
            />
          </span>
        </div>
        <div className="panel__body">{runs.length ? <RunBars runs={runs} from={Date.now() - { '30d': 30, '90d': 90, '1y': 365 }[range] * DAY} /> : <div className="faint">{t('bk.noRuns')}</div>}</div>
      </section>
      {runs.length > 0 && (
        <section className="panel table-wrap" style={{ marginBottom: 'var(--s-4)' }}>
          <div className="panel__header">
            <h2 className="panel__title">{t('bk.runs')}</h2>
          </div>
          <table className="table">
            <thead>
              <tr>
                <th>{t('bk.col.start')}</th>
                <th>{t('bk.col.result')}</th>
                <th style={{ textAlign: 'right' }}>{t('bk.col.took')}</th>
                {restic && <th style={{ textAlign: 'right' }}>{t('bk.col.added')}</th>}
                {stored && <th style={{ textAlign: 'right' }}>{t('bk.col.stored')}</th>}
                {restic && <th style={{ textAlign: 'right' }}>{t('bk.col.snapshots')}</th>}
                <th>{t('bk.col.detail')}</th>
              </tr>
            </thead>
            <tbody>
              {shown.map((r) => (
                <tr key={r.id} data-status={CELL[r.result]}>
                  <td className="num" style={{ whiteSpace: 'nowrap' }}>
                    {fmt.dateTime(r.start)}
                  </td>
                  <td style={{ whiteSpace: 'nowrap' }}>
                    <span className="row" style={{ gap: 'var(--s-2)' }}>
                      <StatusDot status={(CELL[r.result] === 'running' ? 'unknown' : CELL[r.result]) as Status} />
                      {t(`bk.result.${r.result}` as Key)}
                    </span>
                  </td>
                  <td className="num" style={{ textAlign: 'right', whiteSpace: 'nowrap' }}>
                    {took(r) != null ? fmt.dur(took(r)!) : '—'}
                  </td>
                  {restic && (
                    <td className="num" style={{ textAlign: 'right', whiteSpace: 'nowrap' }}>
                      {r.restic ? fmt.bytes(r.restic.addedBytes) : '—'}
                    </td>
                  )}
                  {stored && (
                    <td className="num" style={{ textAlign: 'right', whiteSpace: 'nowrap' }}>
                      {r.restic?.storedBytes ? fmt.bytes(r.restic.storedBytes) : '—'}
                    </td>
                  )}
                  {restic && (
                    <td className="num" style={{ textAlign: 'right', whiteSpace: 'nowrap' }}>
                      {r.restic ? r.restic.snapshots : '—'}
                    </td>
                  )}
                  <td className="faint" style={{ overflowWrap: 'anywhere' }}>
                    {r.message ?? ''}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {newest.length > shown.length && (
            <div className="panel__foot">
              <button className="btn btn--sm btn--ghost" onClick={() => setAll(true)}>
                {t('bk.showAll', { n: newest.length })}
              </button>
            </div>
          )}
        </section>
      )}
      <p className="faint" style={{ fontSize: 'var(--text-sm)' }}>
        {t(`bk.source.${j.source}` as Key)} {j.message && j.status !== 'up' ? t('bk.untrusted') : ''}
      </p>
    </div>
  )
}
