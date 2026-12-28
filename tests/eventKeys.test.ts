import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { EVENT_KEYS, REVIEW_KEYS } from '../src/lib/eventKeys.ts'

test('removing something Farranest added refreshes what it ignores', () => {
  assert.ok(REVIEW_KEYS.includes('/ignored'))
  for (const event of ['review', 'services', 'discovered']) assert.ok(EVENT_KEYS[event].includes('/ignored'), event)
})

// The page can't be loaded here (no DOM), so this reads it.
test('a decision in Review refreshes all of REVIEW_KEYS', () => {
  const page = readFileSync(new URL('../src/pages/OverviewSections.tsx', import.meta.url), 'utf8')
  assert.match(page, /api\.post\(`\/review\/\$\{r\.id\}\/\$\{verb\}`, body\)\s+REVIEW_KEYS\.forEach\(\(k\) => invalidate\(k\)\)/)
})

// Removing a threshold on the machine's page adds it to the ignored list.
test('saving a machine refreshes what is ignored', () => {
  assert.ok(EVENT_KEYS.machine.includes('/ignored'))
})

test('changed settings refresh the sections that have their own address', () => {
  for (const key of ['/settings/updates', '/settings/network', '/settings/notifications']) assert.ok(EVENT_KEYS.settings.includes(key), key)
})
