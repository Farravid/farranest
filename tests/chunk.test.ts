import { test, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { ChunkError, importChunk } from '../src/lib/chunk.ts'

let reloads = 0
let up = true
const kept = new Map<string, string>()
Object.assign(globalThis, {
  location: { reload: () => reloads++ },
  sessionStorage: { getItem: (k: string) => kept.get(k) ?? null, setItem: (k: string, v: string) => kept.set(k, v), removeItem: (k: string) => kept.delete(k) },
  fetch: async () => {
    if (!up) throw new TypeError('offline')
    return { ok: true }
  },
})
const gone = () => Promise.reject(new TypeError('Failed to fetch dynamically imported module'))
const settle = () => new Promise((r) => setTimeout(r, 5))

beforeEach(() => {
  reloads = 0
  up = true
  kept.clear()
})

test('a file that loads is returned as it is', async () => {
  assert.equal(await importChunk('a', async () => 7), 7)
  assert.equal(reloads, 0)
})

test('a file of an old version reloads the page, once however long it takes to fail', async (t) => {
  void importChunk('a', gone)
  await settle()
  assert.equal(reloads, 1)
  t.mock.method(Date, 'now', () => 4e12)
  await assert.rejects(importChunk('a', gone), (e) => e instanceof ChunkError && !e.offline)
  assert.equal(reloads, 1)
})

test('another file reloads it too, and the same one once it has loaded in between', async () => {
  void importChunk('a', gone)
  await settle()
  void importChunk('b', gone)
  await settle()
  assert.equal(reloads, 2)
  await importChunk('b', async () => 7)
  void importChunk('b', gone)
  await settle()
  assert.equal(reloads, 3)
})

test('what shows over a page never reloads it', async () => {
  await assert.rejects(importChunk('a', gone, true), (e) => e instanceof ChunkError && !e.offline)
  assert.equal(reloads, 0)
})

test('without connection the page stays and the error says so', async () => {
  up = false
  await assert.rejects(importChunk('a', gone), (e) => e instanceof ChunkError && e.offline)
  assert.equal(reloads, 0)
})
