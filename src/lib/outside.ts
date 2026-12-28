/** Text of an outside server with its invisible characters in sight: an order can hide in them. */
export const plain = (s: string) => s.replace(/[^\P{C}\n\t]|\p{Variation_Selector}|\p{Default_Ignorable_Code_Point}|\u2800/gu, (c) => `\\u{${c.codePointAt(0)!.toString(16)}}`)

/** «Name: value» lines; null when one is not. */
export function parseHeaders(text: string): Record<string, string> | null {
  const out: Record<string, string> = {}
  for (const line of text.split('\n').map((x) => x.trim()).filter(Boolean)) {
    const i = line.indexOf(':')
    if (i < 1) return null
    out[line.slice(0, i).trim()] = line.slice(i + 1).trim()
  }
  return out
}
