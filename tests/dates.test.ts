import { test } from 'node:test'
import assert from 'node:assert/strict'
import { endOfDay, notEnded, sameDay, windowErrors } from '../src/lib/dates.ts'

test('a key that expires on a day lasts until that day ends here', () => {
  const d = endOfDay('2026-07-10')
  assert.deepEqual([d.getDate(), d.getHours(), d.getMinutes(), d.getSeconds()], [10, 23, 59, 59])
})

test('a window ending another day is told apart', () => {
  assert.equal(sameDay(new Date(2026, 6, 10, 22).toISOString(), new Date(2026, 6, 13, 6).toISOString()), false)
  assert.equal(sameDay(new Date(2026, 6, 10, 1).toISOString(), new Date(2026, 6, 10, 23).toISOString()), true)
})

test('only a finished one-off window is dropped', () => {
  const now = Date.parse('2026-07-10T12:00:00Z')
  const at = (h: number) => new Date(now + h * 3_600_000).toISOString()
  assert.equal(notEnded({ recurrence: 'none', endsAt: at(-1) }, now), false)
  assert.equal(notEnded({ recurrence: 'none', endsAt: at(1) }, now), true)
  assert.equal(notEnded({ recurrence: 'weekly', endsAt: at(-100), nextEndsAt: at(5) }, now), true)
})

test('an emptied date is reported on its field', () => {
  assert.deepEqual(windowErrors('', '2026-07-10T10:00'), { startsAt: 'required' })
  assert.deepEqual(windowErrors('2026-07-10T10:00', ''), { endsAt: 'required' })
  assert.deepEqual(windowErrors('2026-07-10T10:00', '2026-07-10T09:00'), { endsAt: 'end' })
  assert.deepEqual(windowErrors('2026-07-10T10:00', '2026-07-10T11:00'), {})
})
