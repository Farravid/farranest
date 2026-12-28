import assert from 'node:assert/strict'
import { test } from 'node:test'
import { en } from '../src/i18n/en.ts'
import { es } from '../src/i18n/es.ts'
import { revertBody } from '../src/lib/revertBody.ts'

test('going back says how, and that the data stay', () => {
  assert.equal(revertBody('compose'), 'upd.revertBodyCompose')
  assert.equal(revertBody('inplace'), 'upd.revertBodyInplace')
  for (const m of ['commit', 'pr', 'pr_automerge'] as const) assert.equal(revertBody(m), 'upd.revertBodyGit')
  for (const m of ['compose', 'inplace', 'commit'] as const) {
    assert.match(en[revertBody(m)], /data do not go back/)
    assert.match(es[revertBody(m)], /no vuelven/)
  }
  assert.doesNotMatch(en[revertBody('compose')], /commit/)
  assert.doesNotMatch(es[revertBody('compose')], /commit/)
})
