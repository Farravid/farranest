import { test } from 'node:test'
import assert from 'node:assert/strict'
import { imageTag } from '../src/lib/image.ts'

test('the tag is not the registry port nor the digest', () => {
  assert.equal(imageTag('registry.home.arpa:5000/app:1.2'), '1.2')
  assert.equal(imageTag('registry.home.arpa:5000/app'), '')
  assert.equal(imageTag('app@sha256:abc'), '')
})
