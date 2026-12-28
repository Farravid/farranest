import assert from 'node:assert/strict'
import { test } from 'node:test'
import { en } from '../src/i18n/en.ts'
import { es } from '../src/i18n/es.ts'
import { NOTE_MAX, noteDraft } from '../src/lib/noteDraft.ts'

test('editing the longest note starts within the limit, in both languages', () => {
  const max = { symptom: 100, cause: 140, proof: 122, fix: 100, checked: 60 }
  for (const words of [en, es]) {
    const parts = Object.entries(max).map(([k, n]) => [words[`memory.${k}` as keyof typeof en], 'x'.repeat(n)] as [string, string])
    const draft = noteDraft(parts)
    assert.ok(draft.length <= NOTE_MAX, `${draft.length}`)
    for (const [, v] of parts) assert.ok(draft.includes(v))
  }
  assert.equal(noteDraft([['Cause', 'a'], ['Done', 'b']]), 'Cause: a\nDone: b')
})
