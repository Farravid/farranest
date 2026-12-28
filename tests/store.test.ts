import { test, mock, beforeEach, afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { clearCache, due, entry, heardAt, invalidate, load, startLiveUpdates, watch } from '../src/api/store.ts'

// The real cache and client on a pretend hub: each request waits until the test answers it.
interface Asked {
  path: string
  answer: (body: unknown, status?: number) => Promise<void>
}
let asked: Asked[] = []
let source: FakeSource
let stops: (() => void)[] = []
const paths = () => asked.map((a) => a.path)
const flush = async () => {
  for (let i = 0; i < 20; i++) await Promise.resolve()
}

class FakeSource extends EventTarget {
  onopen?: () => void
  onerror?: () => void
  closed = false
  constructor() {
    super()
    source = this
  }
  close() {
    this.closed = true
  }
}
Object.assign(globalThis, {
  EventSource: FakeSource,
  document: Object.assign(new EventTarget(), { hidden: false }),
  fetch: (url: string) =>
    new Promise((resolve) => {
      const answer = (body: unknown, status = 200) => {
        resolve({ status, headers: new Headers({ 'content-type': 'application/json' }), json: async () => body })
        return flush()
      }
      asked.push({ path: url.replace('api/v1', ''), answer })
    }),
})

const send = (type: string, data: unknown) => source.dispatchEvent(new MessageEvent(type, { data: JSON.stringify(data) }))
const live = (lang = 'en') => {
  const stop = startLiveUpdates(lang)
  stops.push(stop)
  return stop
}
/** Shows a key on the page and answers its first request. */
const shown = async (key: string, data: unknown) => {
  stops.push(watch(key, () => {}))
  void load(key)
  await asked.at(-1)!.answer(data)
  asked = []
}
const mon = (id: number, status: string, latencyMs: number) => ({ id, status, latencyMs, uptime24h: 99 })
const svc = (monitorId: number, status: string, latency: number[]) => ({ id: `s${monitorId}`, monitorId, status, uptime24h: 1, latency })
const beat = (t: number, s: string) => ({ t, s, ms: 5 })

beforeEach(() => {
  mock.timers.enable({ apis: ['setTimeout'] })
  asked = []
})
afterEach(() => {
  stops.forEach((f) => f())
  stops = []
  clearCache()
  mock.timers.reset()
})

test('coming back after a cut refreshes what is shown; the first connection does not', async () => {
  await shown('/audit', [])
  live()
  source.onopen!()
  mock.timers.tick(1000)
  assert.deepEqual(paths(), [])
  source.onerror!()
  mock.timers.tick(1000)
  source.onopen!()
  mock.timers.tick(1000)
  assert.deepEqual(paths(), ['/audit'])
})

test('another language opens the events again and refreshes what is shown', async () => {
  await shown('/audit', [])
  const stop = live('en')
  source.onopen!()
  const before = source
  stop()
  live('es')
  assert.ok(before.closed)
  assert.notEqual(source, before)
  source.onopen!()
  mock.timers.tick(1000)
  assert.deepEqual(paths(), ['/audit'])
  live('en') // as the other tests expect it
})

test('a check that arrives while its list is being fetched survives the older answer', async () => {
  live()
  const beats = '/monitors/heartbeats?limit=2'
  await shown(beats, { 1: [beat(1, 'up')] })
  await shown('/monitors', [mon(1, 'up', 5)])
  await shown('/services', [svc(1, 'up', [5])])
  for (const key of [beats, '/monitors', '/services']) void load(key)
  send('heartbeat', { monitorId: 1, ...beat(2, 'down') })
  send('monitor', { ...mon(1, 'up', 8), same: true })
  await asked[0].answer({ 1: [beat(1, 'up')] })
  await asked[1].answer([mon(1, 'up', 5)])
  await asked[2].answer([svc(1, 'up', [5])])
  assert.deepEqual(entry(beats).data, { 1: [beat(1, 'up'), beat(2, 'down')] })
  assert.equal((entry('/monitors').data as { latencyMs: number }[])[0].latencyMs, 8)
  assert.deepEqual((entry('/services').data as { latency: number[] }[])[0].latency, [5, 8])
})

test('a check that arrives during the first fetch is kept, and only once if the answer already has it', async () => {
  live()
  const beats = '/monitors/heartbeats?limit=9'
  for (const key of [beats, '/services']) {
    stops.push(watch(key, () => {}))
    void load(key)
  }
  send('heartbeat', { monitorId: 1, ...beat(2, 'down') })
  send('heartbeat', { monitorId: 1, ...beat(3, 'down') })
  send('monitor', { ...mon(1, 'down', 8), same: true })
  await asked[0].answer({ 1: [beat(1, 'up'), beat(2, 'down')] })
  await asked[1].answer([svc(1, 'down', [5, 8])])
  assert.deepEqual(entry(beats).data, { 1: [beat(1, 'up'), beat(2, 'down'), beat(3, 'down')] })
  assert.deepEqual((entry('/services').data as { latency: number[] }[])[0].latency, [5, 8])
})

test('a check that changes nothing updates the lists in place, and what is worked out from them within 15 s', async () => {
  live()
  await shown('/monitors', [mon(1, 'up', 5)])
  await shown('/services', [svc(1, 'up', [5])])
  await shown('/uptime/summary', {})
  send('monitor', { ...mon(1, 'up', 8), same: true })
  assert.equal((entry('/monitors').data as { latencyMs: number }[])[0].latencyMs, 8)
  assert.deepEqual((entry('/services').data as { latency: number[] }[])[0].latency, [5, 8])
  mock.timers.tick(14_000)
  assert.deepEqual(paths(), [])
  mock.timers.tick(1000)
  assert.deepEqual(paths(), ['/uptime/summary'])
})

test('what changes while it is being fetched is fetched again', async () => {
  await shown('/audit', [])
  void load('/audit')
  invalidate('/audit')
  assert.equal(asked.length, 1)
  await asked[0].answer(['before'])
  assert.equal(asked.length, 2)
  await asked[1].answer(['after'])
  assert.equal(asked.length, 2)
  assert.deepEqual(entry('/audit').data, ['after'])
})

test('what failed to load is asked for again by whoever shows it next', async () => {
  void load('/audit')
  await asked[0].answer({ error: 'internal' }, 500)
  assert.equal(entry('/audit').error?.status, 500)
  assert.equal(entry('/audit').stale, true)
})

test('what is shown is as old as the last answer or event, not as the last failure', async () => {
  mock.timers.reset()
  mock.timers.enable({ apis: ['setTimeout', 'Date'], now: 1e12 })
  live()
  send('jobs', {})
  assert.equal(heardAt(), 1e12)
  mock.timers.tick(5000)
  void load('/audit')
  await asked[0].answer([])
  assert.equal(heardAt(), 1e12 + 5000)
  mock.timers.tick(5000)
  source.onerror!()
  void load('/audit')
  await asked[1].answer({ error: 'internal' }, 500)
  assert.equal(heardAt(), 1e12 + 5000)
})

test('an event refreshes the page of the thing it is about', async () => {
  live()
  const pages = { machine: '/machines/3', container: '/containers/c1', agent: '/agents/doctor' }
  for (const key of Object.values(pages)) await shown(key, {})
  await shown('/machines/3/metrics', [])
  for (const [type, key] of Object.entries(pages)) {
    asked = []
    send(type, { id: 3 })
    mock.timers.tick(400)
    assert.deepEqual(paths(), [key], type)
    await asked[0].answer({})
  }
})

test('the page listens to checks and to the chat, which refresh nothing by their name', async () => {
  const { onLiveEvent } = await import('../src/api/store.ts')
  const got: string[] = []
  stops.push(onLiveEvent((type) => got.push(type)))
  live()
  for (const type of ['heartbeat', 'chat-turn', 'jobs']) send(type, {})
  assert.deepEqual(got, ['heartbeat', 'chat-turn', 'jobs'])
})

test('the files of a snapshot are not read again: they never change', async () => {
  const ls = '/backups/repos/1/ls?snapshot=ab&path=%2F'
  await shown(ls, [])
  await shown('/backups/repos/1/snapshots', [])
  invalidate('/')
  assert.deepEqual(paths(), ['/backups/repos/1/snapshots'])
})

test('a hidden tab fetches nothing on its own', () => {
  const doc = document as unknown as { hidden: boolean }
  assert.equal(due('/machines', 30_000), true)
  doc.hidden = true
  try {
    assert.equal(due('/machines', 30_000), false)
  } finally {
    doc.hidden = false
  }
})
