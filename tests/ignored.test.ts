import { test } from 'node:test'
import assert from 'node:assert/strict'
import { ignoredName } from '../src/lib/ignored.ts'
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
