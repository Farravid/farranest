import { test } from 'node:test'
import assert from 'node:assert/strict'
import { EVENT_KEYS, REVIEW_KEYS } from '../src/lib/eventKeys.ts'

test('removing something Farranest added refreshes what it ignores', () => {
  assert.ok(REVIEW_KEYS.includes('/ignored'))
  for (const event of ['review', 'services', 'discovered']) assert.ok(EVENT_KEYS[event].includes('/ignored'), event)
})
