import type { T } from '../i18n'

/** Who did something, for a table cell: Farranest for its own actions and its agents, the bare key name for an API key. */
export function actorName(r: { actor: string; actorKind?: string }, t: T) {
  return r.actorKind === 'system' ? t('runbooks.byFarranest') : r.actor.replace(/^key:/, '')
}
