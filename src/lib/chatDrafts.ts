/** What is written and not sent in each conversation. 0: the one that does not exist until its first message. */
export type Drafts = Record<number, string>

export const draftOf = (d: Drafts, id: number | null) => d[id ?? 0] ?? ''

export const withDraft = (d: Drafts, id: number | null, text: string): Drafts => ({ ...d, [id ?? 0]: text })

/** The new conversation got its id: what was typed meanwhile goes with it. */
export const draftCreated = (d: Drafts, id: number): Drafts => ({ ...d, 0: '', [id]: draftOf(d, null) })

/** The hub refused a message: it goes back to the box of its conversation, before what was typed since. */
export const draftRefused = (d: Drafts, id: number | null, text: string): Drafts => {
  const since = draftOf(d, id)
  return withDraft(d, id, since.trim() ? `${text}\n${since}` : text)
}
