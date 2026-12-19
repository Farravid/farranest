import type { T } from '../i18n'

/** Who did something, for a table cell: Farranest for its own actions and its agents, the bare key name for an API key. */
export function actorName(r: { actor: string; actorKind?: string }, t: T) {
  return isFarranest(r) ? t('runbooks.byFarranest') : r.actor.replace(/^key:/, '')
}

/** Farranest's own actors as the server stores them: «system», «pilot» and «agent:<id>». */
function isFarranest(r: { actor: string; actorKind?: string }) {
  return r.actorKind === 'system' || r.actor === 'system' || r.actor === 'pilot' || r.actor.startsWith('agent:')
}
