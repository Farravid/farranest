import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { en } from '../src/i18n/en.ts'
import { es } from '../src/i18n/es.ts'
import { fill } from '../src/i18n/fill.ts'

test('every job source the server sends has its sentence in both languages', () => {
  const types = readFileSync(new URL('../src/api/types.ts', import.meta.url), 'utf8')
  const m = /source: ('[a-z]+'(?: \| '[a-z]+')*)\n/.exec(types.slice(types.indexOf("source: 'systemd'") - 10))
  assert.ok(m, 'job source union not found in types.ts')
  for (const src of m[1].split(' | ').map((s) => s.slice(1, -1))) {
    const key = `bk.source.${src}` as keyof typeof es
    assert.ok(en[key] && es[key], `${key} missing`)
  }
})

test('every Proxmox node status has its words in both languages', () => {
  const types = readFileSync(new URL('../src/api/types.ts', import.meta.url), 'utf8')
  const m = /interface ProxmoxNode \{[^}]*status: ('[a-z]+'(?: \| '[a-z]+')*)\n/.exec(types)
  assert.ok(m, 'ProxmoxNode status union not found in types.ts')
  for (const st of m[1].split(' | ').map((s) => s.slice(1, -1))) {
    const key = `pve.node.${st}` as keyof typeof es
    assert.ok(en[key] && es[key], `${key} missing`)
  }
})

test('a value with $ patterns is put in as written', () => {
  assert.equal(fill('No match for {q}', { q: 'a$$b$&' }), 'No match for a$$b$&')
})
