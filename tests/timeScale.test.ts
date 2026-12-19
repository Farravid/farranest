import { test } from 'node:test'
import assert from 'node:assert/strict'
import { bucket, domain, gapBreaks, nearest } from '../src/lib/timeScale.ts'

const MIN = 60_000
const HOUR = 60 * MIN

test('the domain is the chosen range ending now', () => {
  const now = Date.UTC(2026, 11, 18, 14)
  assert.deepEqual(domain('24h', now), [now - 24 * HOUR, now])
})

test('a 7 h hole between per-minute samples breaks the line', () => {
  const ts = [0, 1, 2, 3, 4, 424, 425, 426].map((m) => m * MIN)
  assert.deepEqual(gapBreaks(ts), [false, false, false, false, false, true, false, false])
})

test('samples 5 h apart from a machine off for the rest of the day keep their place', () => {
  // The bug: 5 h of data stretched over a 24 h chart. Bucketed points keep
  // their own times, so they cover only the hours they were taken in.
  const now = Date.UTC(2026, 11, 18, 21)
  const [t0, t1] = domain('24h', now)
  const raw = Array.from({ length: 300 }, (_, i) => ({ t: now - 12 * HOUR + i * MIN, v: 10 }))
  const pts = bucket(raw, t0, t1, 96)
  const first = Number(pts[0].t)
  const last = Number(pts[pts.length - 1].t)
  assert.ok(first >= now - 12 * HOUR && last <= now - 7 * HOUR, `${(first - t0) / HOUR} h .. ${(last - t0) / HOUR} h`)
  assert.ok(pts.length <= 96)
})

test('a bucket with only missing readings stays null, not zero', () => {
  const now = 100 * MIN
  const raw = [
    { t: now - 3 * MIN, v: null },
    { t: now - 2 * MIN, v: null },
    { t: now - MIN, v: 4 },
  ]
  const pts = bucket(raw, now - 4 * MIN, now, 2)
  assert.deepEqual(pts.map((p) => p.v), [null, 4])
})

test('nearest picks the closest sample in time', () => {
  const ts = [0, 10, 100]
  assert.equal(nearest(ts, -5), 0)
  assert.equal(nearest(ts, 6), 1)
  assert.equal(nearest(ts, 54), 1)
  assert.equal(nearest(ts, 56), 2)
  assert.equal(nearest(ts, 500), 2)
})
