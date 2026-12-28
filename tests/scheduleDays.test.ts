import { test } from 'node:test'
import assert from 'node:assert/strict'
import { scheduleDays } from '../src/lib/scheduleDays.ts'

test('a range is every day in it, a list only the named ones', () => {
  assert.deepEqual(scheduleDays('Mon..Fri'), ['mon', 'tue', 'wed', 'thu', 'fri'])
  assert.deepEqual(scheduleDays('Mon,Fri'), ['mon', 'fri'])
  assert.equal(scheduleDays('Mon,Foo'), null)
})
