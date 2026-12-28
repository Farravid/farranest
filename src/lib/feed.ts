/**
 * Rows merged from several sources that are each loaded newest first, page by page.
 * `edges` holds, for each source that still has older rows, the time of its oldest
 * loaded row (0 when it has none loaded). Past the newest of those edges that source's
 * rows are missing from the merge, so the merge stops there.
 */
export function cutAtLoadedEdge<T extends { at: number }>(items: T[], edges: number[]): T[] {
  const cutoff = Math.max(0, ...edges)
  return items.filter((i) => i.at >= cutoff)
}

/** The live newest page followed by the older pages, without a row twice (the newest version wins). */
export function mergeRows<T extends { id: number }>(newest: T[], older: T[]): T[] {
  const seen = new Set<number>()
  return [...newest, ...older].filter((r) => !seen.has(r.id) && !!seen.add(r.id))
}

/**
 * What to keep beside the live newest page once another page is loaded: every row on
 * screen, not only the new page. When rows arrive, the newest page drops its last ones.
 */
export function withPage<T>(shown: T[], page: T[]): T[] {
  return [...shown, ...page]
}
