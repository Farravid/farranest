// Pure helpers for Infrastructure › Map (src/pages/Map.tsx).
import type { MapDiagram } from '../api/types'

export const OVERVIEW = 'overview'
const MACHINE = 'machine-'

/** Overview first, then one diagram per machine, then the ones an agent added; server order within each group. */
export function orderDiagrams(ds: MapDiagram[]): MapDiagram[] {
  const rank = (d: MapDiagram) => (d.name === OVERVIEW ? 0 : d.name.startsWith(MACHINE) ? 1 : 2)
  return ds.map((d, i) => ({ d, i })).sort((a, b) => rank(a.d) - rank(b.d) || a.i - b.i).map((x) => x.d)
}

/**
 * The tab label. A machine's title is "<name>: what runs on it" in the map's
 * language, so the machine name is what comes before the last ": "; without one
 * the slug stands in.
 */
export function diagramLabel(d: Pick<MapDiagram, 'name' | 'title'>, overview: string): string {
  if (d.name === OVERVIEW) return overview
  if (d.name.startsWith(MACHINE)) {
    const cut = d.title.lastIndexOf(': ')
    return cut > 0 ? d.title.slice(0, cut) : d.name.slice(MACHINE.length)
  }
  return d.title || d.name
}

const REFRESH_BEFORE = 5 * 60_000
const MIN_DELAY = 30_000

/** How long to wait before asking for a new page token: five minutes before it expires, never sooner than 30 s. */
export function tokenRefreshDelay(expiresAt: string, now: number): number {
  const exp = new Date(expiresAt).getTime()
  if (Number.isNaN(exp)) return MIN_DELAY
  return Math.max(MIN_DELAY, exp - now - REFRESH_BEFORE)
}

/**
 * The URL the frame loads. `v` (the generation time) changes the URL when the
 * diagram is redrawn so the frame reloads; the server ignores it.
 */
export function pageUrl(token: string, name: string, story: boolean, v: string): string {
  return `api/v1/map/t/${encodeURIComponent(token)}/${encodeURIComponent(name)}${story ? '-story' : ''}.html?v=${encodeURIComponent(v)}`
}
