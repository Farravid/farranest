import { useEffect, useMemo, useRef, useState, type KeyboardEvent, type PointerEvent } from 'react'
import type { Heartbeat, HistoryPoint, Range, Status } from '../api/types'
import { useI18n, type Key } from '../i18n'
import { bucket, domain, gapBreaks, halfStep, ms, nearest, type Sample } from '../lib/timeScale'

export function Sparkline({ values, width = 64, height = 20, tone }: { values: number[]; width?: number; height?: number; tone?: 'accent' }) {
  if (values.length < 2) return <svg className="spark" width={width} height={height} aria-hidden="true" />
  const max = Math.max(...values)
  const min = Math.min(...values)
  const span = max - min || 1
  const step = width / (values.length - 1)
  const d = values
    .map((v, i) => `${i ? 'L' : 'M'}${(i * step).toFixed(1)},${(height - 1 - ((v - min) / span) * (height - 2)).toFixed(1)}`)
    .join('')
  return (
    <svg className="spark" data-tone={tone} width={width} height={height} viewBox={`0 0 ${width} ${height}`} aria-hidden="true">
      <path d={d} />
    </svg>
  )
}

function useWidth<T extends HTMLElement>() {
  const ref = useRef<T>(null)
  const [w, setW] = useState(0)
  useEffect(() => {
    if (!ref.current) return
    const ro = new ResizeObserver(([e]) => setW(Math.floor(e.contentRect.width)))
    ro.observe(ref.current)
    return () => ro.disconnect()
  }, [])
  return [ref, w] as const
}

export function HeartbeatBar({ beats, count = 90, large }: { beats: Heartbeat[]; count?: number; large?: boolean }) {
  const { t, fmt } = useI18n()
  const [ref, width] = useWidth<HTMLDivElement>()
  const [tip, setTip] = useState<{ x: number; b: Heartbeat } | null>(null)
  // Show as many beats as fit at ≥4px each so the bar never overflows on phones.
  const fit = width ? Math.max(10, Math.min(count, Math.floor((width + 2) / (large ? 7 : 5)))) : count
  const shown = beats.slice(-fit)
  const pad = fit - shown.length
  const up = beats.filter((b) => b.status === 'up').length
  return (
    <div style={{ position: 'relative', minWidth: 0 }} ref={ref}>
      <div
        className={`hbar${large ? ' hbar--lg' : ''}`}
        role="img"
        aria-label={t('chart.beatsLabel', { n: beats.length, up })}
        onPointerLeave={() => setTip(null)}
      >
        {Array.from({ length: pad }, (_, i) => (
          <span key={`p${i}`} className="hbar__beat" data-status="empty" />
        ))}
        {shown.map((b, i) => (
          <span
            key={`${b.t}-${i}`}
            className="hbar__beat"
            data-status={b.status}
            onPointerEnter={(e) => {
              const r = (e.currentTarget.parentElement as HTMLElement).getBoundingClientRect()
              setTip({ x: e.currentTarget.getBoundingClientRect().left - r.left, b })
            }}
          />
        ))}
      </div>
      {tip && (
        <div className="tooltip" style={{ left: Math.max(0, Math.min(tip.x - 70, width - 160)), bottom: 'calc(100% + 6px)' }}>
          <strong>{t(`status.${tip.b.status}` as Key)}</strong>
          {tip.b.latency != null && <> · {fmt.ms(tip.b.latency)}</>}
          <div className="faint">{fmt.dateTime(tip.b.t)}</div>
          {tip.b.message && tip.b.status !== 'up' && <div>{tip.b.message}</div>}
        </div>
      )}
    </div>
  )
}

function niceMax(v: number) {
  if (v <= 0) return 10
  const p = Math.pow(10, Math.floor(Math.log10(v)))
  for (const m of [1, 2, 2.5, 5, 10]) if (m * p >= v) return m * p
  return 10 * p
}

