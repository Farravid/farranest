import { Hand } from 'lucide-react'
import { api } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { HandsOff } from '../api/types'
import { useI18n } from '../i18n'
import { useSession } from '../session'
import { useFeedback } from './feedback'

export const setHandsOff = async (kind: HandsOff['kind'], ref: string | number, on: boolean) => {
  const path = `/hands-off/${kind}/${encodeURIComponent(ref)}`
  await (on ? api.put(path, {}) : api.del(path))
  invalidate('/hands-off')
}

export function useHandsOff(kind: HandsOff['kind'], ref: string | number) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const { data } = useQuery<HandsOff[]>('/hands-off')
  const mark = data?.find((m) => m.kind === kind && m.ref === String(ref))
  const toggle = async () => {
    try {
      await setHandsOff(kind, ref, !mark)
      toast({ text: t(mark ? 'handsoff.removed' : 'handsoff.set') })
    } catch {
      toast({ text: t('error.generic.title'), tone: 'error' })
    }
  }
  return { loaded: !!data, mark, toggle }
}

export function HandsOffButton({ kind, id }: { kind: HandsOff['kind']; id: string | number }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { loaded, mark, toggle } = useHandsOff(kind, id)
  if (!isAdmin || !loaded || mark) return null
  return (
    <button className="btn" onClick={toggle} title={t('handsoff.hint')}>
      <Hand /> {t('handsoff.action')}
    </button>
  )
}

/** Says that the resource is marked, and lets an admin remove the mark. */
export function HandsOffNote({ kind, id }: { kind: HandsOff['kind']; id: string | number }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { mark, toggle } = useHandsOff(kind, id)
  if (!mark) return null
  return (
    <div className="explain handsoff">
      <Hand />
      <div>
        <div>{t('handsoff.title')}</div>
        <div className="muted" style={{ fontSize: 'var(--text-sm)' }}>
          {t(kind === 'machine' ? 'handsoff.bodyMachine' : 'handsoff.body')}
        </div>
      </div>
      {isAdmin && (
        <button className="btn btn--sm" onClick={toggle}>
          {t('handsoff.remove')}
        </button>
      )}
    </div>
  )
}
