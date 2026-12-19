import { test } from 'node:test'
import assert from 'node:assert/strict'
import { resumeStep } from '../src/lib/setupStep.ts'

test('a reload resumes the wizard on the step it was on', () => {
  assert.equal(resumeStep('docker', 'ntfy'), 'ntfy')
  assert.equal(resumeStep('docker', 'done'), 'done')
})

test('without a saved step it starts where the server says', () => {
  assert.equal(resumeStep('docker', null), 'docker')
  assert.equal(resumeStep('docker', 'nonsense'), 'docker')
})

test('a new install ignores the step saved by an older one', () => {
  assert.equal(resumeStep('admin', 'ai'), 'admin')
})
