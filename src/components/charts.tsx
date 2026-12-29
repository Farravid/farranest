import { useEffect, useMemo, useRef, useState, type KeyboardEvent, type PointerEvent, type ReactNode, type RefObject } from 'react'
import type { Heartbeat, HistoryPoint, Range, Status } from '../api/types'
import { useI18n, type Key } from '../i18n'
import { bucket, domain, gapBreaks, halfStep, ms, nearest, type Sample } from '../lib/timeScale'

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
  const fit = width ? Math.min(count, Math.max(10, Math.floor((width + 2) / (large ? 7 : 5)))) : count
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

const L = 56
const R = 8
const T = 8

/** One value per moment, drawn as a line with its area; null is a gap. */
function plot({ ts, values, t0, t1, width, height, foot, top }: { ts: number[]; values: (number | null)[]; t0: number; t1: number; width: number; height: number; foot: number; top: number }) {
  const w = Math.max(0, width - L - R)
  const h = height - T - foot
  const xt = (tm: number) => L + ((tm - t0) / (t1 - t0)) * w
  const x = (i: number) => xt(ts[i])
  const y = (v: number) => T + h - (Math.min(v, top) / top) * h
  const breaks = gapBreaks(ts)
  const segs: number[][] = []
  let open = false
  values.forEach((v, i) => {
    if (breaks[i] || v == null) open = false
    if (v == null) return
    if (open) segs[segs.length - 1].push(i)
    else segs.push([i])
    open = true
  })
  const at = (i: number) => `${x(i).toFixed(1)},${y(values[i]!).toFixed(1)}`
  const line = segs.map((seg) => `M${seg.map(at).join('L')}`).join('')
  const area = segs.map((seg) => `M${x(seg[0]).toFixed(1)},${T + h}L${seg.map(at).join('L')}L${x(seg[seg.length - 1]).toFixed(1)},${T + h}Z`).join('')
  return { ts, values, t0, t1, width, height, top, w, h, xt, x, y, breaks, segs, line, area }
}

/** What both charts share: axes, line, cursor and the reading under it, by pointer or keyboard. */
function Frame({ box, plot: g, range, label, labelGap, tipWidth, jump, tick, value, extra, behind, band, front }: {
  box: RefObject<HTMLDivElement | null>
  plot: ReturnType<typeof plot>
  range: Range
  label: string
  /** From the time labels to the bottom edge. */
  labelGap: number
  tipWidth: number
  /** Home and End go to the first and last reading. */
  jump?: boolean
  tick: (v: number) => string
  value: (i: number) => string
  extra?: (i: number) => ReactNode
  behind?: ReactNode
  band?: ReactNode
  front?: ReactNode
}) {
  const { t, fmt } = useI18n()
  const [idx, setIdx] = useState<number | null>(null)
  const { ts, t0, t1, w, h } = g
  const last = ts.length - 1
  const fmtX = (tm: number) => (range === '24h' ? fmt.time(tm) : fmt.day(tm))
  const onMove = (e: PointerEvent<SVGSVGElement>) => {
    if (!ts.length) return
    const r = e.currentTarget.getBoundingClientRect()
    setIdx(nearest(ts, t0 + ((e.clientX - r.left - L) / (w || 1)) * (t1 - t0)))
  }
  const onKey = (e: KeyboardEvent) => {
    const arrow = e.key === 'ArrowLeft' || e.key === 'ArrowRight'
    if (!arrow && !(jump && (e.key === 'Home' || e.key === 'End'))) return
    e.preventDefault()
    setIdx((i) => {
      if (e.key === 'Home') return 0
      if (e.key === 'End') return last
      return Math.max(0, Math.min(last, (i ?? last) + (e.key === 'ArrowRight' ? 1 : -1)))
    })
  }
  const on = idx != null && ts[idx] !== undefined ? idx : null
  const v = on != null ? g.values[on] : null
  const ticks = [0, g.top / 2, g.top]
  return (
    <div className="chart" ref={box} tabIndex={0} role="group" aria-label={label} onKeyDown={onKey} onBlur={() => setIdx(null)}>
      {g.width > 0 && (
        <svg height={g.height} onPointerMove={onMove} onPointerLeave={() => setIdx(null)}>
          {behind}
          <g className="chart__grid">
            {ticks.map((v) => (
              <line key={v} x1={L} x2={L + w} y1={g.y(v)} y2={g.y(v)} />
            ))}
          </g>
          <g className="chart__axis">
            {ticks.map((v) => (
              <text key={v} x={L - 8} y={g.y(v) + 4} textAnchor="end">
                {tick(v)}
              </text>
            ))}
            {[t0, (t0 + t1) / 2, t1].map((tm, k) => (
              <text key={k} x={g.xt(tm)} y={g.height - labelGap} textAnchor={k === 0 ? 'start' : k === 2 ? 'end' : 'middle'}>
                {k === 2 ? t('chart.now') : fmtX(tm)}
              </text>
            ))}
          </g>
          {band}
          <path className="chart__area" d={g.area} />
          <path className="chart__line" d={g.line} />
          {front}
          {on != null && (
            <>
              <line className="chart__cursor" x1={g.x(on)} x2={g.x(on)} y1={T} y2={T + h} />
              {v != null && <circle className="chart__point" cx={g.x(on)} cy={g.y(v)} r={4} />}
            </>
          )}
        </svg>
      )}
      {on != null && (
        <div className="tooltip" style={{ left: Math.max(0, Math.min(g.x(on) - tipWidth / 2, g.width - tipWidth - 20)), top: 0 }}>
          <strong>{value(on)}</strong>
          {extra?.(on)}
          <div className="faint">{fmt.dateTime(ts[on])}</div>
        </div>
      )}
      <span className="sr-only" aria-live="polite">
        {on != null ? `${fmt.dateTime(ts[on])}: ${value(on)}` : ''}
      </span>
    </div>
  )
}

