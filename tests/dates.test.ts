import { test } from 'node:test'
import assert from 'node:assert/strict'
import { endOfDay, sameDay } from '../src/lib/dates.ts'

test('a key that expires on a day lasts until that day ends here', () => {
  const d = endOfDay('2026-07-10')
  assert.deepEqual([d.getDate(), d.getHours(), d.getMinutes(), d.getSeconds()], [10, 23, 59, 59])
})

test('a window ending another day is told apart', () => {
  assert.equal(sameDay(new Date(2026, 6, 10, 22).toISOString(), new Date(2026, 6, 13, 6).toISOString()), false)
  assert.equal(sameDay(new Date(2026, 6, 10, 1).toISOString(), new Date(2026, 6, 10, 23).toISOString()), true)
})
