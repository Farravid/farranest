import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from 'react'
import { api, ApiError } from '../api/client'
import { invalidate, onLiveEvent, useQuery } from '../api/store'
import type { ChatConversation, ChatConversationDetail, ChatMessage, ChatStatus, ChatTurnEvent } from '../api/types'
import { current } from './router'
import { applyEvent, missed, step, type Place } from './chatTurn'

// ---------- the drawer: one per app, opened from Home, Updates or the palette ----------

export function useChatStatus() {
  return useQuery<ChatStatus>('/chat/status')
}

export interface ChatRequest {
  text: string
  /** Send it at once (true) or leave it in the box (false). */
  send: boolean
  /** Start a new conversation for it. */
  fresh: boolean
  nonce: number
}

interface DrawerState {
  open: boolean
  convId: number | null
  request: ChatRequest | null
}

let drawer: DrawerState = { open: false, convId: null, request: null }
const drawerListeners = new Set<() => void>()
let nonce = 0

function setDrawer(next: Partial<DrawerState>) {
  drawer = { ...drawer, ...next }
  drawerListeners.forEach((l) => l())
}

export function openChat(opts: { prompt?: string; send?: boolean; fresh?: boolean } = {}) {
  setDrawer({
    open: true,
    request: opts.prompt ? { text: opts.prompt, send: opts.send ?? false, fresh: opts.fresh ?? false, nonce: ++nonce } : drawer.request,
  })
}

export function closeChat() {
  setDrawer({ open: false })
}

export function setDrawerConversation(id: number | null) {
  setDrawer({ convId: id })
}

export function useChatDrawer() {
  return useSyncExternalStore(
    (cb) => {
      drawerListeners.add(cb)
      return () => drawerListeners.delete(cb)
    },
    () => drawer,
  )
}

// ---------- one conversation ----------

export interface ChatErr {
  message: string
  network: boolean
}

const toErr = (err: unknown): ChatErr => {
  const e = err instanceof ApiError ? err : new ApiError(0, { error: 'network' })
  return { message: e.message && e.message !== e.code ? e.message : '', network: e.status === 0 }
}

/** The turn under way; since is on this browser's clock. */
interface Turn extends Place {
  since: number
  stopping: boolean
}

/**
 * One conversation. The answer goes on in the hub whether or not anybody looks:
 * this reads how it stands and follows its events. open: the person has it in view.
 */
