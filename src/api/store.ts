import { useCallback, useEffect, useState, useSyncExternalStore } from 'react'
import { api, ApiError, subscribe } from './client'
import { appendBeats, type BeatEvent, type BeatsByMonitor } from '../lib/beats'

// A small query cache keyed by API path. SSE events invalidate by path prefix.
interface Entry {
  data?: unknown
  error?: ApiError
  loading: boolean
  stale: boolean
  version: number
}

const cache = new Map<string, Entry>()
const listeners = new Map<string, Set<() => void>>()

function emit(key: string) {
  listeners.get(key)?.forEach((l) => l())
}

function entry(key: string): Entry {
  let e = cache.get(key)
  if (!e) {
    e = { loading: false, stale: true, version: 0 }
    cache.set(key, e)
  }
  return e
}

async function load(key: string) {
  const e = entry(key)
  if (e.loading) return
  cache.set(key, { ...e, loading: true })
  emit(key)
  try {
    const data = await api.get(key)
    cache.set(key, { data, loading: false, stale: false, version: e.version + 1 })
  } catch (err) {
    const error = err instanceof ApiError ? err : new ApiError(0, { error: 'unknown' })
    cache.set(key, { ...entry(key), error, loading: false, stale: false })
  }
  emit(key)
}

export function invalidate(prefix: string, exact = false) {
  for (const key of cache.keys()) {
    if (key === prefix || (!exact && key.startsWith(prefix))) {
      const e = entry(key)
      cache.set(key, { ...e, stale: true })
      if (listeners.get(key)?.size) void load(key)
    }
  }
}

export function setQueryData<T>(key: string, data: T) {
  const e = entry(key)
  cache.set(key, { ...e, data, stale: false, error: undefined })
  emit(key)
}

/** Replaces the cached value of every key that starts with prefix; keys not loaded yet are left alone. */
export function updateQueries<T>(prefix: string, fn: (data: T, key: string) => T) {
  for (const [key, e] of [...cache]) {
    if (key.startsWith(prefix) && e.data !== undefined) setQueryData(key, fn(e.data as T, key))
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

export function useQuery<T>(key: string | null, refetchMs?: number): QueryResult<T> {
  const sub = useCallback(
    (cb: () => void) => {
      if (!key) return () => {}
      let set = listeners.get(key)
      if (!set) listeners.set(key, (set = new Set()))
      set.add(cb)
      return () => set!.delete(cb)
    },
    [key],
  )
  const snap = useSyncExternalStore(sub, () => (key ? entry(key) : undefined))

  useEffect(() => {
    if (!key) return
    if (entry(key).stale) void load(key)
    if (!refetchMs) return
    const id = window.setInterval(() => void load(key), refetchMs)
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

// Live updates: batch invalidations so a burst of heartbeats causes one refetch.
// Exact keys: a heartbeat for one monitor must not refetch every other monitor's history.
const EVENT_KEYS: Record<string, string[]> = {
  monitor: ['/monitors', '/monitors?*', '/services', '/services?*', '/uptime/summary', '/backups', '/jobs*', '/packages'],
  incident: ['/incidents*', '/uptime/summary'],
  discovered: ['/discovered', '/discovery/providers'],
  services: ['/services', '/services?*'],
  audit: ['/audit'],
  settings: ['/settings', '/outbound', '/widgets', '/chat/status', '/proxmox', '/status-page'],
  machine: ['/machines'],
  container: ['/containers'],
  unit: [],
  review: ['/review', '/services', '/monitors'],
  runbook: ['/runbooks*'],
  approval: ['/approvals*', '/review', '/tasks*'],
  device: ['/devices*', '/widgets/devices'],
  scanner: ['/network/scanner'],
  update: ['/updates*', '/widgets/updates', '/services'],
  chat: ['/chat/conversations'],
  homelab: ['/homelab*'],
  pilot: ['/pilot*', '/review', '/monitors*', '/services*', '/devices*'],
  jobs: ['/backups', '/jobs*', '/packages'],
  packages: ['/packages'],
  tasks: ['/tasks*', '/jobs*', '/backups'],
  repos: ['/backups/repos*'],
  proxmox: ['/proxmox'],
  'config-file': ['/config-file', '/settings/notifications'],
}

type StatusListener = (type: string, data: unknown) => void
const eventListeners = new Set<StatusListener>()

export function onLiveEvent(l: StatusListener) {
  eventListeners.add(l)
  return () => {
    eventListeners.delete(l)
  }
}

export function startLiveUpdates() {
  const pending = new Set<string>()
  const beats: BeatEvent[] = []
  let timer: number | undefined
  return subscribe((type, data) => {
    eventListeners.forEach((l) => l(type, data))
    for (const k of EVENT_KEYS[type] ?? []) pending.add(k)
    const d = data as { monitorId?: number; id?: number } | null
    // The list's checks are patched with the event, not fetched again for every monitor.
    if (type === 'heartbeat' && d?.monitorId) beats.push(data as BeatEvent)
    if (type === 'heartbeat' && d?.monitorId) pending.add(`/monitors/${d.monitorId}/`)
    if (type === 'monitor' && d?.id) pending.add(`/monitors/${d.id}`)
    const mid = (data as { machineId?: number } | null)?.machineId
    if (type === 'packages' && mid) pending.add(`/machines/${mid}/packages`)
    window.clearTimeout(timer)
    timer = window.setTimeout(() => {
      // Keys ending in "/" or "*" are prefixes ("*" is dropped); the rest are exact.
      pending.forEach((k) => (k.endsWith('*') ? invalidate(k.slice(0, -1)) : invalidate(k, !k.endsWith('/'))))
      pending.clear()
      const batch = beats.splice(0)
      if (batch.length)
        updateQueries<BeatsByMonitor>('/monitors/heartbeats?', (m, key) => appendBeats(m, batch, Number(new URL(key, 'http://x').searchParams.get('limit')) || 90))
    }, 400)
  })
}
