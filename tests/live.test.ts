import { test, mock } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import type { Monitor, Service } from '../src/api/types.ts'
import { batcher, mergeMonitor, mergeServices } from '../src/lib/live.ts'
import { liveSource } from '../src/lib/liveSource.ts'

const mon = (id: number, latencyMs: number) => ({ id, name: `m${id}`, status: 'up', latencyMs, uptime24h: 99 }) as unknown as Monitor

test('a check updates its monitor and leaves the rest', () => {
  const list = [mon(1, 5), mon(2, 5)]
  const next = mergeMonitor(list, { ...mon(2, 8), same: true })
  assert.equal(next[0], list[0])
  assert.equal(next[1].latencyMs, 8)
  assert.ok(!('same' in next[1]))
})

test('a check updates the services of its monitor, with 30 latencies at most', () => {
  const s = (id: string, monitorId: number) => ({ id, monitorId, status: 'down', uptime24h: 1, latency: Array(30).fill(1) }) as unknown as Service
  const next = mergeServices([s('a', 1), s('b', 2)], mon(2, 8))
  assert.equal(next[0].status, 'down')
  assert.deepEqual([next[1].status, next[1].uptime24h, next[1].latency.length, next[1].latency.at(-1)], ['up', 99, 30, 8])
})

test('events that never stop coming refresh now every 400 ms and later every 15 s', () => {
  mock.timers.enable({ apis: ['setTimeout'] })
  try {
    const got: string[] = []
    const b = batcher((k) => got.push(k))
    for (let ms = 0; ms < 30_000; ms += 100) {
      b.soon(['now'])
      b.later(['list'])
      mock.timers.tick(100)
    }
    assert.equal(got.filter((k) => k === 'now').length, 75)
    assert.equal(got.filter((k) => k === 'list').length, 2)
  } finally {
    mock.timers.reset()
  }
})

test('a hidden tab holds no connection, and says it missed events when it is back', () => {
  const open = new Set<FakeSource>()
  let last!: FakeSource
  class FakeSource extends EventTarget {
    onopen?: () => void
    onerror?: () => void
    constructor() {
      super()
      open.add((last = this))
    }
    close() {
      open.delete(this)
    }
  }
  const doc = Object.assign(new EventTarget(), { hidden: true })
  const g = globalThis as Record<string, unknown>
  g.EventSource = FakeSource
  g.document = doc
  mock.timers.enable({ apis: ['setTimeout'] })
  const show = (visible: boolean) => {
    doc.hidden = !visible
    doc.dispatchEvent(new Event('visibilitychange'))
  }
  try {
    const got: unknown[] = []
    const stop = liveSource('/events', ['jobs'], (type, data) => got.push([type, data]))
    assert.equal(open.size, 0, 'opened in the background')
    show(true)
    last.onopen!()
    last.dispatchEvent(new MessageEvent('jobs', { data: '{"id":1}' }))
    show(false)
    assert.equal(open.size, 0)
    show(true)
    last.onopen!()
    last.onerror!()
    show(false)
    mock.timers.tick(60_000)
    assert.equal(open.size, 0, 'a retry reopened it while hidden')
    show(true)
    assert.equal(open.size, 1)
    stop()
    show(true)
    assert.equal(open.size, 0)
    assert.deepEqual(got, [['open', { missed: true }], ['jobs', { id: 1 }], ['open', { missed: true }]])
  } finally {
    mock.timers.reset()
    delete g.EventSource
    delete g.document
  }
})

// client.ts can't be loaded here (its imports have no extension), so this reads it.
test('the page listens to every event that refreshes something', () => {
  assert.match(readFileSync(new URL('../src/api/client.ts', import.meta.url), 'utf8'), /liveSource\(.*Object\.keys\(EVENT_KEYS\)/)
})
