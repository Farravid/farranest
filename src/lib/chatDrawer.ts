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
  request: ChatRequest | null
}

let drawer: DrawerState = { open: false, convId: null, request: null }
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

export function openChat(opts: { prompt?: string; send?: boolean; fresh?: boolean } = {}) {
  setDrawer({
    open: true,
    request: opts.prompt ? { text: opts.prompt, send: opts.send ?? false, fresh: opts.fresh ?? false } : drawer.request,
  })
}

export function closeChat() {
  setDrawer({ open: false })
}

export function setDrawerConversation(id: number | null) {
  setDrawer({ convId: id })
}

/** What was asked for on opening it, once: the drawer can be mounted again and must not send it twice. */
export function takeRequest() {
  const r = drawer.request
  if (r) setDrawer({ request: null })
  return r
}
