import type { IgnoredItem } from '../api/types'
import type { Key } from '../i18n'

/** Its name on the list: a threshold has none of its own, so it is what it measures. */
export function ignoredName(it: IgnoredItem, t: (k: Key) => string): string {
  if (it.kind !== 'threshold' || !it.metric) return it.name
  return [t(`metric.${it.metric}` as Key), it.target].filter(Boolean).join(' ')
}
