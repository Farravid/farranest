import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { ignoredName, removedLink } from '../src/lib/ignored.ts'
import { es } from '../src/i18n/es.ts'

const at = '2026-01-01T00:00:00Z'
const t = (k: string) => (es as Record<string, string>)[k]

test('an ignored threshold is named in the language of the page', () => {
  const it = { kind: 'threshold', ref: '1:disk:/srv/media:warning', name: 'disk /srv/media', metric: 'disk', target: '/srv/media', at } as const
  assert.notEqual(ignoredName(it, t), it.name)
  assert.equal(ignoredName(it, t), `${es['metric.disk']} /srv/media`)
  assert.equal(ignoredName({ ...it, metric: 'cpuTemp', target: '' }, t), es['metric.cpuTemp'])
})

test('the rest keep the name they have', () => {
  assert.equal(ignoredName({ kind: 'container', ref: '1:watchtower', name: 'watchtower', at }, t), 'watchtower')
})

// The page can't be loaded here (no DOM), so this reads it.
test('the list names everything with ignoredName', () => {
  const page = readFileSync(new URL('../src/pages/Home.tsx', import.meta.url), 'utf8')
  const list = page.match(/^function IgnoredItems\([^]*?^}/m)?.[0] ?? ''
  assert.equal(list.match(/ignoredName\(it, t\)/g)?.length, 3) // the row, the button's label and the notice
  assert.doesNotMatch(list, /\bit\.name\b/)
})

test('removing a service or a container from the review links to the ignored list', () => {
  assert.equal(removedLink('container'), '/?ignored=1')
  assert.equal(removedLink('service'), '/?ignored=1')
  assert.equal(removedLink('monitor'), undefined)
  const review = readFileSync(new URL('../src/pages/OverviewSections.tsx', import.meta.url), 'utf8')
  assert.match(review, /removedLink\(r\.resource\)/)
})
