import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { en } from '../src/i18n/en.ts'
import { es } from '../src/i18n/es.ts'

test('every job source the server sends has its sentence in both languages', () => {
  const types = readFileSync(new URL('../src/api/types.ts', import.meta.url), 'utf8')
  const m = /source: ('[a-z]+'(?: \| '[a-z]+')*)\n/.exec(types.slice(types.indexOf("source: 'systemd'") - 10))
  assert.ok(m, 'job source union not found in types.ts')
  for (const src of m[1].split(' | ').map((s) => s.slice(1, -1))) {
    const key = `bk.source.${src}` as keyof typeof es
    assert.ok(en[key] && es[key], `${key} missing`)
  }
})
