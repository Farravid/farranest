import { Stethoscope } from 'lucide-react'
import { useI18n } from '../i18n'
import { openChat } from '../lib/chat'
import { useChatStatus } from './Chat'

/** Opens a new chat with this resource as the case. */
export function DiagnoseButton({ kind, id, name, small }: { kind: 'incident' | 'monitor' | 'container' | 'machine'; id: string | number; name: string; small?: boolean }) {
  const { t } = useI18n()
  const chat = useChatStatus()
  if (!chat.data?.enabled) return null
  return (
    <button
      type="button"
      className={small ? 'btn btn--ghost btn--sm' : 'btn'}
      aria-label={small ? t('diagnose.of', { name }) : undefined}
      onClick={() => openChat({ prompt: t(`diagnose.ask.${kind}`, { name, id }), send: true, fresh: true })}
    >
      <Stethoscope /> {t('diagnose.action')}
    </button>
  )
}
