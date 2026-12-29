import { test } from 'node:test'
import assert from 'node:assert/strict'
import { ApiError } from '../src/api/client.ts'
import { errText } from '../src/lib/errText.ts'

const t = (key: string) => key

test("a failure shows the hub's message, and never its internal code", () => {
  assert.equal(errText(new ApiError(409, { error: 'in_use', message: 'Another job uses it' }), t), 'Another job uses it')
  assert.equal(errText(new ApiError(409, { error: 'in_use', message: 'in_use' }), t), 'error.generic.title')
  assert.equal(errText(new ApiError(409, { error: 'in_use' }), t), 'error.generic.title')
  assert.equal(errText(new Error('x is undefined'), t), 'error.generic.title')
})
