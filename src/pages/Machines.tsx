import {
  AlertTriangle,
  ArrowLeft,
  Box,
  Check,
  ChevronDown,
  ChevronUp,
  Copy,
  Cpu,
  HardDrive,
  Laptop,
  Monitor as MonitorIcon,
  MoreHorizontal,
  Pause,
  Play,
  Plus,
  RotateCw,
  ScrollText,
  Search,
  Server,
  Square,
  X,
} from 'lucide-react'
import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { act, api, ApiError, stream } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { Container, Enrollment, Gpu, Machine, MetricSeries, Power, Range, SmartDisk, SmartView, Status, Threshold, Unit } from '../api/types'
import { SeriesChart, Sparkline } from '../components/charts'
import { useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, LiveDot, Menu, PageHeader, Segmented, Skeleton, StatusBadge, StatusDot, Switch } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { Link } from '../lib/router'
import { useReadOnly, useSession } from '../session'

const pct = (v: number | null | undefined) => (v == null ? '—' : `${Math.round(v)} %`)

export function Meter({ label, value, detail }: { label: string; value: number | null; detail?: string }) {
  const { t } = useI18n()
  const level = value == null ? undefined : value >= 90 ? 'critical' : value >= 80 ? 'high' : undefined
  return (
    <div className="meter">
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <span>{label}</span>
        <span className="num" style={{ color: 'var(--text-2)' }} title={detail}>
          {value == null ? t('machine.noReading') : pct(value)}
        </span>
      </div>
      <div className="meter__bar" role="meter" aria-label={label} aria-valuenow={value == null ? undefined : Math.round(value)} aria-valuemin={0} aria-valuemax={100}>
        {value != null && <div className="meter__fill" data-level={level} style={{ width: `${Math.min(100, value)}%` }} />}
      </div>
    </div>
  )
}

function gpuMemPct(g: Gpu) {
  const used = (g.vramUsed ?? 0) + (g.gttUsed ?? 0)
  const total = (g.vramTotal ?? 0) + (g.gttTotal ?? 0)
  return total ? (used / total) * 100 : null
}

export function machineLine(m: Machine, t: (k: Key, v?: Record<string, string | number>) => string, since: (s: string) => string) {
  if (m.status === 'off') return t('machine.offFor', { d: since(m.statusSince) })
  if (m.status === 'pending') return t('machine.pendingLine')
  if (m.status === 'down') return t('machine.downFor', { d: since(m.statusSince) })
  return m.osVersion
}

// ---------------- List ----------------

export function Machines() {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { data, error, reload } = useQuery<Machine[]>('/machines')
  const [enrolling, setEnrolling] = useState(false)
  const pending = (data ?? []).filter((m) => m.status === 'pending')
  const active = (data ?? []).filter((m) => m.status !== 'pending')

  return (
    <div className="page">
      <PageHeader
        title={t('nav.machines')}
        sub={t('machines.sub')}
        actions={
          isAdmin && (
            <button className="btn btn--primary" onClick={() => setEnrolling(true)}>
              <Plus /> {t('machines.add')}
            </button>
          )
        }
      />
      {pending.length > 0 && <PendingMachines items={pending} />}
      {error ? (
        <ErrorState error={error} onRetry={reload} />
      ) : !data ? (
        <div className="machine-grid" aria-busy="true">
          {[0, 1].map((i) => (
            <div className="panel" key={i}>
              <div className="panel__body stack">
                <Skeleton w="40%" h={18} />
                <Skeleton h={12} />
                <Skeleton h={12} />
                <Skeleton h={48} />
              </div>
            </div>
          ))}
        </div>
      ) : active.length === 0 ? (
        <div className="panel">
          <EmptyState
            icon={<Server />}
            title={t('machines.emptyTitle')}
            body={t('machines.emptyBody')}
            action={
              isAdmin && (
                <button className="btn btn--primary" onClick={() => setEnrolling(true)}>
                  <Plus /> {t('machines.add')}
                </button>
              )
            }
          />
        </div>
      ) : (
        <div className="machine-grid">
          {active.map((m) => (
            <MachineCard key={m.id} m={m} />
          ))}
        </div>
      )}
      {enrolling && <EnrollDialog onClose={() => setEnrolling(false)} />}
    </div>
  )
}

function MachineCard({ m }: { m: Machine }) {
  const { t, fmt } = useI18n()
  const off = m.status === 'off'
  const disk = m.disks.reduce((a, d) => (d.pct > (a?.pct ?? -1) ? d : a), m.disks[0] as Machine['disks'][number] | undefined)
  return (
    <Link to={`/machines/${m.id}`} className="panel machine-card" data-status={m.status}>
      <div className="panel__header">
        {m.chassis === 'laptop' ? <Laptop size={18} className="muted" /> : m.chassis === 'desktop' && !m.local ? <MonitorIcon size={18} className="muted" /> : <Server size={18} className="muted" />}
        <div style={{ minWidth: 0, flex: 1 }}>
          <div className="row">
            <LiveDot status={m.status as Status} />
            <strong className="truncate" style={{ fontWeight: 500 }}>
              {m.name}
            </strong>
            {m.local && <span className="badge">{t('machine.thisHost')}</span>}
          </div>
          <div className="faint truncate" style={{ fontSize: 'var(--text-sm)' }}>
            {machineLine(m, t, fmt.since)}
          </div>
        </div>
        {!off && <Sparkline values={m.series.cpu} width={72} height={20} />}
      </div>
      <div className="panel__body" style={{ paddingTop: 0 }}>
        {off ? (
          <p className="muted" style={{ fontSize: 'var(--text-sm)' }}>
            {m.power === 'intermittent' ? t('machine.offNormal') : t('machine.offAlert')}
          </p>
        ) : (
          <div className="meters">
            <Meter label="CPU" value={m.cpu.pct} />
            <Meter label="RAM" value={m.mem.pct} />
            <Meter label={disk ? `${t('widget.disk')} ${disk.mount}` : t('widget.disk')} value={disk?.pct ?? null} />
            {m.gpus.map((g) => (
              <Meter key={g.index} label={`GPU${m.gpus.length > 1 ? ` ${g.index}` : ''}`} value={g.busyPct} detail={g.name} />
            ))}
          </div>
        )}
        <div className="row faint" style={{ fontSize: 'var(--text-xs)', marginTop: 'var(--s-3)', flexWrap: 'wrap' }}>
          {m.gpus.map((g) => (
            <span key={g.index} className="truncate">
              {g.name}
              {!off && g.tempC != null && ` · ${Math.round(g.tempC)} °C`}
              {!off && g.powerW != null && ` · ${Math.round(g.powerW)} W`}
            </span>
          ))}
          {m.alerts > 0 && <span className="badge" data-status="down">{t('machine.alerts', { n: m.alerts })}</span>}
        </div>
      </div>
    </Link>
  )
}

