import { test } from 'node:test'
import assert from 'node:assert/strict'
import { cutAtLoadedEdge, mergeRows, withPage } from '../src/lib/feed.ts'

const at = (...t: number[]) => t.map((x) => ({ at: x }))

test('without sources left to load nothing is cut', () => {
  assert.deepEqual(cutAtLoadedEdge(at(30, 20, 10), []), at(30, 20, 10))
  assert.deepEqual(cutAtLoadedEdge(at(30, 20, 10), [0]), at(30, 20, 10))
})

test('the merge stops at the newest oldest-loaded row of a source with more', () => {
  // Source A loaded down to 20 and has more; source B is complete. Rows older than 20 could be A's.
  assert.deepEqual(cutAtLoadedEdge(at(30, 25, 20, 15, 5), [20]), at(30, 25, 20))
  // Two sources with more: the newer edge wins.
  assert.deepEqual(cutAtLoadedEdge(at(30, 25, 20, 15, 5), [15, 25]), at(30, 25))
})

test('mergeRows keeps one row per id, the newest page first', () => {
  const newest = [{ id: 9, v: 'new' }, { id: 8, v: 'new' }, { id: 7, v: 'new' }]
  const older = [{ id: 8, v: 'old' }, { id: 7, v: 'old' }, { id: 6, v: 'old' }]
  assert.deepEqual(mergeRows(newest, older), [{ id: 9, v: 'new' }, { id: 8, v: 'new' }, { id: 7, v: 'new' }, { id: 6, v: 'old' }])
})

test('after showing more, a row that arrives does not push another one out', () => {
  const ids = (...n: number[]) => n.map((id) => ({ id }))
  const older = withPage(ids(6, 5, 4), ids(3, 2, 1))
  assert.deepEqual(mergeRows(ids(7, 6, 5), older), ids(7, 6, 5, 4, 3, 2, 1))
})
