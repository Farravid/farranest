import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { ChatEvent, ChatMessage, ChatTurnEvent } from '../src/api/types.ts'
import { applyEvent, step } from '../src/lib/chatTurn.ts'

const msg = (id: number, role: ChatMessage['role'], text: string): ChatMessage => ({ id, role, text, createdAt: '', tools: [], error: null, stopped: false })
const ev = (turn: number, seq: number) => ({ conversationId: 1, turn, seq, event: 'delta', data: { messageId: 2, text: 'x' } }) as ChatTurnEvent

test('a page follows a turn from where it read it and asks again when it lost an event', () => {
  const at = { id: 100, seq: 4 }
  assert.equal(step(at, 0, ev(100, 4)), 'skip')
  assert.equal(step(at, 0, ev(100, 5)), 'apply')
  assert.equal(step(at, 0, ev(100, 6)), 'reload')
  assert.equal(step(null, 100, ev(200, 1)), 'apply')
  assert.equal(step(null, 100, ev(200, 3)), 'reload')
  assert.equal(step(null, 100, ev(100, 9)), 'skip')
})

test('what was written midway takes its place after the step under way', () => {
  let list = [msg(1, 'user', 'look'), msg(2, 'assistant', ''), msg(-5, 'user', 'and the disks')]
  const events: ChatEvent[] = [
    { event: 'message', data: { message: msg(3, 'queued', 'and the disks') } },
    { event: 'delta', data: { messageId: 2, text: 'Looking' } },
    { event: 'message', data: { message: msg(6, 'user', 'and the disks'), replaces: 3 } },
    { event: 'message', data: { message: msg(7, 'assistant', '') } },
  ]
  for (const e of events) list = applyEvent(list, e)
  assert.deepEqual(list.map((m) => [m.id, m.role, m.text]), [[1, 'user', 'look'], [2, 'assistant', 'Looking'], [6, 'user', 'and the disks'], [7, 'assistant', '']])
})