export function LatencyChart({ points: raw, range, height = 220 }: { points: HistoryPoint[]; range: Range; height?: number }) {
  const { t, fmt } = useI18n()
  const [box, width] = useWidth<HTMLDivElement>()
  const { points, g, band, spans } = useMemo(() => {
    const [t0, t1] = domain(range, Date.now(), raw.length ? ms(raw[raw.length - 1].t) : undefined)
    const points = raw.filter((p) => ms(p.t) >= t0)
    const ts = points.map((p) => ms(p.t))
    const top = niceMax(Math.max(1, ...points.map((p) => p.max ?? p.latency ?? 0)) * 1.05)
    const g = plot({ ts, values: points.map((p) => p.latency), t0, t1, width, height, foot: 24, top })
    const at = (i: number, v: number) => `${g.x(i).toFixed(1)},${g.y(v).toFixed(1)}`
    const band = g.segs
      .map((seg) => {
        const high = seg.map((i) => at(i, points[i].max ?? points[i].latency!))
        const low = seg.map((i) => at(i, points[i].min ?? points[i].latency!)).reverse()
        return `M${high.join('L')}L${low.join('L')}Z`
      })
      .join('')
    const spans: { s: Status; x0: number; x1: number }[] = []
    const half = (halfStep(ts) / (t1 - t0)) * g.w
    points.forEach((p, i) => {
      if (p.status !== 'down' && p.status !== 'maintenance') return
      const last = spans[spans.length - 1]
      if (last && last.s === p.status && !g.breaks[i] && Math.abs(last.x1 - (g.x(i) - half)) < 1) last.x1 = g.x(i) + half
      else spans.push({ s: p.status, x0: g.x(i) - half, x1: g.x(i) + half })
    })
    return { points, g, band, spans }
  }, [raw, range, width, height])
  return (
    <Frame
      box={box}
      plot={g}
      range={range}
      label={t('chart.latencyLabel')}
      labelGap={6}
      tipWidth={160}
      jump
      tick={(v) => `${Math.round(v)}${v === g.top ? ' ms' : ''}`}
      value={(i) => (points[i].latency == null ? t(`status.${points[i].status}` as Key) : fmt.ms(points[i].latency!))}
      extra={(i) => {
        const { min, max } = points[i]
        return (
          min != null &&
          max != null && (
            <span className="faint">
              {' '}
              · {fmt.ms(min)}–{fmt.ms(max)}
            </span>
          )
        )
      }}
      behind={spans.map((s, i) => (
        <rect key={i} className={s.s === 'down' ? 'chart__down' : 'chart__maint'} x={s.x0} y={T} width={Math.max(2, s.x1 - s.x0)} height={g.h} />
      ))}
      band={<path className="chart__band" d={band} />}
    />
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
  const { t } = useI18n()
  const [box, width] = useWidth<HTMLDivElement>()
  const g = useMemo(() => {
    const [t0, t1] = domain(range, Date.now(), raw.length ? ms(raw[raw.length - 1].t) : undefined)
    const points = bucket(raw, t0, t1, Math.max(48, Math.floor(width / 3)))
    const top = max ?? niceMax(Math.max(1, ...points.map((p) => p.v ?? 0)) * 1.05)
    return plot({ ts: points.map((p) => ms(p.t)), values: points.map((p) => p.v), t0, t1, width, height, foot: 22, top })
  }, [raw, range, width, height, max])
  return (
    <Frame
      box={box}
      plot={g}
      range={range}
      label={label}
      labelGap={5}
      tipWidth={140}
      tick={format}
      value={(i) => (g.values[i] == null ? t('machine.noReading') : format(g.values[i]!))}
      front={
        threshold != null &&
        threshold <= g.top && (
          <g className="chart__threshold">
            <line x1={L} x2={L + g.w} y1={g.y(threshold)} y2={g.y(threshold)} />
            <text x={L + g.w} y={g.y(threshold) - 4} textAnchor="end">
              {t('chart.alertAt', { v: format(threshold) })}
            </text>
          </g>
        )
      }
    />
  )
}
