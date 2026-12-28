import assert from 'node:assert/strict'
import { test } from 'node:test'
import { shownAs } from '../src/lib/ownImage.ts'

test('an image is what its content says', () => {
  const b = (s: string) => Uint8Array.from(s, (c) => c.charCodeAt(0))
  assert.equal(shownAs(b('\x89PNG\r\n\x1a\n')), 'image/png')
  assert.equal(shownAs(b('\xff\xd8\xff\xe0')), 'image/jpeg')
  assert.equal(shownAs(b('RIFF\x00\x00\x00\x00WEBPVP8 ')), 'image/webp')
  // Anything else is tried as an SVG, which the browser then refuses to draw.
  assert.equal(shownAs(b('RIFF\x00\x00\x00\x00WAVEfmt ')), 'image/svg+xml')
  assert.equal(shownAs(b('<svg xmlns="http://www.w3.org/2000/svg"/>')), 'image/svg+xml')
})
