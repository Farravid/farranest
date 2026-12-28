import type { UpdateChange } from '../api/types'
import { useI18n, type Key } from '../i18n'

export const shortDigest = (d: string) => (d ? d.replace(/^sha256:/, '').slice(0, 12) : '')

export function ChangeBadge({ change }: { change: UpdateChange }) {
  const { t } = useI18n()
  return <span className="badge">{t(`upd.change.${change}` as Key)}</span>
}
