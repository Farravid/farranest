import type { ChatEvent, ChatMessage, ChatToolCall, ChatTurnEvent, ChatTurnState } from '../api/types'

/** Where a page is in the turn it follows. */
export type Place = Pick<ChatTurnState, 'id' | 'seq'>

/** What to do with a turn's event: a jump in seq means that one was lost, so the page asks for the state again. */
export function step(at: Place | null, ended: number, e: ChatTurnEvent): 'apply' | 'skip' | 'reload' {
  if (at?.id === e.turn) return e.seq <= at.seq ? 'skip' : e.seq === at.seq + 1 ? 'apply' : 'reload'
  if (e.turn <= ended) return 'skip'
  return e.seq === 1 ? 'apply' : 'reload'
}

/** A turn began and ended while the page heard nothing: the last answer is one it did not have. */
export function missed(had: ChatMessage[], now: ChatMessage[]): boolean {
  const last = now[now.length - 1]
  return last?.role === 'assistant' && !had.some((m) => m.id === last.id)
}

function upsertCall(tools: ChatToolCall[], call: ChatToolCall) {
  const i = tools.findIndex((c) => c.id === call.id)
  if (i < 0) return [...tools, call]
  const next = tools.slice()
  next[i] = call
  return next
}

export function applyEvent(list: ChatMessage[], e: ChatEvent): ChatMessage[] {
  switch (e.event) {
    case 'message': {
      const m = e.data.message
      const rest = e.data.replaces ? list.filter((x) => x.id !== e.data.replaces) : list
      if (rest.some((x) => x.id === m.id)) return rest.map((x) => (x.id === m.id ? m : x))
      // The server's copy of what the person typed replaces the optimistic one.
      if (m.role !== 'assistant' && !e.data.replaces) {
        const tmp = rest.findIndex((x) => x.id < 0 && x.text === m.text)
        if (tmp >= 0) return rest.map((x, i) => (i === tmp ? m : x))
      }
      return [...rest, m]
    }
    case 'delta':
      return list.map((x) => (x.id === e.data.messageId ? { ...x, text: x.text + e.data.text } : x))
    case 'tool':
    case 'confirm':
      return list.map((x) => (x.id === e.data.messageId ? { ...x, tools: upsertCall(x.tools, e.data.call) } : x))
    default:
      return list
  }
}
