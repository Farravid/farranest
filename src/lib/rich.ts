/** Translated strings can mark a literal (a path, a setting name) as `<code>…</code>`. */
export function splitRich(s: string): { text: string; code: boolean }[] {
  return s
    .split(/<code>(.*?)<\/code>/)
    .map((text, i) => ({ text, code: i % 2 === 1 }))
    .filter((p) => p.text !== '')
}

/** The same string without the markers, for places that cannot render them (a title attribute). */
export function plainRich(s: string): string {
  return s.replace(/<\/?code>/g, '')
}

/** A line of a Markdown list, or null. `start` is the number an ordered item was written with. */
export function listItem(line: string): { ordered: boolean; start: number; text: string } | null {
  const m = line.match(/^\s*([-*•]|\d+[.)])\s+(.*)$/)
  if (!m) return null
  const start = parseInt(m[1], 10)
  return { ordered: !Number.isNaN(start), start: start || 0, text: m[2] }
}
