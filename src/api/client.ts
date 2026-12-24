import type { ApiErrorBody, Bootstrap } from './types'

export class ApiError extends Error {
  status: number
  code: string
  retryAfter?: number
  constructor(status: number, body: ApiErrorBody) {
    super(body.message || body.error)
    this.status = status
    this.code = body.error
    this.retryAfter = body.retryAfter
  }
}

export interface Transport {
  request(method: string, path: string, body?: unknown, headers?: Record<string, string>): Promise<{ status: number; body: unknown }>
  /** Live events. «open» is the client's own: connected, so what happened before was missed. */
  subscribe(onEvent: (type: string, data: unknown) => void): () => void
  /** One SSE stream (e.g. live container logs); returns a closer. */
  stream(path: string, onData: (data: unknown) => void, onError: () => void): () => void
}

const BASE = 'api/v1'
let csrf = ''

export function setCsrf(token: string | undefined) {
  csrf = token ?? ''
}

const fetchTransport: Transport = {
  async request(method, path, body, extra) {
    const headers: Record<string, string> = { Accept: 'application/json', ...extra }
    // FormData sets its own multipart Content-Type with the boundary.
    const form = body instanceof FormData
    if (body !== undefined && !form) headers['Content-Type'] = 'application/json'
    if (method !== 'GET' && csrf) headers['X-Farranest-CSRF'] = csrf
    const res = await fetch(`${BASE}${path}`, {
      method,
      headers,
      credentials: 'same-origin',
      body: body === undefined ? undefined : form ? body : JSON.stringify(body),
    })
    const type = res.headers.get('content-type') ?? ''
    const parsed = type.includes('application/json') ? await res.json() : null
    return { status: res.status, body: parsed }
  },
  subscribe(onEvent) {
    let es: EventSource | null = null
    let retry = 1000
    let closed = false
    let timer: number | undefined
    const types = ['monitor', 'heartbeat', 'incident', 'discovered', 'services', 'audit', 'settings', 'machine', 'container', 'unit', 'review', 'runbook', 'approval', 'device', 'scanner', 'update', 'chat', 'chat-turn', 'homelab', 'pilot', 'proxmox', 'config-file']
    const open = () => {
      es = new EventSource(`${BASE}/events`, { withCredentials: true })
      es.onopen = () => {
        retry = 1000
        onEvent('open', null)
      }
      for (const t of types) {
        es.addEventListener(t, (e) => {
          try {
            onEvent(t, JSON.parse((e as MessageEvent).data))
          } catch {
            onEvent(t, null)
          }
        })
      }
      es.onerror = () => {
        es?.close()
        if (closed) return
        timer = window.setTimeout(open, retry)
        retry = Math.min(retry * 2, 30000)
      }
    }
    open()
    return () => {
      closed = true
      window.clearTimeout(timer)
      es?.close()
    }
  },
  stream(path, onData, onError) {
    const es = new EventSource(`${BASE}${path}`, { withCredentials: true })
    es.onmessage = (e) => {
      try {
        onData(JSON.parse(e.data))
      } catch {
        onData(e.data)
      }
    }
    es.onerror = onError
    return () => es.close()
  },
}

let transport: Transport = fetchTransport
let previewMode = false

export function isPreview() {
  return previewMode
}

/** Probe the real API; fall back to the in-browser preview backend when dist/ is served as static files. */
export async function connect(): Promise<Bootstrap> {
  try {
    const res = await fetchTransport.request('GET', '/bootstrap')
    if (res.body && typeof res.body === 'object' && 'setupRequired' in res.body) {
      return res.body as Bootstrap
    }
  } catch {
    // network error: no backend behind this origin
  }
  const { previewTransport } = await import('./preview')
  transport = previewTransport
  previewMode = true
  return request<Bootstrap>('GET', '/bootstrap')
}

export async function request<T>(method: string, path: string, body?: unknown, headers?: Record<string, string>): Promise<T> {
  let res: { status: number; body: unknown }
  try {
    res = await transport.request(method, path, body, headers)
  } catch {
    throw new ApiError(0, { error: 'network', message: 'network' })
  }
  if (res.status >= 400) {
    const b = (res.body as ApiErrorBody) ?? { error: `http_${res.status}` }
    throw new ApiError(res.status, b)
  }
  return res.body as T
}

export const api = {
  get: <T>(p: string) => request<T>('GET', p),
  post: <T>(p: string, b: unknown = {}) => request<T>('POST', p, b),
  put: <T>(p: string, b: unknown) => request<T>('PUT', p, b),
  patch: <T>(p: string, b: unknown) => request<T>('PATCH', p, b),
  del: <T>(p: string) => request<T>('DELETE', p),
  /** POST a file upload as multipart/form-data. */
  upload: <T>(p: string, form: FormData) => request<T>('POST', p, form),
}

export function subscribe(onEvent: (type: string, data: unknown) => void) {
  return transport.subscribe(onEvent)
}

export function stream(path: string, onData: (data: unknown) => void, onError: () => void = () => {}) {
  return transport.stream(path, onData, onError)
}

/** Effectful actions send an Idempotency-Key so a retried click never acts twice. */
export function act<T>(path: string, body: unknown = {}) {
  // randomUUID only exists in secure contexts; a plain-http LAN install still needs a key.
  const key = crypto.randomUUID?.() ?? Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, '0')).join('')
  return request<T>('POST', path, body, { 'Idempotency-Key': key })
}
