import assert from 'node:assert/strict'
import { test } from 'node:test'
import { parseHeaders, plain } from '../src/lib/outside.ts'

test('invisible characters of an outside server are seen', () => {
  assert.equal(plain('Searches\u200b the web\u{e0041}\u202e\n\tok — ü'), 'Searches\\u{200b} the web\\u{e0041}\\u{202e}\n\tok — ü')
  assert.equal(plain('a\ufe0f\u{e0100}\u1160\u2800\u034f\u3164b'), 'a\\u{fe0f}\\u{e0100}\\u{1160}\\u{2800}\\u{34f}\\u{3164}b')
})

test('headers are one per line, and a value may have colons', () => {
  assert.deepEqual(parseHeaders('X-Api-Key: a:b\n\n X-Org : example '), { 'X-Api-Key': 'a:b', 'X-Org': 'example' })
  assert.deepEqual(parseHeaders(''), {})
  assert.equal(parseHeaders('nothing'), null)
  assert.equal(parseHeaders(': value'), null)
})
