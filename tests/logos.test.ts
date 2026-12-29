import assert from 'node:assert/strict'
import { existsSync } from 'node:fs'
import { test } from 'node:test'
import { LOGOS, resolveLogo, withFailed } from '../src/lib/logos.ts'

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
  assert.equal(resolveLogo('clamav', 'ClamAV')?.src, 'clamav.png')
  assert.equal(resolveLogo('holyarrs', 'HolyArrs')?.src, 'holyarrs.svg')
  assert.equal(resolveLogo('tunet', 'Tunet')?.src, 'tunet.svg')
  assert.equal(resolveLogo('hindsight', 'Hindsight')?.src, 'hindsight.png')
  assert.equal(resolveLogo('questarr', 'Questarr')?.src, 'questarr.png')
  assert.equal(resolveLogo('samba', 'Samba')?.src, 'samba.svg')
  assert.equal(resolveLogo('immich-places', 'Immich Places')?.src, 'immich-places.svg')
  assert.equal(resolveLogo('immich-server', 'Immich')?.src, 'immich.svg')
  for (const image of ['matter-server', 'python-matter-server', 'matterjs-server']) {
    assert.equal(resolveLogo(image, image)?.src, 'matter.svg')
  }
})

test('a card whose image and logo both fail asks for each once', () => {
  const asked: string[] = []
  let failed: string[] = []
  for (let i = 0; i < 10; i++) {
    const next = ['image', 'logo'].find((a) => !failed.includes(a))
    if (!next) break
    asked.push(next)
    failed = withFailed(failed, next)
  }
  assert.deepEqual(asked, ['image', 'logo'])
})
