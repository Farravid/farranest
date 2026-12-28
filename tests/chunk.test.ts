import { test, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { importChunk } from '../src/lib/chunk.ts'

let reloads = 0
let up = true
const kept = new Map<string, string>()
Object.assign(globalThis, {
  location: { reload: () => reloads++ },
  sessionStorage: { getItem: (k: string) => kept.get(k) ?? null, setItem: (k: string, v: string) => kept.set(k, v) },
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
  assert.equal(await importChunk(async () => 7), 7)
  assert.equal(reloads, 0)
})

test('a file of an old version reloads the page, once', async () => {
  void importChunk(gone)
  await settle()
  assert.equal(reloads, 1)
  await assert.rejects(importChunk(gone))
  assert.equal(reloads, 1)
})

test('without connection the page stays and the error is told', async () => {
  up = false
  await assert.rejects(importChunk(gone))
  assert.equal(reloads, 0)
})
