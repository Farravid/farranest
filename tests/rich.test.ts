import { test } from 'node:test'
import assert from 'node:assert/strict'
import { listItem, plainRich, splitRich } from '../src/lib/rich.ts'

test('splitRich marks the <code> parts', () => {
  assert.deepEqual(splitRich('Set in <code>/etc/farranest/agent.yml</code> on the machine.'), [
    { text: 'Set in ', code: false },
    { text: '/etc/farranest/agent.yml', code: true },
    { text: ' on the machine.', code: false },
  ])
  assert.deepEqual(splitRich('No markers'), [{ text: 'No markers', code: false }])
})

test('plainRich drops the markers', () => {
  assert.equal(plainRich('Edit <code>agent.yml</code> now'), 'Edit agent.yml now')
})

test('a numbered item keeps the number it was written with', () => {
  assert.deepEqual(listItem('2. delete the volume'), { ordered: true, start: 2, text: 'delete the volume' })
  assert.equal(listItem('  - a')?.ordered, false)
  assert.equal(listItem('plain text'), null)
})
