/** The HTTP status codes in a comma or space separated text; anything else is left out. */
export function parseCodes(text: string): number[] {
  return text
    .split(/[,\s]+/)
    .map(Number)
    .filter((n) => n >= 100 && n < 600)
}

/** The names in a comma separated text. */
export function parseList(text: string): string[] {
  return text
    .split(',')
    .map((x) => x.trim())
    .filter(Boolean)
}
