import { useMemo, useState } from 'react'
import { api } from '../api/client'
import { useQuery } from '../api/store'
import { mergeRows, withPage } from './feed'

export const PAGE = 100

interface Feed<T> {
  rows: T[] | undefined
  error: ReturnType<typeof useQuery>['error']
  reload: () => void
  /** The last page came back full, so there may be older rows. */
  more: boolean
  /** The time of the last (oldest) row loaded, 0 when none. */
  edge: number
  loadMore: () => Promise<void>
  /** Changes a row on screen: the older pages are not asked for again. */
  change: (id: number, patch: Partial<T>) => void
}

/**
 * One source of the feed: its newest page live, and older pages added with the
 * `before` cursor (the id of the last row seen), which stays put while new rows arrive.
 * `atOf` is the time the server orders that source by.
 */
export function useFeed<T extends { id: number }>(path: string, atOf: (row: T) => number): Feed<T> {
  const first = useQuery<T[]>(`${path}?limit=${PAGE}`, 60_000)
  const [older, setOlder] = useState<T[]>([])
  const [lastFull, setLastFull] = useState<boolean | null>(null)
  const rows = useMemo(() => first.data && mergeRows(first.data, older), [first.data, older])
  const last = rows?.[rows.length - 1]
  const more = lastFull ?? (first.data?.length ?? 0) >= PAGE
  const loadMore = async () => {
    if (!rows || !last) return
    const page = await api.get<T[]>(`${path}?limit=${PAGE}&before=${last.id}`)
    setOlder(withPage(rows, page))
    setLastFull(page.length >= PAGE)
  }
  const change = (id: number, patch: Partial<T>) => setOlder((o) => o.map((r) => (r.id === id ? { ...r, ...patch } : r)))
  return { rows, error: first.error, reload: first.reload, more, edge: last ? atOf(last) : 0, loadMore, change }
}