export function LatencyChart({ points: raw, range, height = 220 }: { points: HistoryPoint[]; range: Range; height?: number }) {
  const { t, fmt } = useI18n()
  const [ref, width] = useWidth<HTMLDivElement>()
  const [idx, setIdx] = useState<number | null>(null)
  const L = 56
  const R = 8
  const T = 8
  const B = 24
  const w = Math.max(0, width - L - R)
  const h = height - T - B

  const { points, ts, t0, t1 } = useMemo(() => {
    const [t0, t1] = domain(range, Date.now(), raw.length ? ms(raw[raw.length - 1].t) : undefined)
    const points = raw.filter((p) => ms(p.t) >= t0)
    return { points, ts: points.map((p) => ms(p.t)), t0, t1 }
  }, [raw, range])
  const geo = useMemo(() => {
    const max = niceMax(Math.max(1, ...points.map((p) => p.max ?? p.latency ?? 0)) * 1.05)
    const xt = (tm: number) => L + ((tm - t0) / (t1 - t0)) * w
    const x = (i: number) => xt(ts[i])
    const y = (v: number) => T + h - (v / max) * h
    const breaks = gapBreaks(ts)
    let line = ''
    let area = ''
    let band = ''
    let seg: number[] = []
    const flush = () => {
      if (!seg.length) return
      line += seg.map((i, k) => `${k ? 'L' : 'M'}${x(i).toFixed(1)},${y(points[i].latency!).toFixed(1)}`).join('')
      area +=
        `M${x(seg[0]).toFixed(1)},${T + h}` +
        seg.map((i) => `L${x(i).toFixed(1)},${y(points[i].latency!).toFixed(1)}`).join('') +
        `L${x(seg[seg.length - 1]).toFixed(1)},${T + h}Z`
      const top = seg.map((i) => `${x(i).toFixed(1)},${y(points[i].max ?? points[i].latency!).toFixed(1)}`)
      const bot = seg
        .slice()
        .reverse()
        .map((i) => `${x(i).toFixed(1)},${y(points[i].min ?? points[i].latency!).toFixed(1)}`)
      band += `M${top.join('L')}L${bot.join('L')}Z`
      seg = []
    }
    points.forEach((p, i) => {
      if (breaks[i]) flush()
      if (p.latency == null) flush()
      else seg.push(i)
    })
    flush()
    const spans: { s: Status; x0: number; x1: number }[] = []
    const half = (halfStep(ts) / (t1 - t0)) * w
    points.forEach((p, i) => {
      if (p.status !== 'down' && p.status !== 'maintenance') return
      const last = spans[spans.length - 1]
      if (last && last.s === p.status && !breaks[i] && Math.abs(last.x1 - (x(i) - half)) < 1) last.x1 = x(i) + half
      else spans.push({ s: p.status, x0: x(i) - half, x1: x(i) + half })
    })
    const yTicks = [0, max / 2, max]
    return { x, xt, y, line, area, band, spans, yTicks, max }
  }, [points, ts, t0, t1, w, h])

  const fmtX = (tm: number) => (range === '24h' ? fmt.time(tm) : fmt.day(tm))
  const onMove = (e: PointerEvent<SVGSVGElement>) => {
    if (!points.length) return
    const r = e.currentTarget.getBoundingClientRect()
    const rel = (e.clientX - r.left - L) / (w || 1)
    setIdx(nearest(ts, t0 + rel * (t1 - t0)))
  }
  const onKey = (e: KeyboardEvent) => {
    if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight' && e.key !== 'Home' && e.key !== 'End') return
    e.preventDefault()
    setIdx((i) => {
      const cur = i ?? points.length - 1
      if (e.key === 'Home') return 0
      if (e.key === 'End') return points.length - 1
      return Math.max(0, Math.min(points.length - 1, cur + (e.key === 'ArrowRight' ? 1 : -1)))
    })
  }
  const p = idx != null ? points[idx] : null
  const describe = (pt: HistoryPoint) =>
    `${fmt.dateTime(pt.t)}: ${pt.latency == null ? t(`status.${pt.status}` as Key) : fmt.ms(pt.latency)}`

  return (
    <div
      className="chart"
      ref={ref}
      tabIndex={0}
      role="group"
      aria-label={t('chart.latencyLabel')}
      onKeyDown={onKey}
      onBlur={() => setIdx(null)}
    >
      {width > 0 && (
        <svg height={height} onPointerMove={onMove} onPointerLeave={() => setIdx(null)}>
          {geo.spans.map((s, i) => (
            <rect key={i} className={s.s === 'down' ? 'chart__down' : 'chart__maint'} x={s.x0} y={T} width={Math.max(2, s.x1 - s.x0)} height={h} />
          ))}
          <g className="chart__grid">
            {geo.yTicks.map((v) => (
              <line key={v} x1={L} x2={L + w} y1={geo.y(v)} y2={geo.y(v)} />
            ))}
          </g>
          <g className="chart__axis">
            {geo.yTicks.map((v, i) => (
              <text key={v} x={L - 8} y={geo.y(v) + 4} textAnchor="end">
                {Math.round(v)}
                {i === geo.yTicks.length - 1 ? ' ms' : ''}
              </text>
            ))}
            {[t0, (t0 + t1) / 2, t1].map((tm, k) => (
              <text key={k} x={geo.xt(tm)} y={height - 6} textAnchor={k === 0 ? 'start' : k === 2 ? 'end' : 'middle'}>
                {k === 2 ? t('chart.now') : fmtX(tm)}
              </text>
            ))}
          </g>
          <path className="chart__band" d={geo.band} />
          <path className="chart__area" d={geo.area} />
          <path className="chart__line" d={geo.line} />
          {p && (
            <>
              <line className="chart__cursor" x1={geo.x(idx!)} x2={geo.x(idx!)} y1={T} y2={T + h} />
              {p.latency != null && <circle className="chart__point" cx={geo.x(idx!)} cy={geo.y(p.latency)} r={4} />}
            </>
          )}
        </svg>
      )}
      {p && (
        <div
          className="tooltip"
          style={{ left: Math.max(0, Math.min(geo.x(idx!) - 80, width - 180)), top: 0 }}
        >
          <strong>{p.latency == null ? t(`status.${p.status}` as Key) : fmt.ms(p.latency)}</strong>
          {p.min != null && p.max != null && (
            <span className="faint">
              {' '}
              · {fmt.ms(p.min)}–{fmt.ms(p.max)}
            </span>
          )}
          <div className="faint">{fmt.dateTime(p.t)}</div>
        </div>
      )}
      <span className="sr-only" aria-live="polite">
        {p ? describe(p) : ''}
      </span>
    </div>
  )
}

