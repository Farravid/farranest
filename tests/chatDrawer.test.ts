import { test } from 'node:test'
import assert from 'node:assert/strict'
import { closeChat, drawerState, openChat, takeRequest } from '../src/lib/chatDrawer.ts'

test('a question asked from a button is sent once, also after closing the chat and opening it again', () => {
  openChat({ prompt: 'Why is it down?', send: true, fresh: true })
  assert.deepEqual(takeRequest(), { text: 'Why is it down?', send: true, fresh: true })
  assert.equal(drawerState().request, null)
  closeChat()
  openChat()
  assert.equal(takeRequest(), null)
})
