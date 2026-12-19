import { test } from 'node:test'
import assert from 'node:assert/strict'
import type { MapDiagram } from '../src/api/types.ts'
import { diagramLabel, orderDiagrams, pageUrl, tokenRefreshDelay } from '../src/lib/map.ts'

const d = (name: string, title = ''): MapDiagram => ({ name, title, type: 'architecture', generatedAt: '2026-01-01T00:00:00Z', by: 'rules', story: false })

test('overview comes first, then machines, then the rest, keeping server order', () => {
  const out = orderDiagrams([d('backups'), d('machine-b'), d('overview'), d('machine-a'), d('flows')])
  assert.deepEqual(out.map((x) => x.name), ['overview', 'machine-b', 'machine-a', 'backups', 'flows'])
})

test('a machine tab shows the machine name from the part of its title before the colon', () => {
  assert.equal(diagramLabel(d('machine-atlas', 'atlas: what runs on it'), 'Overview'), 'atlas')
  assert.equal(diagramLabel(d('machine-nas-1', 'NAS 1: what runs on it'), 'Overview'), 'NAS 1')
  assert.equal(diagramLabel(d('machine-atlas', 'atlas'), 'Overview'), 'atlas')
  assert.equal(diagramLabel(d('overview', 'Homelab overview'), 'Vista general'), 'Vista general')
  assert.equal(diagramLabel(d('backups', 'Where backups go'), 'Overview'), 'Where backups go')
})

test('the token is renewed five minutes before it expires, never in under 30 s', () => {
  const now = Date.parse('2026-01-01T00:00:00Z')
  assert.equal(tokenRefreshDelay('2026-01-01T04:00:00Z', now), 4 * 3600_000 - 5 * 60_000)
  assert.equal(tokenRefreshDelay('2026-01-01T00:02:00Z', now), 30_000)
  assert.equal(tokenRefreshDelay('nonsense', now), 30_000)
})

test('the page URL points at the story when asked and changes with each generation', () => {
  assert.equal(pageUrl('abc', 'overview', false, 'v1'), 'api/v1/map/t/abc/overview.html?v=v1')
  assert.equal(pageUrl('abc', 'overview', true, 'v1'), 'api/v1/map/t/abc/overview-story.html?v=v1')
})
