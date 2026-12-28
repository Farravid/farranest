import { test } from 'node:test'
import assert from 'node:assert/strict'
import type { AuditEntry } from '../src/api/types.ts'
import { undoEntry } from '../src/lib/undoEntry.ts'

const deleted = (id: number, monitor: number, more: Partial<AuditEntry> = {}): AuditEntry => ({
  id,
  at: '2026-01-01T00:00:00Z',
  actor: 'sam',
  action: 'monitor.delete',
  target: `monitor:${monitor}`,
  summary: '',
  undoable: true,
  undoneAt: null,
  ...more,
})

test('undo brings back what the notice is about, not the last thing deleted', () => {
  const log = [deleted(8, 2), deleted(7, 1)]
  assert.equal(undoEntry(log, { action: 'monitor.delete', target: 'monitor:1' })?.id, 7)
  assert.equal(undoEntry(log, { action: 'monitor.delete', target: 'monitor:2' })?.id, 8)
})

test('what is already undone, or cannot be, is not undone again', () => {
  const log = [deleted(9, 1, { undoable: false }), deleted(8, 1, { undoneAt: '2026-01-01T00:01:00Z' })]
  assert.equal(undoEntry(log, { action: 'monitor.delete', target: 'monitor:1' }), undefined)
})
