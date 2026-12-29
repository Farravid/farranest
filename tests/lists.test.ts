import { test } from 'node:test'
import assert from 'node:assert/strict'
import { parseCodes, parseList } from '../src/lib/lists.ts'

test('typed lists keep only whole entries', () => {
  assert.deepEqual(parseCodes('401, 403'), [401, 403])
  assert.deepEqual(parseCodes('4'), [])
  assert.deepEqual(parseList('a, '), ['a'])
})
