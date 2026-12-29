import { test } from 'node:test'
import assert from 'node:assert/strict'
import { scrollOnNav } from '../src/lib/routes.ts'

test('a new page starts at the top, a filter change stays put, going back returns', () => {
  assert.equal(scrollOnNav('/monitors', '/monitors/3'), 0)
  assert.equal(scrollOnNav('/monitors?type=http', '/monitors?type=dns'), null)
  assert.equal(scrollOnNav('/monitors/3', '/monitors', 4200), 4200)
})
