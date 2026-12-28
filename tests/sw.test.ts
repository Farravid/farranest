import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'

test('the service worker keeps the files that load, not the answers that say they are gone', async () => {
  const on: Record<string, (e: unknown) => void> = {}
  const kept: string[] = []
  let status = 200
  runInNewContext(readFileSync(new URL('../public/sw.js', import.meta.url), 'utf8'), {
    self: { addEventListener: (type: string, f: (e: unknown) => void) => (on[type] = f) },
    location: { origin: 'http://x' },
    URL,
    caches: { match: async () => undefined, open: async () => ({ put: (r: Request) => kept.push(r.url) }) },
    fetch: async () => new Response('', { status }),
  })
  const get = async (path: string) => {
    let answer: Promise<Response> | undefined
    on.fetch({ request: new Request(`http://x${path}`), respondWith: (r: Promise<Response>) => (answer = r) })
    await answer
    await new Promise((r) => setTimeout(r))
  }
  await get('/assets/new.js')
  status = 404
  await get('/assets/gone.js')
  assert.deepEqual(kept, ['http://x/assets/new.js'])
})
