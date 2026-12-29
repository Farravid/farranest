import { test } from 'node:test'
import assert from 'node:assert/strict'
import { closeChat, drawerState, openChat, showChatList, takeRequest } from '../src/lib/chatDrawer.ts'

test('a question asked from a button is sent once, also after closing the chat and opening it again', () => {
  openChat({ prompt: 'Why is it down?', send: true, fresh: true })
  assert.deepEqual(takeRequest(), { text: 'Why is it down?', send: true, fresh: true })
  assert.equal(drawerState().request, null)
  closeChat()
  openChat()
  assert.equal(takeRequest(), null)
})

test('the list opens when asked for, and any other way into the chat shows the conversation', () => {
  openChat({ list: true })
  assert.equal(drawerState().list, true)
  openChat({ prompt: 'Why is it down?', send: true, fresh: true })
  assert.equal(drawerState().list, false)
  takeRequest()
  showChatList(true)
  closeChat()
  openChat()
  assert.equal(drawerState().list, false)
})
