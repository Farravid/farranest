export type SortKey = 'name' | 'cpu' | 'mem'
export type SortDir = 'asc' | 'desc'
export interface Sort {
  key: SortKey
  dir: SortDir
}

interface Sortable {
  name: string
  c?: { state: string; cpuPct: number | null; memBytes: number | null }
}

/** A figure only counts while the container runs; a stopped one has no usage, not a zero. */
export function metric<R extends Sortable>(r: R, key: 'cpu' | 'mem'): number | null {
  if (r.c?.state !== 'running') return null
  return (key === 'cpu' ? r.c.cpuPct : r.c.memBytes) ?? null
}

/** Rows without a figure go last in both directions: they have nothing to rank. */
function compare(a: number | null, b: number | null, dir: SortDir): number {
  if (a == null || b == null) return a == null ? (b == null ? 0 : 1) : -1
  return dir === 'asc' ? a - b : b - a
}

export function sortRows<R extends Sortable>(rows: R[], s: Sort): R[] {
  const byName = (a: R, b: R) => a.name.localeCompare(b.name)
  if (s.key === 'name') return [...rows].sort((a, b) => (s.dir === 'asc' ? byName(a, b) : byName(b, a)))
  const key = s.key
  return [...rows].sort((a, b) => compare(metric(a, key), metric(b, key), s.dir) || byName(a, b))
}

/** What a group of rows (a compose stack) adds up to; null when none of its rows has a figure. */
export function groupTotal<R extends Sortable>(rows: R[], key: 'cpu' | 'mem'): number | null {
  let total: number | null = null
  for (const r of rows) {
    const v = metric(r, key)
    if (v != null) total = (total ?? 0) + v
  }
  return total
}

/** Sorting by a figure also ranks the stacks by their total; by name, stacks keep their own order. */
export function sortGroups<G extends { rows: Sortable[] }>(groups: G[], s: Sort): G[] {
  const key = s.key
  if (key === 'name') return groups
  return [...groups].sort((a, b) => compare(groupTotal(a.rows, key), groupTotal(b.rows, key), s.dir))
}

/** First click on a column sorts the heaviest first for figures, A to Z for names; the next click reverses. */
export function nextSort(cur: Sort, key: SortKey): Sort {
  if (cur.key === key) return { key, dir: cur.dir === 'asc' ? 'desc' : 'asc' }
  return { key, dir: key === 'name' ? 'asc' : 'desc' }
}