/** Generic time series (machine metrics). `null` values are gaps ("no reading"), never zero. */
export function SeriesChart({
  points: raw,
  format,
  max,
  height = 160,
  label,
  range,
  threshold,
}: {
  points: Sample[]
  format: (v: number) => string
  max?: number
  height?: number
  label: string
  range: Range
  /** Dashed line where the alert fires, labelled «Alert at 90 %». */
  threshold?: number
}) {
  const { t, fmt } = useI18n()
  const [ref, width] = useWidth<HTMLDivElement>()
  const [idx, setIdx] = useState<number | null>(null)
  const { points, ts, t0, t1 } = useMemo(() => {
    const [t0, t1] = domain(range, Date.now(), raw.length ? ms(raw[raw.length - 1].t) : undefined)
    const points = bucket(raw, t0, t1, Math.max(48, Math.floor(width / 3)))
    return { points, ts: points.map((p) => ms(p.t)), t0, t1 }
  }, [raw, range, width])
  const L = 56
  const R = 8
  const T = 8
  const B = 22
  const w = Math.max(0, width - L - R)
  const h = height - T - B
  const geo = useMemo(() => {
    const top = max ?? niceMax(Math.max(1, ...points.map((p) => p.v ?? 0)) * 1.05)
    const xt = (tm: number) => L + ((tm - t0) / (t1 - t0)) * w
    const x = (i: number) => xt(ts[i])
    const breaks = gapBreaks(ts)
    const y = (v: number) => T + h - (Math.min(v, top) / top) * h
    let line = ''
    let area = ''
    let seg: number[] = []
    const flush = () => {
      if (!seg.length) return
      line += seg.map((i, k) => `${k ? 'L' : 'M'}${x(i).toFixed(1)},${y(points[i].v!).toFixed(1)}`).join('')
      area += `M${x(seg[0]).toFixed(1)},${T + h}` + seg.map((i) => `L${x(i).toFixed(1)},${y(points[i].v!).toFixed(1)}`).join('') + `L${x(seg[seg.length - 1]).toFixed(1)},${T + h}Z`
      seg = []
    }
    points.forEach((p, i) => {
      if (breaks[i]) flush()
      if (p.v == null) flush()
      else seg.push(i)
    })
    flush()
    return { x, xt, y, line, area, top }
  }, [points, ts, t0, t1, w, h, max])
  const p = idx != null ? points[idx] : null
  const fmtX = (tm: number) => (range === '24h' ? fmt.time(tm) : fmt.day(tm))
  return (
    <div
      className="chart"
      ref={ref}
      tabIndex={0}
      role="group"
      aria-label={label}
      onBlur={() => setIdx(null)}
      onKeyDown={(e) => {
        if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return
        e.preventDefault()
        setIdx((i) => Math.max(0, Math.min(points.length - 1, (i ?? points.length - 1) + (e.key === 'ArrowRight' ? 1 : -1))))
      }}
    >
      {width > 0 && (
        <svg
          height={height}
          onPointerMove={(e) => {
            if (!points.length) return
            const r = e.currentTarget.getBoundingClientRect()
            setIdx(nearest(ts, t0 + ((e.clientX - r.left - L) / (w || 1)) * (t1 - t0)))
          }}
          onPointerLeave={() => setIdx(null)}
        >
          <g className="chart__grid">
            {[0, geo.top / 2, geo.top].map((v) => (
              <line key={v} x1={L} x2={L + w} y1={geo.y(v)} y2={geo.y(v)} />
            ))}
          </g>
          <g className="chart__axis">
            {[0, geo.top / 2, geo.top].map((v) => (
              <text key={v} x={L - 8} y={geo.y(v) + 4} textAnchor="end">
                {format(v)}
              </text>
            ))}
            {[t0, (t0 + t1) / 2, t1].map((tm, k) => (
              <text key={k} x={geo.xt(tm)} y={height - 5} textAnchor={k === 0 ? 'start' : k === 2 ? 'end' : 'middle'}>
                {k === 2 ? t('chart.now') : fmtX(tm)}
              </text>
            ))}
          </g>
          <path className="chart__area" d={geo.area} />
          <path className="chart__line" d={geo.line} />
          {threshold != null && threshold <= geo.top && (
            <g className="chart__threshold">
              <line x1={L} x2={L + w} y1={geo.y(threshold)} y2={geo.y(threshold)} />
              <text x={L + w} y={geo.y(threshold) - 4} textAnchor="end">
                {t('chart.alertAt', { v: format(threshold) })}
              </text>
            </g>
          )}
          {p && (
            <>
              <line className="chart__cursor" x1={geo.x(idx!)} x2={geo.x(idx!)} y1={T} y2={T + h} />
              {p.v != null && <circle className="chart__point" cx={geo.x(idx!)} cy={geo.y(p.v)} r={4} />}
            </>
          )}
        </svg>
      )}
      {p && (
        <div className="tooltip" style={{ left: Math.max(0, Math.min(geo.x(idx!) - 70, width - 160)), top: 0 }}>
          <strong>{p.v == null ? t('machine.noReading') : format(p.v)}</strong>
          <div className="faint">{fmt.dateTime(p.t)}</div>
        </div>
      )}
      <span className="sr-only" aria-live="polite">
        {p ? `${fmt.dateTime(p.t)}: ${p.v == null ? t('machine.noReading') : format(p.v)}` : ''}
      </span>
    </div>
  )
}
