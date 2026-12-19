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
