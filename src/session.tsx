import { createContext, useContext } from 'react'
import type { Bootstrap, Scope, User } from './api/types'
import { useI18n } from './i18n'

export interface Session {
  boot: Bootstrap
  user: User
  isAdmin: boolean
  /** Same permission model as API keys (ARCHITECTURE.md, «Permisos»). */
  can: (scope: Scope) => boolean
  logout: () => Promise<void>
  refresh: () => Promise<void>
}

export const SessionCtx = createContext<Session | null>(null)

export function useSession() {
  const s = useContext(SessionCtx)
  if (!s) throw new Error('SessionCtx missing')
  return s
}

/** Id of the shell notice that explains read-only mode; disabled actions point to it. */
export const READ_ONLY_NOTE = 'read-only-note'

/**
 * FARRANEST_READ_ONLY: `lock` goes last on a button the server would refuse, so it
 * shows disabled with the reason instead of failing on click.
 */
export function useReadOnly() {
  const { boot } = useSession()
  const { t } = useI18n()
  const readOnly = !!boot.readOnly
  const note = t('readOnly.note')
  return {
    readOnly,
    note,
    lock: readOnly ? { disabled: true, title: note, 'aria-describedby': READ_ONLY_NOTE } : {},
  }
}
