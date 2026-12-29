import { test } from 'node:test'
import assert from 'node:assert/strict'
import { containerStatus } from '../src/lib/containerStatus.ts'

test('health and state give one status', () => {
  assert.equal(containerStatus({ state: 'running', health: 'unhealthy' }), 'down')
  assert.equal(containerStatus({ state: 'running', health: 'starting' }), 'degraded')
  assert.equal(containerStatus({ state: 'created' }), 'unknown')
})
