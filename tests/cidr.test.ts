import { test } from 'node:test'
import assert from 'node:assert/strict'
import { subnetOf } from '../src/lib/cidr.ts'

test('subnetOf clears the host bits', () => {
  assert.equal(subnetOf('192.0.2.10/24'), '192.0.2.0/24')
  assert.equal(subnetOf('198.51.100.77/26'), '198.51.100.64/26')
  assert.equal(subnetOf('203.0.113.9/32'), '203.0.113.9/32')
  assert.equal(subnetOf('10.1.2.3/8'), '10.0.0.0/8')
  assert.equal(subnetOf('fd00::1/64'), 'fd00::1/64')
})