function PendingMachines({ items }: { items: Machine[] }) {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const { confirm, toast } = useFeedback()
  const decide = async (m: Machine, ok: boolean) => {
    if (ok) {
      const yes = await confirm({ title: t('machines.approveTitle', { name: m.name }), body: t('machines.approveBody', { fp: m.fingerprint }), action: t('machines.approve') })
      if (!yes) return
    }
    await api.post(`/machines/${m.id}/${ok ? 'approve' : 'reject'}`)
    invalidate('/machines')
    invalidate('/review')
    toast({ text: ok ? t('machines.approved', { name: m.name }) : t('machines.rejected', { name: m.name }) })
  }
  return (
    <section className="panel" style={{ marginBottom: 'var(--s-6)' }} aria-labelledby="pending-title">
      <div className="panel__header">
        <h2 className="panel__title" id="pending-title">
          {t('review.approvals')}
        </h2>
      </div>
      {items.map((m) => (
        <div className="tray__item" key={m.id}>
          <StatusDot status="pending" />
          <div style={{ flex: 1, minWidth: 0 }}>
            <div style={{ fontWeight: 500 }}>
              {m.name} <span className="faint">· {m.hostname}</span>
            </div>
            <div className="tray__meta">
              {t('machines.pendingMeta', { os: m.osVersion, when: fmt.rel(m.statusSince) })} · <span className="mono">{m.fingerprint}</span>
            </div>
          </div>
          {isAdmin && (
            <div className="row">
              <button className="btn btn--sm btn--ghost" onClick={() => decide(m, false)}>
                <X /> {t('machines.reject')}
              </button>
              <button className="btn btn--sm" onClick={() => decide(m, true)}>
                <Check /> {t('machines.approve')}
              </button>
            </div>
          )}
        </div>
      ))}
    </section>
  )
}

function EnrollDialog({ onClose }: { onClose: () => void }) {
  const { t, fmt } = useI18n()
  const { toast } = useFeedback()
  const ref = useRef<HTMLDialogElement>(null)
  const [data, setData] = useState<Enrollment | null>(null)
  const [error, setError] = useState(false)
  const [tab, setTab] = useState<'linux' | 'compose'>('linux')
  useEffect(() => {
    ref.current?.showModal()
    api
      .post<Enrollment>('/agents/enroll')
      .then(setData)
      .catch(() => setError(true))
  }, [])
  const copy = async (text: string) => {
    await navigator.clipboard?.writeText(text)
    toast({ text: t('action.copied') })
  }
  return (
    <dialog ref={ref} className="dialog dialog--wide" onClose={onClose} aria-labelledby="enroll-title">
      <div className="dialog__body stack">
        <h2 id="enroll-title">{t('machines.add')}</h2>
        <p>{t('enroll.lead')}</p>
        <Segmented<'linux' | 'compose'>
          label={t('enroll.platform')}
          value={tab}
          onChange={setTab}
          options={[
            { value: 'linux', label: 'Linux' },
            { value: 'compose', label: 'Docker Compose' },
          ]}
        />
        {error ? (
          <ErrorState />
        ) : !data ? (
          <Skeleton h={80} r={10} />
        ) : (
          <>
            <pre className="code-block" style={{ whiteSpace: 'pre-wrap', wordBreak: 'break-all' }}>
              {data.commands[tab]}
            </pre>
            <div className="row">
              <button className="btn btn--sm" onClick={() => copy(data.commands[tab])}>
                <Copy /> {t('action.copy')}
              </button>
              <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
                {t('enroll.expires', { when: fmt.dateTime(data.expiresAt) })}
              </span>
            </div>
            <div className="callout">
              <AlertTriangle />
              <span>{t('enroll.note')}</span>
            </div>
          </>
        )}
      </div>
      <div className="dialog__foot">
        <button className="btn btn--primary" onClick={() => ref.current?.close()}>
          {t('action.close')}
        </button>
      </div>
    </dialog>
  )
}

// ---------------- Detail ----------------

type Tab = 'overview' | 'containers' | 'units' | 'disks' | 'thresholds'

export function MachineDetail({ id, query }: { id: number; query: URLSearchParams }) {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const { toast } = useFeedback()
  const q = useQuery<Machine>(`/machines/${id}`)
  const [tab, setTab] = useState<Tab>((query.get('tab') as Tab) || 'overview')
  const m = q.data
  const back = (
    <Link to="/machines" className="back-link">
      <ArrowLeft /> {t('nav.machines')}
    </Link>
  )
  if (q.error) return <div className="page">{back}<ErrorState error={q.error} onRetry={q.reload} /></div>
  if (!m)
    return (
      <div className="page" aria-busy="true">
        {back}
        <Skeleton w={220} h={28} />
        <div style={{ height: 20 }} />
        <div className="kpis">
          {[0, 1, 2, 3].map((i) => (
            <Skeleton key={i} h={64} r={10} />
          ))}
        </div>
        <Skeleton h={220} r={14} />
      </div>
    )

  const setPower = async (power: Power) => {
    await api.patch(`/machines/${m.id}`, { power })
    q.reload()
    toast({ text: t('settings.saved'), undo: { action: 'machine.update', target: m.name } })
  }

  const tabs: [Tab, Key][] = [
    ['overview', 'machine.tab.overview'],
    ['containers', 'machine.tab.containers'],
    ['units', 'machine.tab.units'],
    ...(m.os === 'linux' ? [['disks', 'machine.tab.disks'] as [Tab, Key]] : []),
    ['thresholds', 'machine.tab.thresholds'],
  ]

  return (
    <div className="page">
      <PageHeader
        back={back}
        title={m.name}
        sub={
          <span className="row" style={{ flexWrap: 'wrap' }}>
            <StatusBadge status={m.status as Status} />
            <span className="faint">
              {machineLine(m, t, fmt.since)} · {m.hostname} · {m.arch}
            </span>
          </span>
        }
        actions={
          isAdmin && (
            <div className="row">
              <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
                {t('machine.power')}
              </span>
              <Segmented<Power>
                label={t('machine.power')}
                value={m.power}
                onChange={setPower}
                options={[
                  { value: 'always', label: t('machine.power.always') },
                  { value: 'intermittent', label: t('machine.power.intermittent') },
                ]}
              />
            </div>
          )
        }
      />
      {m.status === 'off' && (
        <div className="explain" data-status="off">
          <AlertTriangle />
          <div>
            <div>{m.power === 'intermittent' ? t('machine.offNormal') : t('machine.offAlert')}</div>
            <div className="faint" style={{ fontSize: 'var(--text-sm)' }}>
              {t('machine.lastSeen', { when: fmt.rel(m.lastSeen) })}
            </div>
          </div>
        </div>
      )}
      <div className="filter-tabs" role="tablist" aria-label={m.name} style={{ marginBottom: 'var(--s-4)' }}>
        {tabs.map(([k, label]) => (
          <button key={k} role="tab" aria-selected={tab === k} aria-pressed={tab === k} onClick={() => setTab(k)}>
            {t(label)}
          </button>
        ))}
      </div>
      {tab === 'overview' && <Overview m={m} />}
      {tab === 'containers' && <ContainerList machineId={m.id} />}
      {tab === 'units' && <UnitList m={m} />}
      {tab === 'disks' && <DiskList m={m} />}
      {tab === 'thresholds' && <Thresholds m={m} />}
    </div>
  )
}

