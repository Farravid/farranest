/** Which card of a command was in view: the hub approves that command, and no other. */
export interface CardProof {
  sha256: string
  seen: string
}

/** What to send to approve this, or null while it can't be: a command, without its whole card in view. */
export function approvalBody(item: { command?: boolean }, card?: CardProof | null): CardProof | Record<string, never> | null {
  if (!item.command) return {}
  return card?.sha256 && card.seen ? { sha256: card.sha256, seen: card.seen } : null
}
