import type { Heartbeat } from '../api/types'

export type BeatsByMonitor = Record<string, Heartbeat[]>

/** A heartbeat event carries its monitor. */
export type BeatEvent = Heartbeat & { monitorId: number }

/**
 * The map of latest checks with new ones appended, keeping the newest `limit` per monitor.
 * A monitor without checks yet gets an entry; a check already there (same time) is skipped. The input is not changed.
 */
export function appendBeats(map: BeatsByMonitor, events: BeatEvent[], limit: number): BeatsByMonitor {
  let out = map
  for (const { monitorId, ...beat } of events) {
    const key = String(monitorId)
    const have = out[key] ?? []
    if (have.some((b) => b.t === beat.t)) continue
    if (out === map) out = { ...map }
    out[key] = [...have, beat].slice(-limit)
  }
  return out
}
