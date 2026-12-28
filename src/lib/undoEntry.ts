import type { AuditEntry } from '../api/types.ts'

/** The change a notice offers to undo. `target` as the hub writes it in the audit log: «monitor:12», «settings:network». */
export interface Undo {
  action: string
  target: string
}

/** The newest audit entry of that change that can still be undone. `entries`: newest first. */
export const undoEntry = (entries: AuditEntry[], { action, target }: Undo) => entries.find((e) => e.undoable && !e.undoneAt && e.action === action && e.target === target)
