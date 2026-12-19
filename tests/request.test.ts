import { test } from 'node:test'
import assert from 'node:assert/strict'
import { methodHasBody, requestPayload, savedSecretHeaders } from '../src/lib/request.ts'

test('every header says whether it is secret', () => {
  // A header loaded from the API without `secret` must not inherit the flag of the one it replaces.
  const out = requestPayload({ method: 'POST', body: '{}', headers: [{ name: 'X-Plain', value: 'a' }, { name: 'X-Key', value: '', secret: true }] })
  assert.deepEqual(out.headers, [
    { name: 'X-Plain', value: 'a', secret: false },
    { name: 'X-Key', value: '', secret: true },
  ])
  assert.equal(out.body, '{}')
})

test('GET and HEAD send no body', () => {
  for (const method of ['', 'GET', 'HEAD', undefined]) assert.equal(requestPayload({ method, body: '{"a":1}' }).body, '', String(method))
  assert.ok(methodHasBody('PUT'))
})

test('the saved marker follows each secret header', () => {
  const saved = savedSecretHeaders([{ name: 'X-Api-Key', value: '', secret: true }, { name: 'Accept', value: 'application/json' }])
  assert.ok(saved.has('x-api-key'))
  assert.ok(!saved.has('accept'))
})
