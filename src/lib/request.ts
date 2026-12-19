import type { MonitorInput } from '../api/types'

type Request = Pick<MonitorInput, 'method' | 'body' | 'headers'>

/** GET (the default, an empty method) and HEAD send no body. */
export const methodHasBody = (method?: string) => !!method && method !== 'GET' && method !== 'HEAD'

/**
 * The request as the API gets it. Every header says whether it is secret: a
 * PATCH is decoded on top of the stored monitor, so a field left out would
 * keep the stored one. GET and HEAD carry no body.
 */
export function requestPayload<T extends Request>(form: T): T {
  return {
    ...form,
    body: methodHasBody(form.method) ? form.body : '',
    headers: form.headers?.map((h) => ({ name: h.name, value: h.value, secret: !!h.secret })),
  }
}

/** Lower-case names of the secret headers the server keeps a value for: it matches a blank secret header to the saved one by name. */
export const savedSecretHeaders = (headers?: Request['headers']) => new Set((headers ?? []).filter((h) => h.secret).map((h) => h.name.trim().toLowerCase()))
