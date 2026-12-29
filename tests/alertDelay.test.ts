import { test } from 'node:test'
import assert from 'node:assert/strict'
import { alertDelay } from '../src/lib/alertDelay.ts'

test('the wait between retries never exceeds the interval', () => {
  assert.equal(alertDelay(5, 15, 60), 165)
  assert.equal(alertDelay(1, 15, 60), 0)
  assert.equal(alertDelay(3, 15, 60), 45)
})
