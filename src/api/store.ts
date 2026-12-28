import { useCallback, useEffect, useState, useSyncExternalStore } from 'react'
import { api, ApiError, subscribe } from './client.ts'
import type { Monitor, Service } from './types'
import { appendBeats, type BeatEvent, type BeatsByMonitor } from '../lib/beats.ts'
import { EVENT_KEYS } from '../lib/eventKeys.ts'
import { batcher, mergeMonitor, mergeServices, type MonitorEvent } from '../lib/live.ts'

// A small query cache keyed by API path. SSE events invalidate by path prefix.
interface Entry {
  data?: unknown
  error?: ApiError
  loading: boolean
  stale: boolean
  version: number
  /** When it was last fetched. */
  at?: number
  /** Something changed while it was being fetched, so the answer may be from before. */
  again?: boolean
  /** What events patched while it was being fetched: the answer may be from before them. */
  patches?: ((data: unknown) => unknown)[]
}

const cache = new Map<string, Entry>()
const listeners = new Map<string, Set<() => void>>()
let heard = Date.now()

/** When the hub last answered or sent an event: how old what is shown may be. */
export const heardAt = () => heard

function emit(key: string) {
  listeners.get(key)?.forEach((l) => l())
}

export function entry(key: string): Entry {
  let e = cache.get(key)
  if (!e) {
    e = { loading: false, stale: true, version: 0 }
    cache.set(key, e)
  }
  return e
}

export async function load(key: string) {
  const e = entry(key)
  if (e.loading) return
  cache.set(key, { ...e, loading: true, stale: false, again: false, patches: [] })
  emit(key)
  try {
    const data = await api.get(key)
    heard = Date.now()
    const { stale, again, patches = [] } = entry(key)
    cache.set(key, { data: patches.reduce((d, patch) => patch(d), data), loading: false, stale, again, version: e.version + 1, at: Date.now() })
  } catch (err) {
    const error = err instanceof ApiError ? err : new ApiError(0, { error: 'unknown' })
    cache.set(key, { ...entry(key), error, loading: false, stale: true, at: Date.now() })
  }
  emit(key)
  if (entry(key).again && listeners.get(key)?.size) void load(key)
}

// What a snapshot holds never changes, and reading it runs restic.
const FIXED = /^\/backups\/repos\/\d+\/ls\?/

/** Whoever shows it next fetches it again. */
function markStale(prefix: string, exact: boolean, again = false) {
  const keys = [...cache.keys()].filter((key) => (key === prefix || (!exact && key.startsWith(prefix))) && !(FIXED.test(key) && entry(key).data))
  for (const key of keys) {
    const e = entry(key)
    cache.set(key, { ...e, stale: true, again: e.again || (again && e.loading) })
  }
  return keys
}

export function invalidate(prefix: string, exact = false) {
  for (const key of markStale(prefix, exact, true)) if (listeners.get(key)?.size) void load(key)
}

export function setQueryData<T>(key: string, data: T) {
  const e = entry(key)
  cache.set(key, { ...e, data, stale: false, error: undefined, again: e.loading })
  emit(key)
}

/** Replaces the cached value of every key that matches; one being fetched gets the change in its answer too. */
function updateQueries<T>(keys: RegExp, fn: (data: T, key: string) => T) {
  for (const [key, e] of [...cache]) {
    if (!keys.test(key)) continue
    const patch = (data: unknown) => fn(data as T, key)
    cache.set(key, { ...e, data: e.data === undefined ? undefined : patch(e.data), patches: e.loading ? [...(e.patches ?? []), patch] : undefined })
    emit(key)
  }
}

export function clearCache() {
  cache.clear()
}

export interface QueryResult<T> {
  data: T | undefined
  error: ApiError | undefined
  loading: boolean
  reload: () => void
}

export function watch(key: string, cb: () => void) {
  let set = listeners.get(key)
  if (!set) listeners.set(key, (set = new Set()))
  set.add(cb)
  return () => {
    set.delete(cb)
  }
}

/**
 * Not when an event or another component fetched it a moment ago, nor in a hidden tab: once seen again, its events
 * reconnect and everything is fetched.
 */
