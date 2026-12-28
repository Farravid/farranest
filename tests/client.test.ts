import { test } from 'node:test'
import assert from 'node:assert/strict'
import { ApiError, connect, isPreview } from '../src/api/client.ts'

const answer = (status: number, type: string, body = '') => {
  globalThis.fetch = async () => new Response(body, { status, headers: { 'content-type': type } })
}

test('a hub that does not answer is an error, not a made-up homelab', async () => {
  globalThis.fetch = async () => {
    throw new TypeError('Failed to fetch')
  }
  await assert.rejects(connect())
  for (const [status, type, body] of [[502, 'text/html', '<h1>Bad Gateway</h1>'], [403, 'text/html', ''], [500, 'application/json', '{"error":"internal"}']] as const) {
    answer(status, type, body)
    await assert.rejects(connect(), (err: ApiError) => err.status === status, String(status))
  }
  assert.equal(isPreview(), false)
})
