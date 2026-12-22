import { test } from 'node:test'
import assert from 'node:assert/strict'
import { checkableFrom, checkFromChoices } from '../src/lib/checkFrom.ts'

const machines = [
  { id: 1, name: 'atlas', status: 'up' as const, checks: 'ready' as const },
  { id: 2, name: 'tower', status: 'off' as const, checks: 'offline' as const },
  { id: 3, name: 'nas', status: 'up' as const, checks: 'disabled' as const },
  { id: 4, name: 'pi', status: 'up' as const, checks: 'old' as const },
  { id: 5, name: 'stranger', status: 'pending' as const, checks: 'ready' as const },
]

test('only machines that can check are offered, the rest say why', () => {
  const { offered, unavailable } = checkFromChoices(machines, 0)
  assert.deepEqual(offered.map((m) => m.name), ['atlas'])
  assert.deepEqual(unavailable.map((m) => [m.name, m.why]), [['tower', 'offline'], ['nas', 'disabled'], ['pi', 'old']])
})

test('the machine already chosen stays selectable while it is off', () => {
  assert.deepEqual(checkFromChoices(machines, 2).offered.map((m) => m.name), ['atlas', 'tower'])
})

test('an agent only checks what needs nothing from the hub', () => {
  assert.deepEqual((['http', 'tcp', 'ping', 'dns', 'docker', 'tls', 'domain', 'push'] as const).filter(checkableFrom), ['http', 'tcp', 'ping', 'dns'])
})