export function useChat(initialId: number | null, open: boolean, onCreated?: (id: number) => void) {
  const [convId, setConvId] = useState<number | null>(initialId)
  const idRef = useRef<number | null>(initialId)
  const [messages, setMessages] = useState<ChatMessage[]>([])
  const shown = useRef(messages)
  shown.current = messages
  const [loading, setLoading] = useState(initialId != null)
  const [loadError, setLoadError] = useState<ApiError | null>(null)
  const [turn, setTurnState] = useState<Turn | null>(null)
  const turnRef = useRef<Turn | null>(null)
  const ended = useRef(0)
  /** Events that arrive while the conversation is being read; null when it isn't. */
  const buffer = useRef<ChatTurnEvent[] | null>(null)
  /** The conversation being created: a second message sent meanwhile goes to it too. */
  const creating = useRef<Promise<number> | null>(null)
  const mounted = useRef(false)
  const [posting, setPosting] = useState(false)
  const [error, setError] = useState<ChatErr | null>(null)
  const [deciding, setDeciding] = useState<number | null>(null)
  /** Text of the last finished assistant turn, for the screen-reader announcement. */
  const [finished, setFinished] = useState<{ text: string; n: number }>({ text: '', n: 0 })
  const created = useRef(onCreated)
  created.current = onCreated
  const openRef = useRef(open)
  openRef.current = open
  const streaming = turn != null || posting

  const setTurn = useCallback((next: Turn | null) => {
    turnRef.current = next
    setTurnState(next)
  }, [])

  /** The answer ended, whether its last event arrived or the hub says so when asked. */
  const finish = useCallback(
    (id: number, turn: number) => {
      ended.current = Math.max(ended.current, turn)
      setTurn(null)
      invalidate('/chat/conversations')
      setFinished((f) => ({ ...f, n: f.n + 1 }))
      if (openRef.current && document.visibilityState === 'visible') void api.post(`/chat/conversations/${id}/seen`).catch(() => {})
    },
    [setTurn],
  )

  const load = useCallback(
    async (id: number, quiet = false) => {
      if (!quiet) setLoading(true)
      setLoadError(null)
      const mine: ChatTurnEvent[] = (buffer.current = [])
      const current = () => idRef.current === id && buffer.current === mine
      try {
        const d = await api.get<ChatConversationDetail>(`/chat/conversations/${id}`)
        if (!current()) return
        buffer.current = null
        setMessages((old) => [...d.messages, ...old.filter((m) => m.id < 0 && !d.messages.some((x) => x.text === m.text))])
        setLoading(false)
        const had = turnRef.current
        setTurn(d.turn && { id: d.turn.id, seq: d.turn.seq, since: Date.now() - d.turn.elapsedMs, stopping: d.turn.stopping })
        const last = mine[mine.length - 1]
        if (d.turn) mine.forEach((e) => follow.current(e))
        else {
          // What was read has no turn: those events are in it, unless a new one has begun since.
          const over = last?.event === 'done' ? last.turn : had?.id
          if (over || (quiet && missed(shown.current, d.messages))) finish(id, over ?? 0)
          if (last && last.event !== 'done') void load(id, true)
        }
      } catch (err) {
        if (!current()) return
        buffer.current = null
        const e = err instanceof ApiError ? err : new ApiError(0, { error: 'unknown' })
        if (quiet && e.status !== 401 && e.status !== 404) {
          // What is on screen may be old: ask until the hub answers.
          window.setTimeout(() => {
            if (mounted.current && idRef.current === id && !buffer.current) void load(id, true)
          }, 3000)
          return
        }
        setLoadError(e)
        setLoading(false)
      }
    },
    [setTurn, finish],
  )

  const follow = useRef((_: ChatTurnEvent) => {})
  follow.current = (e) => {
    if (e.conversationId !== idRef.current) return
    if (buffer.current) {
      buffer.current.push(e)
      return
    }
    const todo = step(turnRef.current, ended.current, e)
    if (todo === 'reload') void load(e.conversationId, true)
    if (todo !== 'apply') return
    setMessages((list) => applyEvent(list, e))
    const at = turnRef.current?.id === e.turn ? turnRef.current : { id: e.turn, since: Date.now(), stopping: false }
    if (e.event === 'error') setError({ message: e.data.message, network: false })
    if (e.event !== 'done') {
      setTurn({ ...at, seq: e.seq, stopping: at.stopping || e.event === 'stopping' })
      return
    }
    finish(e.conversationId, e.turn)
  }

  useEffect(() => {
    mounted.current = true
    const off = onLiveEvent((type, data) => {
      if (type === 'chat-turn' && data) follow.current(data as ChatTurnEvent)
      if (type === 'open' && idRef.current != null) void load(idRef.current, true)
    })
    return () => {
      mounted.current = false
      off()
    }
  }, [load])

  useEffect(() => {
    if (!finished.n) return
    const last = [...messages].reverse().find((m) => m.role === 'assistant')
    if (last) setFinished((f) => ({ ...f, text: last.text }))
  }, [finished.n]) // eslint-disable-line react-hooks/exhaustive-deps

  const show = useCallback(
    (id: number | null) => {
      idRef.current = id
      ended.current = 0
      creating.current = null
      buffer.current = null
      setConvId(id)
      setMessages([])
      setTurn(null)
      setError(null)
      setLoadError(null)
      setLoading(false)
      if (id != null) void load(id)
    },
    [load, setTurn],
  )

  useEffect(() => {
    // Our own conversation, just created and given its address: keep the live state.
    if (initialId === idRef.current && (initialId == null || messages.length || streaming)) return
    show(initialId)
  }, [initialId]) // eslint-disable-line react-hooks/exhaustive-deps

  /** Asks the hub for something and lets the events tell the rest; false when it refused. */
  const ask = useCallback(
    async (path: string, body: unknown = {}) => {
      const id = idRef.current
      const before = turnRef.current
      setPosting(true)
      setError(null)
      try {
        await api.post(path, body)
        // Without events (the connection is down) what happened is read.
        window.setTimeout(() => {
          if (id != null && idRef.current === id && turnRef.current === before) void load(id, true)
        }, 1500)
        return true
      } catch (err) {
        setError(toErr(err))
        return false
      } finally {
        setPosting(false)
      }
    },
    [load],
  )

  /** With an answer under way the message joins it: the AI reads it before its next step. */
  const send = useCallback(
    async (raw: string) => {
      const text = raw.trim()
      if (!text) return false
      const tmp: ChatMessage = { id: -Date.now(), role: turnRef.current ? 'queued' : 'user', text, createdAt: new Date().toISOString(), tools: [], error: null, stopped: false }
      setMessages((l) => [...l, tmp])
      let id = idRef.current
      try {
        if (id == null) {
          setPosting(true)
          const mine = (creating.current ??= api.post<ChatConversation>('/chat/conversations', {}).then((c) => c.id))
          id = await mine
          if (creating.current === mine) {
            creating.current = null
            idRef.current = id
            setConvId(id)
            created.current?.(id)
          }
        }
      } catch (err) {
        creating.current = null
        setMessages((l) => l.filter((m) => m.id !== tmp.id))
        setError(toErr(err))
        setPosting(false)
        return false
      }
      const ok = await ask(`/chat/conversations/${id}/messages`, { text, page: current() })
      if (!ok) setMessages((l) => l.filter((m) => m.id !== tmp.id))
      return ok
    },
    [ask],
  )

  const decide = useCallback(
    async (actionId: number, confirm: boolean) => {
      if (turnRef.current) return
      setDeciding(actionId)
      // Refused: another page decided it before this one heard of it.
      if (!(await ask(`/chat/actions/${actionId}`, { confirm })) && idRef.current != null) void load(idRef.current, true)
      setDeciding(null)
    },
    [ask, load],
  )

  /** Undoes something the assistant did; throws when Farranest can't. */
  const undo = useCallback(async (auditId: number) => {
    await api.post(`/audit/${auditId}/undo`)
    ;['/services', '/monitors', '/devices', '/maintenance', '/audit', '/uptime'].forEach((k) => invalidate(k))
    const undoneAt = new Date().toISOString()
    setMessages((list) =>
      list.map((m) => ({ ...m, tools: m.tools.map((c) => (c.action?.undo?.auditId === auditId ? { ...c, action: { ...c.action, undo: { auditId, undoneAt } } } : c)) })),
    )
  }, [])

  /** Stops the answer, not only reading it; a change already begun finishes. */
  const stop = useCallback(async () => {
    try {
      await api.post(`/chat/conversations/${idRef.current}/stop`)
    } catch (err) {
      setError(toErr(err))
    }
  }, [])

  const resume = useCallback(() => ask(`/chat/conversations/${idRef.current}/continue`), [ask])
  const reset = useCallback(() => show(null), [show])

  return { convId, messages, loading, loadError, turn, streaming, error, deciding, finished, send, decide, undo, stop, resume, reset, reload: () => convId != null && load(convId) }
}

export type Chat = ReturnType<typeof useChat>
