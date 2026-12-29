import { test } from 'node:test'
import assert from 'node:assert/strict'
import { draftCreated, draftOf, draftRefused, withDraft } from '../src/lib/chatDrafts.ts'

test('what is written in one conversation stays in it when another is opened', () => {
  const d = withDraft(withDraft({}, 7, 'and the disks?'), null, 'new idea')
  assert.equal(draftOf(d, 7), 'and the disks?')
  assert.equal(draftOf(d, null), 'new idea')
  assert.equal(draftOf(d, 8), '')
})

test('what is typed while a conversation is being created goes with it', () => {
  const d = draftCreated(withDraft({}, null, 'one more thing'), 9)
  assert.equal(draftOf(d, 9), 'one more thing')
  assert.equal(draftOf(d, null), '')
})

test('a refused message returns to its own box, before what was typed since', () => {
  const d = draftRefused(withDraft(withDraft({}, 7, 'and now?'), 8, 'other'), 7, 'why?')
  assert.equal(draftOf(d, 7), 'why?\nand now?')
  assert.equal(draftOf(d, 8), 'other')
  assert.equal(draftOf(draftRefused({}, null, 'why?'), null), 'why?')
})
