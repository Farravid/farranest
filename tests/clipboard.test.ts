import { test } from 'node:test'
import assert from 'node:assert/strict'
import { writeClipboard } from '../src/lib/clipboard.ts'

const withClipboard = (clipboard: unknown) => Object.defineProperty(globalThis, 'navigator', { value: { clipboard }, configurable: true })

test('says copied only when the browser copied', async () => {
  let got = ''
  withClipboard({ writeText: async (s: string) => void (got = s) })
  assert.equal(await writeClipboard('abc'), true)
  assert.equal(got, 'abc')
  withClipboard(undefined) // plain http://
  assert.equal(await writeClipboard('abc'), false)
  withClipboard({ writeText: async () => Promise.reject(new Error('denied')) })
  assert.equal(await writeClipboard('abc'), false)
})