function Overview({ m }: { m: Machine }) {
  const { t, fmt } = useI18n()
  const [range, setRange] = useState<Range>('24h')
  const keys = ['cpu', 'mem', 'cpuTemp', ...m.gpus.flatMap((g) => [`gpu${g.index}.busy`, `gpu${g.index}.mem`, `gpu${g.index}.power`, `gpu${g.index}.temp`]), 'netRx', 'netTx']
  const series = useQuery<MetricSeries>(`/machines/${m.id}/metrics?range=${range}&metrics=${keys.join(',')}`)
  const pick = (k: string) => (series.data?.points ?? []).map((p) => ({ t: p.t, v: p.v[k] ?? null }))
  const off = m.status === 'off'

  const charts: { key: string; label: string; format: (v: number) => string; max?: number }[] = [
    { key: 'cpu', label: 'CPU', format: (v) => `${Math.round(v)} %`, max: 100 },
    { key: 'mem', label: 'RAM', format: (v) => `${Math.round(v)} %`, max: 100 },
    ...m.gpus.flatMap((g) => [
      { key: `gpu${g.index}.busy`, label: t('machine.gpuBusy', { name: g.name }), format: (v: number) => `${Math.round(v)} %`, max: 100 },
      { key: `gpu${g.index}.mem`, label: g.vendor === 'amd' && g.gttTotal ? t('machine.gpuMemShared', { name: g.name }) : t('machine.gpuMem', { name: g.name }), format: (v: number) => `${Math.round(v)} %`, max: 100 },
      { key: `gpu${g.index}.power`, label: t('machine.gpuPower', { name: g.name }), format: (v: number) => `${Math.round(v)} W` },
      { key: `gpu${g.index}.temp`, label: t('machine.gpuTemp', { name: g.name }), format: (v: number) => `${Math.round(v)} °C` },
    ]),
    { key: 'cpuTemp', label: t('machine.cpuTemp'), format: (v) => `${Math.round(v)} °C` },
    { key: 'netRx', label: t('machine.netIn'), format: (v) => fmt.rate(v) },
  ]

  return (
    <>
      <div className="kpis">
        <Kpi label="CPU" value={off ? '—' : pct(m.cpu.pct)} sub={m.cpu.load1 != null && !off ? t('machine.load', { v: m.cpu.load1.toFixed(2) }) : `${m.cpu.cores} ${t('machine.cores')}`} />
        <Kpi label="RAM" value={off ? '—' : pct(m.mem.pct)} sub={`${fmt.bytes(m.mem.usedBytes)} / ${fmt.bytes(m.mem.totalBytes)}`} />
        <Kpi label="Swap" value={off ? '—' : pct(m.swap.pct)} sub={fmt.bytes(m.swap.totalBytes)} />
        <Kpi label={t('machine.uptime')} value={off || m.uptimeSeconds == null ? '—' : fmt.dur(m.uptimeSeconds * 1000)} sub={`${t('machine.agent')} ${m.agentVersion}`} />
      </div>
      {m.gpus.map((g) => (
        <GpuPanel key={g.index} g={g} off={off} />
      ))}
      <section className="panel" style={{ marginBottom: 'var(--s-4)' }}>
        <div className="panel__header">
          <h2 className="panel__title">{t('machine.disks')}</h2>
        </div>
        <div className="panel__body meters" style={{ gridTemplateColumns: 'repeat(auto-fill, minmax(200px, 1fr))' }}>
          {m.disks.map((d) => (
            <div key={d.mount}>
              <Meter label={d.mount} value={off ? null : d.pct} />
              <div className="faint num" style={{ fontSize: 'var(--text-xs)', marginTop: 4 }}>
                {fmt.bytes(d.usedBytes)} / {fmt.bytes(d.totalBytes)}
                {!off && d.readBps != null && ` · ↓ ${fmt.rate(d.readBps)} ↑ ${fmt.rate(d.writeBps)}`}
              </div>
            </div>
          ))}
        </div>
      </section>
      <section className="panel" aria-labelledby="hist-title">
        <div className="panel__header" style={{ flexWrap: 'wrap' }}>
          <h2 className="panel__title" id="hist-title">
            {t('machine.history')}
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
        <div className="panel__body chart-grid">
          {series.error ? (
            <ErrorState error={series.error} onRetry={series.reload} />
          ) : !series.data ? (
            [0, 1, 2, 3].map((i) => <Skeleton key={i} h={180} r={8} />)
          ) : (
            charts.map((c) => (
              <div key={c.key}>
                <div className="field__label" style={{ marginBottom: 6 }}>
                  {c.label}
                </div>
                <SeriesChart points={pick(c.key)} format={c.format} max={c.max} label={c.label} range={range} />
              </div>
            ))
          )}
        </div>
      </section>
    </>
  )
}

export function Kpi({ label, value, sub }: { label: string; value: string; sub?: string }) {
  return (
    <div className="kpi">
      <div className="kpi__label">{label}</div>
      <div className="kpi__value">{value}</div>
      {sub && (
        <div className="faint num" style={{ fontSize: 'var(--text-xs)', marginTop: 2 }}>
          {sub}
        </div>
      )}
    </div>
  )
}

