import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from 'react'
import { api, ApiError, chatStream } from '../api/client'
import { invalidate } from '../api/store'
import { current } from './router'
import type { ChatConversation, ChatConversationDetail, ChatEvent, ChatMessage, ChatToolCall } from '../api/types'

// ---------- the drawer: one per app, opened from Home, Updates or the palette ----------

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

function upsertCall(tools: ChatToolCall[], call: ChatToolCall) {
  const i = tools.findIndex((c) => c.id === call.id)
  if (i < 0) return [...tools, call]
  const next = tools.slice()
  next[i] = call
  return next
}

function applyEvent(list: ChatMessage[], e: ChatEvent): ChatMessage[] {
  switch (e.event) {
    case 'message': {
      const m = e.data.message
      if (list.some((x) => x.id === m.id)) return list.map((x) => (x.id === m.id ? m : x))
      // The server's copy of what the person typed replaces the optimistic one.
      if (m.role === 'user') {
        const tmp = list.findIndex((x) => x.id < 0 && x.role === 'user')
        if (tmp >= 0) return list.map((x, i) => (i === tmp ? m : x))
      }
      return [...list, m]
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

export interface ChatErr {
  message: string
  network: boolean
}

export function useChat(initialId: number | null, onCreated?: (id: number) => void) {
  const [convId, setConvId] = useState<number | null>(initialId)
  const idRef = useRef<number | null>(initialId)
  const [messages, setMessages] = useState<ChatMessage[]>([])
  const [loading, setLoading] = useState(initialId != null)
  const [loadError, setLoadError] = useState<ApiError | null>(null)
  const [streaming, setStreaming] = useState(false)
  const [error, setError] = useState<ChatErr | null>(null)
  const [deciding, setDeciding] = useState<number | null>(null)
  /** Text of the last finished assistant turn, for the screen-reader announcement. */
  const [finished, setFinished] = useState<{ text: string; n: number }>({ text: '', n: 0 })
  const ctrl = useRef<AbortController | null>(null)
  const created = useRef(onCreated)
  created.current = onCreated

  const load = useCallback(async (id: number) => {
    setLoading(true)
    setLoadError(null)
    try {
      const d = await api.get<ChatConversationDetail>(`/chat/conversations/${id}`)
      if (idRef.current === id) setMessages(d.messages)
    } catch (err) {
      if (idRef.current === id) setLoadError(err instanceof ApiError ? err : new ApiError(0, { error: 'unknown' }))
    } finally {
      if (idRef.current === id) setLoading(false)
    }
  }, [])

  useEffect(() => {
    // Our own conversation, just created and given its address: keep the live state.
    if (initialId === idRef.current && (initialId == null || messages.length || streaming)) return
    ctrl.current?.abort()
    idRef.current = initialId
    setConvId(initialId)
    setMessages([])
    setError(null)
    if (initialId != null) void load(initialId)
    else setLoading(false)
  }, [initialId]) // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => () => ctrl.current?.abort(), [])

  const wasStreaming = useRef(false)
  useEffect(() => {
    if (wasStreaming.current && !streaming) {
      const last = [...messages].reverse().find((m) => m.role === 'assistant')
      if (last) setFinished((f) => ({ text: last.text, n: f.n + 1 }))
    }
    wasStreaming.current = streaming
  }, [streaming]) // eslint-disable-line react-hooks/exhaustive-deps

  const run = useCallback(async (path: string, body: unknown) => {
    ctrl.current?.abort()
    const c = new AbortController()
    ctrl.current = c
    setStreaming(true)
    setError(null)
    try {
      await chatStream(
        path,
        body,
        (e) => {
          if (e.event === 'error') setError({ message: e.data.message, network: false })
          if (e.event === 'done') invalidate('/chat/conversations')
          setMessages((list) => applyEvent(list, e))
        },
        c.signal,
      )
    } catch (err) {
      if (err instanceof DOMException && err.name === 'AbortError') return
      const e = err instanceof ApiError ? err : new ApiError(0, { error: 'network' })
      setError({ message: e.message && e.message !== e.code ? e.message : '', network: e.status === 0 })
    } finally {
      if (ctrl.current === c) {
        ctrl.current = null
        setStreaming(false)
      }
    }
  }, [])

  const send = useCallback(
    async (raw: string) => {
      const text = raw.trim()
      if (!text || ctrl.current) return false
      const tmp: ChatMessage = { id: -Date.now(), role: 'user', text, createdAt: new Date().toISOString(), tools: [], error: null }
      setMessages((l) => [...l, tmp])
      let id = idRef.current
      if (id == null) {
        try {
          const conv = await api.post<ChatConversation>('/chat/conversations', {})
          id = conv.id
          idRef.current = id
          setConvId(id)
          created.current?.(id)
        } catch (err) {
          setMessages((l) => l.filter((m) => m.id !== tmp.id))
          const e = err instanceof ApiError ? err : new ApiError(0, { error: 'network' })
          setError({ message: e.message && e.message !== e.code ? e.message : '', network: e.status === 0 })
          return false
        }
      }
      await run(`/chat/conversations/${id}/messages`, { text, page: current() })
      return true
    },
    [run],
  )

  const decide = useCallback(
    async (actionId: number, confirm: boolean) => {
      if (ctrl.current) return
      setDeciding(actionId)
      try {
        await run(`/chat/actions/${actionId}`, { confirm })
      } finally {
        setDeciding(null)
      }
    },
    [run],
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

  /** Stops reading the answer; the saved state is reloaded from the server. */
  const stop = useCallback(() => {
    ctrl.current?.abort()
    ctrl.current = null
    setStreaming(false)
    const id = idRef.current
    if (id != null) window.setTimeout(() => void load(id), 400)
  }, [load])

  const reset = useCallback(() => {
    ctrl.current?.abort()
    ctrl.current = null
    idRef.current = null
    setConvId(null)
    setMessages([])
    setError(null)
    setStreaming(false)
    setLoading(false)
  }, [])

  return { convId, messages, loading, loadError, streaming, error, deciding, finished, send, decide, undo, stop, reset, reload: () => convId != null && load(convId) }
}

export type Chat = ReturnType<typeof useChat>
