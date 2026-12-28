import type { Monitor, Service } from '../api/types'

/** A monitor event. `same`: the check changed nothing but what moves with every check, and the event brings that. */
export type MonitorEvent = Monitor & { same?: boolean }

/** The list with the event's monitor in place; what only the list says about it (its place) stays. */
export function mergeMonitor(list: Monitor[], { same: _, ...ev }: MonitorEvent): Monitor[] {
  return list.map((m) => (m.id === ev.id ? { ...m, ...ev } : m))
}

/**
 * The services the monitor watches, with its latest check. The list keeps the 30 latencies the API gives. They come
 * without a time, so one equal to the last is taken for the same check: a list just fetched may already have it.
 */
export function mergeServices(list: Service[], ev: MonitorEvent): Service[] {
  const ms = ev.latencyMs ?? 0
  return list.map((s) =>
    s.monitorId === ev.id ? { ...s, status: ev.status, uptime24h: ev.uptime24h, latency: s.latency.at(-1) === ms ? s.latency : [...s.latency, ms].slice(-30) } : s,
  )
}

const SOON = 400
const LATER = 15_000

/**
 * Batches refreshes. `soon` waits just long enough for a burst to become one; `later` runs at most every 15 s.
 * Neither wait starts over with each event: with many monitors they never stop coming.
 */
export function batcher(refresh: (key: string) => void) {
  const soon = new Set<string>()
  const later = new Set<string>()
  let soonTimer: ReturnType<typeof setTimeout> | undefined
  let laterTimer: ReturnType<typeof setTimeout> | undefined
  const run = (keys: Set<string>) => {
    const batch = [...keys]
    keys.clear()
    for (const k of batch) {
      later.delete(k)
      refresh(k)
    }
  }
  return {
    soon(keys: string[]) {
      keys.forEach((k) => soon.add(k))
      soonTimer ??= setTimeout(() => {
        soonTimer = undefined
        run(soon)
      }, SOON)
    },
    later(keys: string[]) {
      keys.forEach((k) => later.add(k))
      laterTimer ??= setTimeout(() => {
        laterTimer = undefined
        run(later)
      }, LATER)
    },
    stop() {
      clearTimeout(soonTimer)
      clearTimeout(laterTimer)
    },
  }
}