function GpuPanel({ g, off }: { g: Gpu; off: boolean }) {
  const { t, fmt } = useI18n()
  const shared = g.vendor === 'amd' && g.gttTotal != null
  return (
    <section className="panel" style={{ marginBottom: 'var(--s-4)' }} aria-label={g.name}>
      <div className="panel__header">
        <Cpu size={16} className="muted" />
        <h2 className="panel__title">{g.name}</h2>
        <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
          {g.vendor === 'amd' ? 'amdgpu · sysfs' : 'NVML'}
        </span>
        <span className="spacer" />
        {g.stale && !off && (
          <span className="badge" data-status="degraded" title={t('machine.staleHint')}>
            {t('machine.stale')}
          </span>
        )}
      </div>
      <div className="panel__body">
        <div className="kpis kpis--flat" style={{ marginBottom: 'var(--s-3)' }}>
          <Kpi label={t('machine.gpuUse')} value={off ? '—' : pct(g.busyPct)} />
          <Kpi label={t('machine.power.w')} value={off || g.powerW == null ? '—' : `${Math.round(g.powerW)} W`} />
          <Kpi label={t('machine.temp')} value={off || g.tempC == null ? '—' : `${Math.round(g.tempC)} °C`} />
          <Kpi label={shared ? t('machine.gpuMemShortShared') : t('machine.gpuMemShort')} value={off ? '—' : pct(gpuMemPct(g))} />
        </div>
        <div className="meters" style={{ gridTemplateColumns: shared ? 'repeat(2, 1fr)' : '1fr' }}>
          <div>
            <Meter label="VRAM" value={off || !g.vramTotal ? null : ((g.vramUsed ?? 0) / g.vramTotal) * 100} />
            <div className="faint num" style={{ fontSize: 'var(--text-xs)', marginTop: 4 }}>
              {fmt.bytes(g.vramUsed)} / {fmt.bytes(g.vramTotal)}
            </div>
          </div>
          {shared && (
            <div>
              <Meter label={t('machine.gtt')} value={off || !g.gttTotal ? null : ((g.gttUsed ?? 0) / g.gttTotal) * 100} />
              <div className="faint num" style={{ fontSize: 'var(--text-xs)', marginTop: 4 }}>
                {fmt.bytes(g.gttUsed)} / {fmt.bytes(g.gttTotal)}
              </div>
            </div>
          )}
        </div>
      </div>
    </section>
  )
}

// ---------------- Containers ----------------

const STATE_STATUS: Record<Container['state'], Status> = {
  running: 'up',
  exited: 'down',
  dead: 'down',
  restarting: 'degraded',
  paused: 'paused',
  created: 'unknown',
}
export function containerStatus(c: Container): Status {
  if (c.state === 'running' && c.health === 'unhealthy') return 'down'
  if (c.state === 'running' && c.health === 'starting') return 'degraded'
  return STATE_STATUS[c.state]
}

export function useContainerActions() {
  const { t } = useI18n()
  const { confirm, toast } = useFeedback()
  return async (c: Container, action: 'start' | 'stop' | 'restart') => {
    if (action !== 'start') {
      const ok = await confirm({
        title: t(`container.${action}Title` as Key, { name: c.name }),
        body: t(`container.${action}Body` as Key),
        action: t(`container.${action}` as Key),
        danger: action === 'stop',
      })
      if (!ok) return
    }
    try {
      await act(`/containers/${encodeURIComponent(c.id)}/${action}`)
      invalidate('/containers')
      invalidate('/machines')
      toast({ text: t(`container.${action}Done` as Key, { name: c.name }) })
    } catch (e) {
      toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
    }
  }
}

type SortCol = 'name' | 'cpu' | 'mem'
type Sort = { col: SortCol; dir: 'asc' | 'desc' } | null
const sortKey = 'farranest.containers.sort'

/** Container table order, as Beszel does it: the chosen column is remembered across visits. */
function useContainerSort(): [Sort, (col: SortCol) => void] {
  const [sort, setSort] = useState<Sort>(() => {
    try {
      const v = JSON.parse(localStorage.getItem(sortKey) ?? 'null') as Sort
      return v && ['name', 'cpu', 'mem'].includes(v.col) && ['asc', 'desc'].includes(v.dir) ? v : null
    } catch {
      return null
    }
  })
  useEffect(() => {
    if (sort) localStorage.setItem(sortKey, JSON.stringify(sort))
    else localStorage.removeItem(sortKey)
  }, [sort])
  // Numbers start with the largest, names with A; a third click goes back to the default order.
  const next = (col: SortCol) =>
    setSort((cur) => {
      const first = col === 'name' ? 'asc' : 'desc'
      if (!cur || cur.col !== col) return { col, dir: first }
      if (cur.dir === first) return { col, dir: first === 'asc' ? 'desc' : 'asc' }
      return null
    })
  return [sort, next]
}

function compareContainers(a: Container, b: Container, sort: Sort): number {
  if (!sort) return 0
  if (sort.col === 'name') return (sort.dir === 'asc' ? 1 : -1) * a.name.localeCompare(b.name)
  const va = sort.col === 'cpu' ? a.cpuPct : a.memBytes
  const vb = sort.col === 'cpu' ? b.cpuPct : b.memBytes
  // Containers without a figure (stopped) always go last.
  if (va == null || vb == null) return va == null && vb == null ? 0 : va == null ? 1 : -1
  return sort.dir === 'asc' ? va - vb : vb - va
}

function SortHeader({ col, sort, onSort, align, children }: { col: SortCol; sort: Sort; onSort: (col: SortCol) => void; align?: 'right'; children: ReactNode }) {
  const dir = sort?.col === col ? sort.dir : null
  const Arrow = dir === 'asc' ? ChevronUp : ChevronDown
  return (
    <th aria-sort={dir === 'asc' ? 'ascending' : dir === 'desc' ? 'descending' : 'none'} style={align ? { textAlign: align } : undefined}>
      <button type="button" className={`th-sort${dir ? ' is-active' : ''}${align === 'right' ? ' th-sort--right' : ''}`} onClick={() => onSort(col)}>
        {children}
        <Arrow aria-hidden="true" />
      </button>
    </th>
  )
}

