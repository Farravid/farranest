/** The chat drawer: one per app, opened from Home, Updates or the palette. */

export interface ChatRequest {
  text: string
  /** Send it at once (true) or leave it in the box (false). */
  send: boolean
  /** Start a new conversation for it. */
  fresh: boolean
}

export interface DrawerState {
  open: boolean
  convId: number | null
  /** It shows the earlier conversations instead of the open one. */
  list: boolean
  request: ChatRequest | null
}

let drawer: DrawerState = { open: false, convId: null, list: false, request: null }
const listeners = new Set<() => void>()

export const drawerState = () => drawer

export function onDrawer(fn: () => void) {
  listeners.add(fn)
  return () => {
    listeners.delete(fn)
  }
}

function setDrawer(next: Partial<DrawerState>) {
  drawer = { ...drawer, ...next }
  listeners.forEach((l) => l())
}

export function openChat(opts: { prompt?: string; send?: boolean; fresh?: boolean; list?: boolean } = {}) {
  setDrawer({
    open: true,
    list: opts.list ?? false,
    request: opts.prompt ? { text: opts.prompt, send: opts.send ?? false, fresh: opts.fresh ?? false } : drawer.request,
  })
}

export function closeChat() {
  setDrawer({ open: false })
}

export function setDrawerConversation(id: number | null) {
  setDrawer({ convId: id })
}

export function showChatList(list: boolean) {
  setDrawer({ list })
}

/** What was asked for on opening it, once: the drawer can be mounted again and must not send it twice. */
export function takeRequest() {
  const r = drawer.request
  if (r) setDrawer({ request: null })
  return r
}
