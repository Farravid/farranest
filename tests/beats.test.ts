import { test } from 'node:test'
import assert from 'node:assert/strict'
import { appendBeats } from '../src/lib/beats.ts'

const beat = (monitorId: number, t: number) => ({ monitorId, t, status: 'up' as const, latency: 5, message: '' })

test('appendBeats adds the check to its monitor and keeps the newest limit', () => {
  const map = { '1': [{ t: 1, status: 'up' as const, latency: 5, message: '' }, { t: 2, status: 'up' as const, latency: 5, message: '' }], '2': [] }
  const next = appendBeats(map, [beat(1, 3), beat(2, 3)], 2)
  assert.deepEqual(next['1'].map((b) => b.t), [2, 3])
  assert.deepEqual(next['2'].map((b) => b.t), [3])
  assert.equal(map['1'].length, 2, 'the input is not changed')
})

test('appendBeats ignores a check it already has', () => {
  const map = { '1': [{ t: 1, status: 'up' as const, latency: 5, message: '' }] }
  assert.equal(appendBeats(map, [beat(1, 1)], 30), map)
})
