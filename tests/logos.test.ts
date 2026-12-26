import assert from 'node:assert/strict'
import { existsSync } from 'node:fs'
import { test } from 'node:test'
import { LOGOS, resolveLogo } from '../src/lib/logos.ts'

test('every logo in the list has its file', () => {
  for (const logo of Object.values(LOGOS))
    for (const f of [logo.src, logo.dark]) if (f) assert.ok(existsSync(new URL(`../public/icons/${f}`, import.meta.url)), f)
})

test('image names lead to the logo of the app', () => {
  assert.equal(resolveLogo('sharp-search-mcp', 'Sharp Search')?.src, 'sharp-search.svg')
  assert.equal(resolveLogo('excalidash-frontend', 'ExcaliDash')?.src, 'excalidash.svg')
  assert.equal(resolveLogo('silverbullet', 'Silverbullet')?.src, 'silverbullet.png')
  assert.equal(resolveLogo('mcphub', 'MCPHub')?.src, 'mcphub.png')
  assert.equal(resolveLogo('paseo', 'Paseo')?.src, 'paseo.svg')
  assert.equal(resolveLogo('aurral', 'Aurral')?.src, 'aurral.svg')
  assert.equal(resolveLogo('slskd', 'slskd')?.src, 'slskd.svg')
})