export function due(key: string, refetchMs: number) {
  return !document.hidden && Date.now() - (entry(key).at ?? 0) >= refetchMs / 2
}

export function useQuery<T>(key: string | null, refetchMs?: number): QueryResult<T> {
  const sub = useCallback((cb: () => void) => (key ? watch(key, cb) : () => {}), [key])
  const snap = useSyncExternalStore(sub, () => (key ? entry(key) : undefined))

  useEffect(() => {
    if (!key) return
    if (entry(key).stale) void load(key)
    if (!refetchMs) return
    const id = window.setInterval(() => due(key, refetchMs) && void load(key), refetchMs)
    return () => window.clearInterval(id)
  }, [key, refetchMs])

  return {
    data: snap?.data as T | undefined,
    error: snap?.data === undefined ? snap?.error : undefined,
    loading: !!key && snap?.data === undefined && !snap?.error,
    reload: () => key && void load(key),
  }
}

export function useMutation<A, R>(fn: (arg: A) => Promise<R>) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<ApiError | undefined>()
  const run = useCallback(
    async (arg: A): Promise<R | undefined> => {
      setBusy(true)
      setError(undefined)
      try {
        return await fn(arg)
      } catch (err) {
        const e = err instanceof ApiError ? err : new ApiError(0, { error: 'unknown' })
        setError(e)
        throw e
      } finally {
        setBusy(false)
      }
    },
    [fn],
  )
  return { run, busy, error, reset: () => setError(undefined) }
}

type StatusListener = (type: string, data: unknown) => void
const eventListeners = new Set<StatusListener>()

export function onLiveEvent(l: StatusListener) {
  eventListeners.add(l)
  return () => {
    eventListeners.delete(l)
  }
}

// Keys ending in "/" or "*" are prefixes ("*" is dropped); the rest are exact.
const parse = (k: string): [string, boolean] => (k.endsWith('*') ? [k.slice(0, -1), false] : [k, !k.endsWith('/')])

// What a check that changes nothing patches in place, so it isn't fetched for it.
const PATCHED = ['/monitors', '/monitors?*', '/services', '/services?*']
const DERIVED = EVENT_KEYS.monitor.filter((k) => !PATCHED.includes(k))

let heardIn: string | undefined

/** The hub writes events and answers in the language the page had when it asked: another one asks for them again. */
export function startLiveUpdates(lang: string) {
  const changed = heardIn !== undefined && heardIn !== lang
  heardIn = lang
  const batch = batcher((k) => invalidate(...parse(k)))
  const stop = subscribe((type, data) => {
    if (type !== 'lost') heard = Date.now()
    eventListeners.forEach((l) => l(type, data))
    if (type === 'open') {
      if ((data as { missed?: boolean } | null)?.missed) batch.soon(['/*'])
      return
    }
    const d = data as { monitorId?: number; id?: number; machineId?: number } | null
    if (type === 'heartbeat' && d?.monitorId) {
      updateQueries<BeatsByMonitor>(/^\/monitors\/heartbeats\?/, (m, key) => appendBeats(m, [data as BeatEvent], Number(new URL(key, 'http://x').searchParams.get('limit')) || 90))
      batch.soon([`/monitors/${d.monitorId}/`])
    }
    if (type === 'monitor' && d?.id) {
      const ev = data as MonitorEvent
      batch.soon([`/monitors/${ev.id}`])
      if (ev.same) {
        updateQueries<Monitor[]>(/^\/monitors($|\?)/, (l) => mergeMonitor(l, ev))
        updateQueries<Service[]>(/^\/services($|\?)/, (l) => mergeServices(l, ev))
        EVENT_KEYS.monitor.forEach((k) => markStale(...parse(k)))
        batch.later(DERIVED)
        return
      }
    }
    if (type === 'machine' && d?.id) batch.soon([`/machines/${d.id}`])
    if (type === 'packages' && d?.machineId) batch.soon([`/machines/${d.machineId}/packages`])
    batch.soon(EVENT_KEYS[type] ?? [])
  }, changed)
  return () => {
    stop()
    batch.stop()
  }
}