function ContainerList({ machineId }: { machineId: number }) {
  const { t, fmt } = useI18n()
  const { can } = useSession()
  const { readOnly, note } = useReadOnly()
  const roTitle = readOnly ? note : undefined
  const q = useQuery<Container[]>(`/containers?machine=${machineId}`)
  const [filter, setFilter] = useState('')
  const [sort, setSort] = useContainerSort()
  const run = useContainerActions()
  const shown = useMemo(() => {
    const f = filter.trim().toLowerCase()
    const rank = (c: Container) => ({ down: 0, degraded: 1, unknown: 2, paused: 3, up: 4 })[containerStatus(c) as 'up'] ?? 2
    const list = (q.data ?? []).filter((c) => !f || c.name.toLowerCase().includes(f) || c.image.toLowerCase().includes(f))
    return list.sort((a, b) => compareContainers(a, b, sort) || rank(a) - rank(b) || a.name.localeCompare(b.name))
  }, [q.data, filter, sort])
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (!q.data) return <Skeleton h={240} r={14} />
  if (q.data.length === 0) return <div className="panel"><EmptyState icon={<Box />} title={t('container.emptyTitle')} body={t('container.emptyBody')} /></div>
  return (
    <>
      <div className="toolbar">
        <div className="search-input" style={{ marginLeft: 0 }}>
          <Search />
          <input className="input" type="search" placeholder={t('container.search')} aria-label={t('container.search')} value={filter} onChange={(e) => setFilter(e.target.value)} />
        </div>
        <span className="faint">{t('container.count', { n: q.data.length, r: q.data.filter((c) => c.state === 'running').length })}</span>
      </div>
      <div className="panel table-wrap">
        <table className="table">
          <thead>
            <tr>
              <SortHeader col="name" sort={sort} onSort={setSort}>
                {t('container.name')}
              </SortHeader>
              <th>{t('container.state')}</th>
              <SortHeader col="cpu" sort={sort} onSort={setSort} align="right">
                CPU
              </SortHeader>
              <SortHeader col="mem" sort={sort} onSort={setSort} align="right">
                RAM
              </SortHeader>
              <th style={{ textAlign: 'right' }}>{t('container.restarts')}</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {shown.map((c) => (
              <tr key={c.id}>
                <td style={{ minWidth: 200 }}>
                  <Link to={`/containers/${encodeURIComponent(c.id)}`} style={{ color: 'var(--text)', fontWeight: 500, textDecoration: 'none' }}>
                    {c.name}
                  </Link>
                  <div className="faint mono truncate" style={{ maxWidth: 320 }}>
                    {c.image}
                  </div>
                </td>
                <td>
                  <span className="row">
                    <StatusDot status={containerStatus(c)} />
                    {t(`cstate.${c.state}` as Key)}
                    {c.health && <span className="faint">· {t(`health.${c.health}` as Key)}</span>}
                  </span>
                </td>
                <td className="num" style={{ textAlign: 'right' }}>
                  {c.cpuPct == null ? '—' : `${c.cpuPct.toFixed(1)} %`}
                </td>
                <td className="num" style={{ textAlign: 'right' }}>
                  {fmt.bytes(c.memBytes)}
                </td>
                <td className="num" style={{ textAlign: 'right' }}>
                  {c.restartCount}
                </td>
                <td style={{ textAlign: 'right' }}>
                  <Menu
                    label={t('container.menu', { name: c.name })}
                    trigger={<MoreHorizontal />}
                    items={[
                      { label: t('container.logs'), icon: <ScrollText />, href: `#/containers/${encodeURIComponent(c.id)}` },
                      ...(can('restart')
                        ? c.state === 'running'
                          ? [
                              { label: t('container.restart'), icon: <RotateCw />, onSelect: () => run(c, 'restart'), disabled: readOnly, title: roTitle },
                              { label: t('container.stop'), icon: <Square />, onSelect: () => run(c, 'stop'), danger: !readOnly, disabled: readOnly, title: roTitle },
                            ]
                          : [{ label: t('container.start'), icon: <Play />, onSelect: () => run(c, 'start'), disabled: readOnly, title: roTitle }]
                        : []),
                    ]}
                  />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </>
  )
}

export function ContainerDetail({ id }: { id: string }) {
  const { t, fmt } = useI18n()
  const { can } = useSession()
  const { lock } = useReadOnly()
  const q = useQuery<Container>(`/containers/${encodeURIComponent(id)}`)
  const run = useContainerActions()
  const c = q.data
  const back = (
    <Link to={c ? `/machines/${c.machineId}?tab=containers` : '/machines'} className="back-link">
      <ArrowLeft /> {t('machine.tab.containers')}
    </Link>
  )
  if (q.error) return <div className="page">{back}<ErrorState error={q.error} onRetry={q.reload} /></div>
  if (!c)
    return (
      <div className="page" aria-busy="true">
        {back}
        <Skeleton w={220} h={28} />
        <div style={{ height: 20 }} />
        <Skeleton h={360} r={14} />
      </div>
    )
  return (
    <div className="page">
      <PageHeader
        back={back}
        title={c.name}
        sub={
          <span className="row" style={{ flexWrap: 'wrap' }}>
            <StatusBadge status={containerStatus(c)} />
            <span className="mono faint truncate">{c.image}</span>
          </span>
        }
        actions={
          can('restart') && (
            <>
              {c.state === 'running' ? (
                <>
                  <button className="btn" onClick={() => run(c, 'restart')} {...lock}>
                    <RotateCw /> {t('container.restart')}
                  </button>
                  <button className="btn" onClick={() => run(c, 'stop')} {...lock}>
                    <Square /> {t('container.stop')}
                  </button>
                </>
              ) : (
                <button className="btn btn--primary" onClick={() => run(c, 'start')} {...lock}>
                  <Play /> {t('container.start')}
                </button>
              )}
            </>
          )
        }
      />
      <div className="kpis">
        <Kpi label="CPU" value={c.cpuPct == null ? '—' : `${c.cpuPct.toFixed(1)} %`} />
        <Kpi label="RAM" value={fmt.bytes(c.memBytes)} sub={c.memLimitBytes ? `${t('container.limit')} ${fmt.bytes(c.memLimitBytes)}` : undefined} />
        <Kpi label={t('container.net')} value={`↓ ${fmt.rate(c.netRxBps)}`} sub={`↑ ${fmt.rate(c.netTxBps)}`} />
        <Kpi label={t('container.restarts')} value={String(c.restartCount)} sub={c.startedAt ? t('container.startedAt', { when: fmt.rel(c.startedAt) }) : undefined} />
      </div>
      <div className="row faint" style={{ flexWrap: 'wrap', marginBottom: 'var(--s-4)', fontSize: 'var(--text-sm)' }}>
        {c.composeProject && (
          <span>
            {t('container.compose')}: <span className="mono">{c.composeProject}/{c.composeService}</span>
          </span>
        )}
        {c.ports.length > 0 && (
          <span>
            · {t('container.ports')}: <span className="mono">{c.ports.join(', ')}</span>
          </span>
        )}
        {c.monitorId && (
          <Link to={`/uptime/${c.monitorId}`}>· {t('home.viewUptime')}</Link>
        )}
        <span>· {t('container.gitops')}</span>
      </div>
      {can('logs') ? <LogViewer path={`/containers/${encodeURIComponent(c.id)}/logs`} live /> : <ErrorState error={new ApiError(403, { error: 'forbidden' })} />}
    </div>
  )
}

// ---------------- Logs ----------------

interface LogLine {
  t?: string | number
  stream?: 'stdout' | 'stderr'
  line: string
}

function asLine(d: unknown): LogLine {
  if (typeof d === 'string') return { line: d }
  const o = d as Partial<LogLine> & { text?: string; message?: string }
  return { t: o.t, stream: o.stream, line: o.line ?? o.text ?? o.message ?? '' }
}

/** Logs are untrusted text: rendered as plain text only, never as HTML or links. */
export function LogViewer({ path, live }: { path: string; live?: boolean }) {
  const { t, fmt } = useI18n()
  const [q, setQ] = useState('')
  const [applied, setApplied] = useState('')
  const [lines, setLines] = useState<LogLine[]>([])
  const [paused, setPaused] = useState(false)
  const [state, setState] = useState<'loading' | 'ok' | 'error'>('loading')
  const box = useRef<HTMLDivElement>(null)
  const stick = useRef(true)
  const pausedRef = useRef(paused)
  pausedRef.current = paused

  useEffect(() => {
    const id = window.setTimeout(() => setApplied(q), 300)
    return () => window.clearTimeout(id)
  }, [q])

  useEffect(() => {
    let closed = false
    let close = () => {}
    setState('loading')
    api
      .get<{ lines: unknown[] }>(`${path}?lines=300${applied ? `&q=${encodeURIComponent(applied)}` : ''}`)
      .then((r) => {
        if (closed) return
        setLines(r.lines.map(asLine))
        setState('ok')
        if (!live) return
        close = stream(`${path}/stream${applied ? `?q=${encodeURIComponent(applied)}` : ''}`, (d) => {
          if (pausedRef.current) return
          setLines((ls) => [...ls.slice(-1999), asLine(d)])
        })
      })
      .catch(() => !closed && setState('error'))
    return () => {
      closed = true
      close()
    }
  }, [path, applied, live])

  useEffect(() => {
    if (stick.current && box.current) box.current.scrollTop = box.current.scrollHeight
  }, [lines])

  const mark = (text: string) => {
    if (!applied) return text
    const parts: ReactNode[] = []
    const lower = text.toLowerCase()
    const needle = applied.toLowerCase()
    let i = 0
    let at = lower.indexOf(needle)
    while (at !== -1) {
      parts.push(text.slice(i, at), <mark key={at}>{text.slice(at, at + needle.length)}</mark>)
      i = at + needle.length
      at = lower.indexOf(needle, i)
    }
    parts.push(text.slice(i))
    return parts
  }

  return (
    <section className="panel" aria-labelledby="logs-title">
      <div className="panel__header" style={{ flexWrap: 'wrap' }}>
        <h2 className="panel__title" id="logs-title">
          {t('container.logs')}
        </h2>
        {live && (
          <span className="badge" data-status={paused ? 'paused' : 'up'}>
            {paused ? t('logs.paused') : t('logs.live')}
          </span>
        )}
        <span className="spacer" />
        <div className="search-input" style={{ width: 240 }}>
          <Search />
          <input className="input" type="search" placeholder={t('logs.search')} aria-label={t('logs.search')} value={q} onChange={(e) => setQ(e.target.value)} />
        </div>
        {live && (
          <button className="btn btn--sm" onClick={() => setPaused((p) => !p)} aria-pressed={paused}>
            {paused ? <Play /> : <Pause />} {paused ? t('logs.resume') : t('logs.pause')}
          </button>
        )}
      </div>
      <div
        className="logs"
        ref={box}
        tabIndex={0}
        role="log"
        aria-live="off"
        aria-label={t('container.logs')}
        onScroll={(e) => {
          const el = e.currentTarget
          stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24
        }}
      >
        {state === 'loading' && <Skeleton h={200} r={8} />}
        {state === 'error' && <ErrorState />}
        {state === 'ok' && lines.length === 0 && <p className="faint">{applied ? t('logs.noMatch', { q: applied }) : t('logs.empty')}</p>}
        {lines.map((l, i) => (
          <div key={i} className="logs__line" data-stream={l.stream}>
            {l.t != null && <span className="logs__t">{fmt.time(l.t, true)}</span>}
            <span>{mark(l.line)}</span>
          </div>
        ))}
      </div>
      <div className="panel__foot faint" style={{ fontSize: 'var(--text-xs)' }}>
        {t('logs.untrusted')}
      </div>
    </section>
  )
}

// ---------------- systemd ----------------

const UNIT_STATUS: Record<Unit['activeState'], Status> = {
  active: 'up',
  inactive: 'off',
  failed: 'down',
  activating: 'degraded',
  deactivating: 'degraded',
  reloading: 'degraded',
}

function UnitList({ m }: { m: Machine }) {
  const { t, fmt } = useI18n()
  const { can } = useSession()
  const { lock } = useReadOnly()
  const { confirm, toast } = useFeedback()
  const q = useQuery<Unit[]>(`/machines/${m.id}/units`)
  const [open, setOpen] = useState<string | null>(null)
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (!q.data) return <Skeleton h={200} r={14} />
  if (q.data.length === 0) return <div className="panel"><EmptyState icon={<Server />} title={t('unit.emptyTitle')} body={t('unit.emptyBody')} /></div>

  const restart = async (u: Unit) => {
    const ok = await confirm({ title: t('unit.restartTitle', { name: u.name }), body: t('unit.restartBody'), action: t('container.restart') })
    if (!ok) return
    try {
      await act(`/machines/${m.id}/units/${encodeURIComponent(u.name)}/restart`)
      q.reload()
      toast({ text: t('container.restartDone', { name: u.name }) })
    } catch (e) {
      toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
    }
  }

  return (
    <>
      <p className="muted" style={{ marginBottom: 'var(--s-3)', fontSize: 'var(--text-sm)' }}>
        {t('unit.intro')}
      </p>
      <div className="panel table-wrap" style={{ marginBottom: 'var(--s-4)' }}>
        <table className="table">
          <thead>
            <tr>
              <th>{t('unit.name')}</th>
              <th>{t('container.state')}</th>
              <th>{t('container.ports')}</th>
              <th style={{ textAlign: 'right' }}>{t('container.restarts')}</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {q.data.map((u) => (
              <tr key={u.name}>
                <td>
                  <span className="mono">{u.name}</span>
                  <div className="faint">{u.description}</div>
                </td>
                <td>
                  <span className="row">
                    <StatusDot status={UNIT_STATUS[u.activeState]} />
                    {u.activeState} <span className="faint">({u.subState})</span>
                  </span>
                  {u.since && <div className="faint">{fmt.rel(u.since)}</div>}
                </td>
                <td className="mono">{u.ports.join(', ') || '—'}</td>
                <td className="num" style={{ textAlign: 'right' }}>
                  {u.restarts}
                </td>
                <td style={{ textAlign: 'right', whiteSpace: 'nowrap' }}>
                  {can('logs') && (
                    <button className="btn btn--sm btn--ghost" onClick={() => setOpen(open === u.name ? null : u.name)} aria-expanded={open === u.name}>
                      <ScrollText /> {t('unit.journal')}
                    </button>
                  )}
                  {can('restart') && (
                    <button
                      className="btn btn--sm btn--ghost"
                      disabled={!u.restartable}
                      title={u.restartable ? undefined : t('unit.notRestartable')}
                      onClick={() => restart(u)}
                      {...lock}
                    >
                      <RotateCw /> {t('container.restart')}
                    </button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {open && <LogViewer key={open} path={`/machines/${m.id}/units/${encodeURIComponent(open)}/logs`} />}
    </>
  )
}

// ---------------- Disks (SMART) ----------------

// Marketing capacity (decimal), as printed on the disk: «2 TB», not «1.8 TB».
function capacity(n: number) {
  if (n >= 1e12) return `${+(n / 1e12).toFixed(n >= 1e13 ? 0 : 1)} TB`
  return `${Math.round(n / 1e9)} GB`
}

// Counters shown under each disk, in this order; the hub warns when the
// first six rise.
const SMART_COUNTERS: [string, Key][] = [
  ['reallocated', 'smart.c.reallocated'],
  ['pending', 'smart.c.pending'],
  ['uncorrectable', 'smart.c.uncorrectable'],
  ['reportedUncorrect', 'smart.c.reportedUncorrect'],
  ['mediaErrors', 'smart.c.mediaErrors'],
  ['crc', 'smart.c.crc'],
  ['errorLog', 'smart.c.errorLog'],
  ['unsafeShutdowns', 'smart.c.unsafeShutdowns'],
]

function DiskList({ m }: { m: Machine }) {
  const { t } = useI18n()
  const [range, setRange] = useState<Range>('24h')
  const q = useQuery<SmartView>(`/machines/${m.id}/smart?range=${range}`)
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (!q.data) return <Skeleton h={240} r={14} />
  const { disks, errors } = q.data
  return (
    <>
      {errors.length > 0 && (
        <div className="explain" data-status="degraded">
          <AlertTriangle />
          <div>
            <div>{t('smart.errors')}</div>
            {errors.map((e) => (
              <div key={e} className="faint mono" style={{ fontSize: 'var(--text-sm)' }}>
                {e}
              </div>
            ))}
          </div>
        </div>
      )}
      {disks.length === 0 ? (
        errors.length === 0 && <div className="panel"><EmptyState icon={<HardDrive />} title={t('smart.emptyTitle')} body={t('smart.emptyBody')} /></div>
      ) : (
        <>
          <div className="row" style={{ marginBottom: 'var(--s-3)', flexWrap: 'wrap' }}>
            <p className="muted" style={{ fontSize: 'var(--text-sm)', margin: 0, flex: '1 1 320px' }}>
              {t('smart.intro')}
            </p>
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
          {disks.map((d) => (
            <DiskPanel key={d.id} d={d} range={range} />
          ))}
        </>
      )}
    </>
  )
}

function DiskPanel({ d, range }: { d: SmartDisk; range: Range }) {
  const { t, fmt } = useI18n()
  const kind = d.type === 'nvme' ? 'NVMe' : d.type === 'mmc' ? 'eMMC' : d.rotationRpm ? `HDD ${d.rotationRpm} rpm` : 'SSD'
  const bad = d.status === 'down' || d.status === 'degraded'
  const c = d.counters
  const life =
    c.percentUsed != null
      ? { label: t('smart.used'), value: `${c.percentUsed} %`, sub: c.spare != null ? t('smart.spare', { v: c.spare, min: c.spareThreshold ?? '—' }) : undefined }
      : c.lifeTimeA != null
        ? { label: t('smart.used'), value: d.attributes[0]?.raw ?? '—', sub: t('smart.eol', { v: d.attributes.find((a) => a.name === 'Pre-EOL Info')?.raw ?? '—' }) }
        : { label: t('smart.cycles'), value: d.powerCycles == null ? '—' : fmt.int(d.powerCycles), sub: undefined }
  const counters = SMART_COUNTERS.filter(([k]) => c[k] != null)
  const temps = d.history.map((p) => ({ t: p.t, v: p.tempC }))
  return (
    <section className="panel" style={{ marginBottom: 'var(--s-4)' }} aria-label={d.model}>
      <div className="panel__header" style={{ flexWrap: 'wrap' }}>
        <HardDrive size={16} className="muted" />
        <h2 className="panel__title">{d.model}</h2>
        <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
          <span className="mono">{d.device}</span> · {kind} · {capacity(d.capacityBytes)}
        </span>
        <span className="spacer" />
        {d.status === 'up' ? (
          <span className="badge" data-status="up">
            <span className="dot" data-status="up" aria-hidden="true" />
            {t('smart.healthy')}
          </span>
        ) : (
          <StatusBadge status={d.status} />
        )}
      </div>
      <div className="panel__body">
        {bad && d.message && (
          <div className="explain" data-status={d.status}>
            <AlertTriangle />
            <div style={{ fontSize: 'var(--text-sm)' }}>{d.message}</div>
          </div>
        )}
        <div className="kpis kpis--flat" style={{ marginBottom: 'var(--s-3)' }}>
          <Kpi label={t('machine.temp')} value={d.tempC == null ? '—' : `${Math.round(d.tempC)} °C`} sub={d.warnings?.includes('temperature') ? t('smart.tempWarning') : undefined} />
          <Kpi label={t('smart.hours')} value={d.powerOnHours == null ? '—' : `${fmt.int(d.powerOnHours)} h`} sub={d.powerOnHours == null ? undefined : t('smart.years', { v: fmt.num(d.powerOnHours / 8766) })} />
          <Kpi label={life.label} value={life.value} sub={life.sub} />
          <Kpi label={t('smart.selfTest')} value={d.selfTest ? (d.selfTest.passed ? t('smart.passed') : d.selfTest.result) : '—'} sub={d.selfTest ? `${d.selfTest.type}${d.selfTest.hours != null ? ` · ${fmt.int(d.selfTest.hours)} h` : ''}` : undefined} />
        </div>
        {counters.length > 0 && (
          <dl className="smart-counters">
            {counters.map(([k, label]) => (
              <div key={k}>
                <dt>{t(label)}</dt>
                <dd className="num">{fmt.int(c[k])}</dd>
              </div>
            ))}
          </dl>
        )}
        {temps.some((p) => p.v != null) && (
          <div style={{ marginTop: 'var(--s-3)' }}>
            <div className="field__label" style={{ marginBottom: 6 }}>
              {t('machine.temp')}
            </div>
            <SeriesChart points={temps} format={(v) => `${Math.round(v)} °C`} label={`${d.model}: ${t('machine.temp')}`} range={range} height={120} />
          </div>
        )}
        <div className="faint" style={{ fontSize: 'var(--text-xs)', marginTop: 'var(--s-3)' }}>
          {t('smart.meta', { serial: d.serial || '—', fw: d.firmware || '—', when: fmt.rel(d.updatedAt) })}
        </div>
        {d.attributes.length > 0 && (
          <details className="smart-attrs">
            <summary>
              {t('smart.attributes')} <span className="faint num">{d.attributes.length}</span>
            </summary>
            <div className="table-wrap">
              <table className="table">
                <thead>
                  <tr>
                    {d.type !== 'nvme' && d.type !== 'mmc' && <th className="num">ID</th>}
                    <th>{t('smart.attr')}</th>
                    {d.type !== 'nvme' && d.type !== 'mmc' && (
                      <>
                        <th className="num">{t('smart.value')}</th>
                        <th className="num">{t('smart.worst')}</th>
                        <th className="num">{t('smart.thresh')}</th>
                      </>
                    )}
                    <th>{t('smart.raw')}</th>
                  </tr>
                </thead>
                <tbody>
                  {d.attributes.map((a, i) => (
                    <tr key={`${a.id ?? ''}-${a.name}-${i}`} data-failing={a.failing || undefined}>
                      {d.type !== 'nvme' && d.type !== 'mmc' && <td className="num faint">{a.id}</td>}
                      <td className="mono">
                        {a.name}
                        {a.failing && (
                          <span className="badge" data-status={a.failing === 'now' ? 'down' : 'degraded'} style={{ marginLeft: 6 }}>
                            {t(a.failing === 'now' ? 'smart.failingNow' : 'smart.failingPast')}
                          </span>
                        )}
                      </td>
                      {d.type !== 'nvme' && d.type !== 'mmc' && (
                        <>
                          <td className="num">{a.value ?? '—'}</td>
                          <td className="num">{a.worst ?? '—'}</td>
                          <td className="num">{a.thresh ?? '—'}</td>
                        </>
                      )}
                      <td className="mono">{a.raw}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </details>
        )}
      </div>
    </section>
  )
}

// ---------------- Thresholds ----------------

function Thresholds({ m }: { m: Machine }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { toast } = useFeedback()
  const q = useQuery<Threshold[]>(`/machines/${m.id}/thresholds`)
  const [draft, setDraft] = useState<Threshold[] | null>(null)
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    if (q.data) setDraft(q.data)
  }, [q.data])
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (!draft) return <Skeleton h={200} r={14} />
  const set = (i: number, patch: Partial<Threshold>) => setDraft((d) => d && d.map((x, k) => (k === i ? { ...x, ...patch } : x)))
  const save = async () => {
    setBusy(true)
    try {
      await api.put(`/machines/${m.id}/thresholds`, draft)
      q.reload()
      toast({ text: t('settings.saved'), undo: { action: 'thresholds.update', target: m.name } })
    } catch {
      toast({ text: t('error.generic.title'), tone: 'error' })
    } finally {
      setBusy(false)
    }
  }
  const unit = (metric: string) => (/temp/i.test(metric) ? '°C' : '%')
  return (
    <>
      <p className="muted" style={{ marginBottom: 'var(--s-3)', fontSize: 'var(--text-sm)', maxWidth: '70ch' }}>
        {t('threshold.intro')}
      </p>
      <div className="panel table-wrap">
        <table className="table">
          <thead>
            <tr>
              <th>{t('threshold.metric')}</th>
              <th>{t('threshold.above')}</th>
              <th>{t('threshold.window')}</th>
              <th>{t('threshold.severity')}</th>
              <th>{t('container.state')}</th>
              <th>{t('threshold.on')}</th>
            </tr>
          </thead>
          <tbody>
            {draft.map((th, i) => (
              <tr key={th.id}>
                <td>
                  {t(`metric.${th.metric}` as Key)}
                  {th.target && <span className="faint mono"> {th.target}</span>}
                </td>
                <td>
                  <span className="row">
                    <input className="input num" type="number" style={{ width: 80 }} disabled={!isAdmin} aria-label={t('threshold.above')} value={th.above} onChange={(e) => set(i, { above: Number(e.target.value) })} />
                    <span className="faint">{unit(th.metric)}</span>
                  </span>
                </td>
                <td>
                  <span className="row">
                    <input className="input num" type="number" min={1} style={{ width: 72 }} disabled={!isAdmin} aria-label={t('threshold.window')} value={th.window} onChange={(e) => set(i, { window: Number(e.target.value) })} />
                    <span className="faint">min</span>
                  </span>
                </td>
                <td>{th.severity === 'critical' ? t('threshold.critical') : t('threshold.warning')}</td>
                <td>
                  <StatusBadge status={th.status} />
                </td>
                <td>
                  <Switch checked={th.enabled} disabled={!isAdmin} onChange={(v) => set(i, { enabled: v })} label={t('threshold.on')} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {isAdmin && (
        <div className="row" style={{ justifyContent: 'flex-end', marginTop: 'var(--s-3)' }}>
          <button className="btn btn--primary" onClick={save} disabled={busy} aria-busy={busy}>
            {t('action.save')}
          </button>
        </div>
      )}
    </>
  )
}
