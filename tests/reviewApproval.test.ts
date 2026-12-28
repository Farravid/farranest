import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { approvalBody } from '../src/lib/reviewApproval.ts'

const card = { sha256: 'ab', seen: 's1', shown: 'id' }

test('a command is approved with the card in view', () => {
  assert.deepEqual(approvalBody({ command: true }, card), { sha256: 'ab', seen: 's1' })
})

test('a command without its card has nothing to approve', () => {
  assert.equal(approvalBody({ command: true }), null)
  assert.equal(approvalBody({ command: true }, null), null)
  assert.equal(approvalBody({ command: true }, { sha256: 'ab', seen: '' }), null)
})

test('the rest is approved as always', () => {
  assert.deepEqual(approvalBody({}), {})
})

// With a second list to tell the commands, a late or failed one showed them as
// ordinary cards.
test('the list itself says what is a command', () => {
  const page = readFileSync(new URL('../src/pages/OverviewSections.tsx', import.meta.url), 'utf8')
  assert.doesNotMatch(page, /action=command\.run/)
  assert.match(page, /r\.command \?/)
})
