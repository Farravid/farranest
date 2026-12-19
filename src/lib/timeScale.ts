// Time axis for the history charts. Points sit at their time within the chosen
// range, so a machine that was off for 7 h shows 7 h of empty chart instead of
// its remaining samples stretched over the whole width.

export type ChartRange = '24h' | '7d' | '30d' | '1y'
export type Sample = { t: string | number; v: number | null }

const DAY = 86_400_000
const SPAN: Record<ChartRange, number> = { '24h': DAY, '7d': 7 * DAY, '30d': 30 * DAY, '1y': 365 * DAY }

export function domain(range: ChartRange, now: number, last?: number): [number, number] {
  const end = Math.max(now, last ?? now)
  return [end - SPAN[range], end]
}

export function ms(t: string | number) {
  return typeof t === 'number' ? t : Date.parse(t)
}

/** Usual spacing between samples: the median gap, so a few long gaps don't set it. */
function spacing(ts: number[]) {
  const d = ts.slice(1).map((t, i) => t - ts[i]).sort((a, b) => a - b)
  return d.length ? d[Math.floor(d.length / 2)] : 0
}

/** breaks[i] is true when more than twice the usual spacing passed between sample i-1 and i: the line stops there. */
export function gapBreaks(ts: number[]) {
  const step = spacing(ts)
  return ts.map((t, i) => i > 0 && step > 0 && t - ts[i - 1] > 2 * step)
}

/** Half the usual spacing, for drawing one sample as a band (down, maintenance). */
export function halfStep(ts: number[]) {
  return spacing(ts) / 2
}

/** Index of the sample closest in time to t (ts sorted ascending). */
export function nearest(ts: number[], t: number) {
  let lo = 0
  let hi = ts.length - 1
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    if (ts[mid] < t) lo = mid + 1
    else hi = mid
  }
  return lo > 0 && t - ts[lo - 1] < ts[lo] - t ? lo - 1 : lo
}

/**
 * Averages samples into `n` equal time buckets over [t0, t1] so a day of
 * per-minute points stays readable. Empty buckets are dropped, which leaves
 * the gap visible to gapBreaks; a bucket with only missing readings keeps null.
 */
export function bucket(points: Sample[], t0: number, t1: number, n: number): Sample[] {
  if (points.length <= n) return points.filter((p) => ms(p.t) >= t0)
  const width = (t1 - t0) / n
  const sums = new Map<number, { t: number; c: number; v: number; vc: number }>()
  for (const p of points) {
    const t = ms(p.t)
    if (t < t0) continue
    const k = Math.min(n - 1, Math.floor((t - t0) / width))
    const b = sums.get(k) ?? { t: 0, c: 0, v: 0, vc: 0 }
    b.t += t
    b.c++
    if (p.v != null) {
      b.v += p.v
      b.vc++
    }
    sums.set(k, b)
  }
  return [...sums.entries()]
    .sort((a, b) => a[0] - b[0])
    .map(([, b]) => ({ t: Math.round(b.t / b.c), v: b.vc ? b.v / b.vc : null }))
}
