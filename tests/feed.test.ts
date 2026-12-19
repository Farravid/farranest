import { test } from 'node:test'
import assert from 'node:assert/strict'
import { cutAtLoadedEdge } from '../src/lib/feed.ts'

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
