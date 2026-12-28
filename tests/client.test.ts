import { test } from 'node:test'
import assert from 'node:assert/strict'
import { ApiError, api, connect, isPreview, onSignedOut } from '../src/api/client.ts'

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

test('a session the hub no longer knows signs the page out; a wrong password does not', async () => {
  let times = 0
  const stop = onSignedOut(() => times++)
  answer(401, 'application/json', '{"error":"unauthorized"}')
  await assert.rejects(api.post('/auth/login'))
  assert.equal(times, 0)
  await assert.rejects(api.get('/monitors'))
  assert.equal(times, 1)
  stop()
  await assert.rejects(api.get('/monitors'))
  assert.equal(times, 1)
})
